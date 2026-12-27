package main

import (
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// storedTS is how every event time is stored (UTC, milliseconds), so a bound in the same form compares as text.
const storedTS = "2006-01-02T15:04:05.000Z"

var spanBack = regexp.MustCompile(`^(\d+)([mhd])$`)

// readBound reads -since or -until (SPEC Q1) as the UTC bounds of the stretch it names: a day, a minute (both in
// loc), an RFC 3339 instant or a span back from now. since keeps e.ts >= from, until keeps e.ts < to.
func readBound(flag, s string, loc *time.Location, now time.Time) (from, to string, err error) {
	var start, end time.Time
	if m := spanBack.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		unit := map[string]time.Duration{"m": time.Minute, "h": time.Hour, "d": 24 * time.Hour}[m[2]]
		start = now.Add(-time.Duration(n) * unit)
		end = start.Add(time.Millisecond)
	} else if t, e := time.ParseInLocation("2006-01-02", s, loc); e == nil {
		start, end = t, t.AddDate(0, 0, 1)
	} else if t, e := time.ParseInLocation("2006-01-02 15:04", s, loc); e == nil {
		start, end = t, t.Add(time.Minute)
	} else if t, e := time.Parse(time.RFC3339Nano, s); e == nil {
		start, end = t, t.Add(time.Millisecond)
	} else {
		return "", "", exitCodeError{2, fmt.Errorf("-%s %q: give a day (2026-11-21), a day and time (2026-11-21 11:30), RFC 3339, or a span back from now (90m, 3h, 2d)", flag, s)}
	}
	return start.UTC().Format(storedTS), end.UTC().Format(storedTS), nil
}

// searchWindow is the UTC bounds of -since and -until, empty when not given.
func searchWindow(o opts, now time.Time) (since, until string, err error) {
	loc := time.Local
	if o.zone != "" {
		if loc, err = parseZone(o.zone); err != nil {
			return "", "", exitCodeError{2, err}
		}
	}
	if o.since != "" {
		if since, _, err = readBound("since", o.since, loc, now); err != nil {
			return
		}
	}
	if o.until != "" {
		_, until, err = readBound("until", o.until, loc, now)
	}
	return
}

// hitOneLine prints one hit on one line (search -oneline, SPEC Q6): local time, speaker/kind, [session #seq], the
// snippet cut to 120 bytes.
func hitOneLine(ts, speaker, kind, sid string, seq int, text string) {
	if seq < 0 {
		fmt.Println(unreadEvent)
		return
	}
	fmt.Printf("%s  %s/%s  [%s #%d]  %s\n", local(ts), known(speaker, eventSpeakers[speaker]), known(kind, eventKinds[kind]),
		known(short(sid), storedID(sid)), seq, clip(text, 120))
}

// exchangeUser is a message the user typed: what opens an exchange.
const exchangeUser = `speaker = 'user' and kind in ('prompt', 'steering', 'answer')`

// hitExchange prints, under a hit, the user's typed message that opened its exchange and the agent's last text in it
// before the next one, each redacted as search shows it and cut to 200 bytes, leaving out the one that is the hit
// (SPEC Q6). Thinking, tool output and injected text are never either; an excluded session's hits are not shown.
func hitExchange(db *sql.DB, sid string, seq int) {
	fresh, args := mendedColumn(db)
	open := seq
	var text string
	var isFresh bool
	if db.QueryRow(`select seq, coalesce(text, ''), `+fresh+` from event e where session_id = ? and seq <= ? and `+exchangeUser+`
		order by seq desc limit 1`, append(args, sid, seq)...).Scan(&open, &text, &isFresh) == nil && open != seq {
		fmt.Println("  > user: " + clip(strings.Join(strings.Fields(shownText(text, isFresh)), " "), 200))
	}
	var last int
	if db.QueryRow(`select seq, coalesce(text, ''), `+fresh+` from event e where session_id = ? and seq >= ? and speaker != 'user' and kind = 'reply'
		and seq < coalesce((select min(seq) from event where session_id = ? and seq > ? and `+exchangeUser+`), 9223372036854775807)
		order by seq desc limit 1`, append(args, sid, min(open, seq), sid, seq)...).Scan(&last, &text, &isFresh) == nil && last != seq {
		fmt.Println("  < agent: " + clip(strings.Join(strings.Fields(shownText(text, isFresh)), " "), 200))
	}
}

// eventText is what an event says: its text, or for a tool call its name and input.
const eventText = `coalesce(nullif(e.text, ''), coalesce(e.tool_name, '') || ' ' || coalesce(e.tool_input, ''))`

// hitLine prints one event as search does: local time, speaker/kind, role, [session #seq], then the text.
// Each stored value shown is one TRACE writes, else a fixed word (task 206).
func hitLine(ts, role, speaker, kind, sid string, seq int, text string) {
	if seq < 0 { // TRACE numbers events from 0 up (release review)
		fmt.Println(unreadEvent)
		return
	}
	fmt.Printf("%s  %s/%s  %s  [%s #%d]\n  %s\n", local(ts), known(speaker, eventSpeakers[speaker]), known(kind, eventKinds[kind]),
		known(redacted(role), storedRole(role)), known(short(sid), storedID(sid)), seq, text) // a folder in a role can hold a token
}

var wordRun = regexp.MustCompile(`[\p{L}\p{N}\p{M}]+`) // a combining mark is part of its word, as in unicode61

// snippet is a hit's text as search shows it (task 207): redacted whole first, so no cut and no mark can split a secret
// an old event holds; then up to 40 words around the first match, the matched words between » and «, … where cut, and
// at most 500 bytes. A word search marks the words equal to one of q's, ignoring case and diacritics as the index does
// (plain); the substring search marks q, ignoring case as the trigram index does, and centers on its first whole
// occurrence, found in the text as stored (spaces not yet collapsed for display).
func snippet(text, q string, substring bool) string { return snippetIn(text, q, substring, 500) }

// snippetIn is snippet in at most limit bytes: -oneline's 120 keeps the match too (review 75c2826d).
func snippetIn(text, q string, substring bool, limit int) string {
	red := redacted(text)
	fields := strings.Fields(red)
	sub := strings.Join(strings.Fields(q), " ")
	hit, at, marked := -1, -1, fields
	if substring {
		if i := runeIndex(lowerRunes(red), lowerRunes(strings.TrimSpace(q)), 0); i >= 0 {
			before := string([]rune(red)[:i])
			hit = len(strings.Fields(before)) // the field the match starts in: the next, or the last one if it is cut
			if before != "" && !unicode.IsSpace([]rune(before)[len([]rune(before))-1]) {
				hit--
			}
			at = len(before) // its bytes into that field
			if l := strings.LastIndexFunc(before, unicode.IsSpace); l >= 0 {
				_, size := utf8.DecodeRuneInString(before[l:])
				at = len(before) - l - size
			}
		}
	}
	hitEnd, endAt := -1, -1
	if !substring {
		hit, at, hitEnd, endAt, marked = markPhrases(fields, q)
	}
	// 15 words of context before the match, fewer when the match itself needs the room (a substring of many words)
	span := 1 // the words the match covers: a substring's are all of q's, a phrase's from its first to its last
	if substring {
		span = len(strings.Fields(q))
	} else if hitEnd >= hit {
		span = hitEnd - hit + 1
	}
	start := max(0, min(hit, max(hit-15, hit+span-40)))
	end := min(len(fields), max(start+40, hit+span)) // a substring of more than 40 words is held whole
	shown := strings.Join(marked[start:end], " ")
	offset := func(f int) int { // where field f starts in shown
		if f == start {
			return 0
		}
		return len(strings.Join(marked[start:f], " ")) + 1
	}
	ms, me := -1, -1 // the match's bytes in shown, from our first mark to the end of its last one
	if hit >= 0 {
		ms = offset(hit) + at
		me = ms
		if hitEnd >= 0 && hitEnd < end {
			me = offset(hitEnd) + endAt
		}
	}
	if substring && ms >= 0 { // marked from the index's match on: an earlier near-match collapsed for display is not one
		var ml int
		shown, ms, ml = markSubstring(shown, sub, ms)
		me = ms + ml
	}
	return fitSnippet(shown, ms, me, start > 0, end < len(fields), limit)
}

// fitSnippet is s in at most limit bytes, with … where text is left out (left and right: words already left out on
// that side). The match, bytes [ms, me), is kept whole when it fits, with up to 200 bytes of context before it (two
// fifths of the limit when that is less) when it does not all fit; a match longer than the room is cut at its end.
func fitSnippet(s string, ms, me int, left, right bool, limit int) string {
	const dots = len("…")
	if ms < 0 {
		ms, me = 0, 0
	}
	cut := func(a int) (int, int, bool) { // from a, as far right as the room goes; whether the match fits
		room := limit
		if left || a > 0 {
			room -= dots
		}
		b := len(s)
		if right || a+room < len(s) {
			room -= dots
			b = min(len(s), a+room)
		}
		for b < len(s) && b > a && !utf8.RuneStart(s[b]) {
			b--
		}
		return a, b, b >= me
	}
	var a, b int
	fits := false
	for _, try := range []int{0, max(0, ms-min(200, limit*2/5)), ms} {
		for try < len(s) && !utf8.RuneStart(s[try]) {
			try++
		}
		if a, b, fits = cut(try); fits {
			break
		}
	}
	out := s[a:b]
	if left || a > 0 {
		out = "…" + out
	}
	if right || b < len(s) {
		out += "…"
	}
	return out
}

// markPhrases finds q's words in fields as the word index does: each word of q is a phrase of its letter and digit
// runs, matched as consecutive runs (foo_bar is foo then bar), ignoring case and accents. It returns the field of the
// first match (-1: none) and where its mark starts in that field; the field the first match ends in and where its
// last mark ends there; and fields with each match between » and «, one mark over a phrase (»foo_bar«).
func markPhrases(fields []string, q string) (hit, at, hitEnd, endAt int, out []string) {
	type run struct{ field, from, to int }
	var runs []run
	var words []string
	for f, s := range fields {
		for _, ix := range wordRun.FindAllStringIndex(s, -1) {
			runs, words = append(runs, run{f, ix[0], ix[1]}), append(words, plain(s[ix[0]:ix[1]]))
		}
	}
	var phrases [][]string
	for _, w := range strings.Fields(q) {
		var p []string
		for _, r := range wordRun.FindAllString(w, -1) {
			p = append(p, plain(r))
		}
		if len(p) > 0 {
			phrases = append(phrases, p)
		}
	}
	hit, at, hitEnd, endAt = -1, -1, -1, -1
	first, last, mark := -1, -1, map[int]bool{} // the runs the first match starts and ends at
	for i := range runs {
		for _, p := range phrases {
			// Unicode case folding, as the index's: ς with σ, µ with μ, which lowering alone keeps apart
			if i+len(p) <= len(runs) && slices.EqualFunc(words[i:i+len(p)], p, strings.EqualFold) {
				for k := i; k < i+len(p); k++ {
					mark[k] = true
				}
				if first < 0 {
					first, last, hit = i, i+len(p)-1, runs[i].field
				}
			}
		}
	}
	// Each field in one forward pass; marked runs next to each other in a field share one mark (»NONCE_THINK«, as the
	// index's snippet marked a phrase), so a « or » the user wrote is never taken for one of ours.
	out = slices.Clone(fields)
	for i := 0; i < len(runs); {
		f := runs[i].field
		s, pos := fields[f], 0
		var b strings.Builder
		for ; i < len(runs) && runs[i].field == f; i++ {
			if !mark[i] {
				continue
			}
			j := i
			for j+1 < len(runs) && runs[j+1].field == f && mark[j+1] {
				j++
			}
			b.WriteString(s[pos:runs[i].from])
			if first >= i && first <= j {
				at = b.Len()
			}
			b.WriteString("»" + s[runs[i].from:runs[j].to] + "«")
			if last >= i && last <= j {
				hitEnd, endAt = f, b.Len()
			}
			pos, i = runs[j].to, j
		}
		if pos > 0 {
			out[f] = b.String() + s[pos:]
		}
	}
	return hit, at, hitEnd, endAt, out
}

// plain is a word as the word index compares it (remove_diacritics 2): lowered, without combining marks, and each
// letter of Latin-1 and Latin Extended-A with a canonical decomposition as its base letter (č is c; ł and ø, which
// have none, stay). shortcut: other blocks keep their diacritics, so such a hit's snippet may not be marked or
// centered; upgrade with Unicode's decomposition tables if one shows.
func plain(w string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		if r >= 0xC0 && r <= 0x17F && latinBase[r-0xC0] != '?' {
			return rune(latinBase[r-0xC0])
		}
		return r
	}, strings.ToLower(w))
}

// latinBase is the base letter of U+00C0 to U+017F, lowered, or ? where the letter has no canonical decomposition.
const latinBase = "aaaaaa?ceeeeiiii?nooooo??uuuuy??aaaaaa?ceeeeiiii?nooooo??uuuuy?y" +
	"aaaaaaccccccccdd??eeeeeeeeeegggggggghh??iiiiiiiii???jjkk?llllll????nnnnnn???oooo" +
	"oo??rrrrrrsssssssstttt??uuuuuuuuuuuuwwyyyzzzzzz?"

// markSubstring puts » and « around the occurrence of sub in s that starts at byte from, the one the index matched,
// ignoring case a rune at a time; others are not marked, as spaces collapsed for display can make one look alike.
// It also returns where the mark starts and how many bytes it takes, marks included (-1, 0: none).
func markSubstring(s, sub string, from int) (string, int, int) {
	r, low, n := []rune(s), lowerRunes(s), lowerRunes(sub)
	i := runeIndex(low, n, utf8.RuneCountInString(s[:min(from, len(s))]))
	if i < 0 || len(n) == 0 {
		return s, -1, 0
	}
	head, mark := string(r[:i]), "»"+string(r[i:i+len(n)])+"«"
	return head + mark + string(r[i+len(n):]), len(head), len(mark)
}

// lowerRunes is s lowered a rune at a time, so its positions are s's runes' even where a whole-string lowering would
// change a letter's length (İ).
func lowerRunes(s string) []rune {
	r := []rune(s)
	for i := range r {
		r[i] = foldRune(r[i])
	}
	return r
}

// foldRune is r's Unicode case-fold class, told by its smallest member, so ς, σ and Σ (or µ, μ and Μ) are one rune.
func foldRune(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return least
}

// runeIndex is where n first starts in h at or after from, or -1.
func runeIndex(h, n []rune, from int) int {
	for i := from; i+len(n) <= len(h); i++ {
		if slices.Equal(h[i:i+len(n)], n) {
			return i
		}
	}
	return -1
}

// unreadEvent stands for an event row that cannot be scanned: never the driver's error, which can quote the value.
const unreadEvent = "an event cannot be read"

// eventSpeakers and eventKinds are the ones TRACE writes to an event (parse.go, codex.go, ingest.go).
var (
	eventSpeakers = map[string]bool{"user": true, "program": true, "assistant": true, "subagent": true, "advisor": true,
		"harness": true, "model-summary": true, "tool": true, "relay": true}
	eventKinds = map[string]bool{"prompt": true, "steering": true, "answer": true, "refusal": true, "suggestion": true,
		"command": true, "reply": true, "thinking": true, "tool_call": true, "tool_result": true, "injected": true,
		"boundary": true, "summary": true, "relay": true, "handback": true, "alarm": true}
)

// storedID says whether a session id is one TRACE stores: a transcript's, of letters, digits, - and _, and no secret
// that redact knows (a token has that shape too; Codex).
func storedID(id string) bool {
	return idShape.MatchString(id) && redacted(id) == id && foldRedacted(id) == id // whole or folded (207)
}

var idShape = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

// storedRole says whether a session's role is one TRACE writes: a configured one, a fixed one, or a project's
// (config.go roleFor, folderRole; codex.go). shortcut: a role renamed in the config since shows as unreadable on old
// sessions; upgrade if that bites.
func storedRole(role string) bool {
	if foldRedacted(role) != role { // a role stored before task 207 spelling a token as a folder name does
		return false
	}
	if role == "other" || role == "subagent" || role == "worker" || projectRoleRe.MatchString(role) {
		return true
	}
	return slices.ContainsFunc(cfg.Roles, func(r roleRule) bool { return r.Name == role })
}

var projectRoleRe = regexp.MustCompile(`^project:[a-z0-9-]*$`)

const showHint = "open a hit with: trace show <session>#<seq>"

// windowList is a search with no words (SPEC Q2): what was said in the window, oldest first.
func windowList(db *sql.DB, n int, filter string, args []any, oneline bool) error {
	mended := rolesMended(db) // before the rows (searchTry)
	fresh, freshArgs := mendedColumn(db)
	rows, err := db.Query(`select e.ts, s.role, e.speaker, e.kind, e.session_id, e.seq, `+eventText+`, `+fresh+`
		from event e join session s on s.id = e.session_id where 1=1`+filter+` order by e.ts, e.seq limit ?`, append(append(freshArgs, args...), n)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	hits := 0
	for rows.Next() {
		var ts, role, speaker, kind, sid, text string
		var seq int
		var isFresh bool
		if rows.Scan(&ts, &role, &speaker, &kind, &sid, &seq, &text, &isFresh) != nil {
			fmt.Println(unreadEvent)
			hits++
			continue
		}
		text = strings.Join(strings.Fields(shownText(text, isFresh)), " ") // before the clip, which could cut a secret's prefix off (task 207)
		if oneline { // a time-only search keeps -oneline too (review 7f26b562)
			hitOneLine(ts, speaker, kind, sid, seq, text)
		} else {
			hitLine(ts, shownRole(role, mended), speaker, kind, sid, seq, clip(text, 300))
		}
		hits++
	}
	if hits == 0 {
		fmt.Println("nothing said in that window")
	} else {
		fmt.Println(showHint)
	}
	return rows.Err()
}

// show prints a hit and the n events before and after it in its session (SPEC Q3).
func show(db *sql.DB, ref string, n int, all bool) error {
	mended := rolesMended(db) // before the rows (searchTry)
	sid, seq, err := hitRef(db, ref)
	if err != nil {
		return err
	}
	fresh, args := mendedColumn(db)
	kinds, args := "", append(args, sid, seq-n, seq+n)
	if !all {
		kinds, args = " and (e.seq = ? or e.kind in ("+defaultKinds+"))", append(args, seq)
	}
	rows, err := db.Query(`select e.ts, s.role, e.speaker, e.kind, e.seq, `+eventText+`, `+fresh+`
		from event e join session s on s.id = e.session_id
		where e.session_id = ? and e.seq between ? and ?`+kinds+` order by e.seq`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var ts, role, speaker, kind, text string
		var s int
		var isFresh bool
		if rows.Scan(&ts, &role, &speaker, &kind, &s, &text, &isFresh) != nil {
			fmt.Println(unreadEvent)
			continue
		}
		mark := ""
		if s == seq {
			mark, found = "▶ ", true
		}
		fmt.Print(mark)
		hitLine(ts, shownRole(role, mended), speaker, kind, sid, s, strings.ReplaceAll(clip(shownText(text, isFresh), 2000), "\n", "\n  "))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("session %s has no event #%d", short(sid), seq)
	}
	return nil
}

// hitRef reads <session>#<seq> into the one session whose id starts with it and the event number.
func hitRef(db *sql.DB, ref string) (sid string, seq int, err error) {
	prefix, num, ok := strings.Cut(strings.ReplaceAll(ref, " ", ""), "#")
	seq, err = strconv.Atoi(num)
	if !ok || err != nil || len(prefix) < 8 {
		return "", 0, fmt.Errorf("show needs <session>#<seq>, the session as search prints it (8 characters or more), with any flag before it: trace show -n 5 %s", "2fb287f6#120")
	}
	ids, err := sessionsStarting(db, prefix)
	switch {
	case err != nil:
		return "", 0, err
	case len(ids) == 0:
		return "", 0, fmt.Errorf("no session starts with %s", prefix)
	case len(ids) > 1:
		return "", 0, fmt.Errorf("several sessions start with %s: %s; give more of the id", prefix, strings.Join(ids, ", "))
	}
	return ids[0], seq, nil
}

func sessionsStarting(db *sql.DB, prefix string) ([]string, error) {
	rows, err := db.Query(`select id from session where substr(id, 1, ?) = ? order by id limit 10`, len(prefix), prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil || !storedID(id) {
			return nil, fmt.Errorf("a session that starts with %s cannot be read", redacted(prefix))
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
