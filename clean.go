package main

import (
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode/utf8"
)

// The one place secrets are removed before anything is stored (a single redaction choke point).
// The raw copy is not redacted: it is a byte copy of a transcript that already sits on this disk.
type secretPattern struct {
	name string
	re   *regexp.Regexp
}

var secretPatterns = []secretPattern{
	// First, so no other pattern takes part of a cookie and hides the rest. A JSON key takes its string or array (over
	// lines too); a plain header, which must start with a name=value pair (or "a=b" quoted), takes the rest of the line
	// but stops at an unescaped quote or a \n escape, where a JSON string holding it ends.
	{"cookie", regexp.MustCompile(`(?i)["'](?:set-)?cookie["'][ \t]*:\s*(?:"(?:[^"\\]|\\.)*"|\[(?:[^\]"]|"(?:[^"\\]|\\.)*")*\])|\b(?:set-)?cookie(?:[ \t]*[:=][ \t]+(?:"[^"\r\n\\=]*=[^"\r\n\\]*"|`+headerPair+`)(?:;[ \t]*`+headerPair+`)*|[ \t]*[:=]`+cookiePair+`)|\[REDACTED:cookie\](?:;[ \t]*\[REDACTED:[a-z-]+\])+(?:;[ \t]*`+headerPair+`)*`)},
	// ("Cookie: a=1; b=2" is a header, whose values take every cookie octet (a=b&c); a key among its pairs ends it in a
	// first pass, so a later pass takes a redacted header and the markers after it on to its pairs (task 211); a bare
	// word after it is no pair, as a shell's next command can stand there. "Cookie:a=1" with no space is taken as an
	// unquoted shell word, which any ; ends and | & < > ( ) end too.)
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)},
	{"openrouter-key", regexp.MustCompile(`sk-or-v1-[A-Za-z0-9]{20,}`)},
	{"sk-key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`)},
	// The prefixes no word holds need no word boundary before them, so a key glued to a flag (-dghp_...) is one (Codex).
	{"github-token", regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}`)},
	{"github-pat", regexp.MustCompile(`github_pat_[A-Za-z0-9_]{22,}`)},
	{"slack-webhook", regexp.MustCompile(`(?i:https://hooks\.slack\.com)/services/+[A-Za-z0-9]+(?:/+[A-Za-z0-9]+){0,2}`)}, // a host has no case; its 3 parts
	{"sendgrid-key", regexp.MustCompile(`SG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}`)}, // no \b after either: a key can end in -
	{"db-url-credentials", regexp.MustCompile(`\b(?:postgres(?:ql)?|mysql|mongodb(?:\+srv)?|redis|amqp)://[^:@/\s]+:[^@/\s]+@`)},
	{"google-oauth-secret", regexp.MustCompile(`GOCSPX-[A-Za-z0-9_-]{20,}`)},
	{"mailgun-key", regexp.MustCompile(`\bkey-[0-9a-f]{32}\b`)},
	{"aws-key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
	{"bearer", regexp.MustCompile(`(?i)\bbearer[\s\x{00A0}]+[A-Za-z0-9._~+/-]{20,}=*`)}, // a no-break space too (task 211)
	// A password or secret's quoted value goes whole, whatever its length; a token's or key's needs 16 characters, as
	// "unexpected token: "return"" is a parser's words.
	{"assigned-secret", regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:SECRET|PASSWORD|PASSWD)["']?\s*[:=]\s*(?:"(?:[^"\\\n]|\\.)+"|'(?:[^'\\\n]|\\.)+'|["']?[A-Za-z0-9._~+/-]{16,})`)},
	// A key's value goes whole, colons included ("id:private" keeps no part).
	{"assigned-secret", regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:API[_-]?KEY|TOKEN)["']?\s*[:=]\s*(?:"(?:[^"\s\\]|\\.){16,}"|'(?:[^'\s\\]|\\.){16,}'|["']?[A-Za-z0-9._~+/:%=-]{16,})`)},
}

// cookiePair is one name=value of a plain cookie header (RFC 6265 shape) or an earlier redaction's marker: the value is
// quoted (JSON-escaped too) or runs to a space, a quote, a backtick, a backslash, a comma or a semicolon, so the match
// never takes text around the header (a shell argument's quote, the next option, a JSON string's end). A marker may
// follow more cookie header names ("Cookie: Cookie:[REDACTED:sk-key]"), so one pass takes a nest of them (task 211).
const cookiePair = `(?:` + cookieMarker + `|` + cookieName + `(?:` + cookieQuoted + `|[^\s;"'` + "`" + `\\,|&<>()]*))`

// headerPair is cookiePair in a header with a space after its colon: the value takes every cookie octet (RFC 6265),
// apostrophes and backticks too when a value character follows them (it's, a''b), so a shell argument's closing quote
// still ends it (and a value ending in one ends before it: task 214).
const headerPair = `(?:` + cookieMarker + `|` + cookieName + `(?:` + cookieQuoted + `|(?:[^\s;"'` + "`" + `\\,]|['` + "`" + `]+[^\s;"'` + "`" + `\\,])*))`
// (after a run of quotes, | & < > ( ) are cookie octets too, so 'Cookie: sid=x'|tee takes '|tee: telling a closing
// shell quote needs the quote it closes, task 214; a value is never left visible for it, sid=abc'&x; Codex)

const (
	cookieMarker = `(?:(?:set-)?cookie[ \t]*[:=][ \t]*)*\[REDACTED:[a-z-]+\]`
	cookieName   = `[^\s=;"'` + "`" + `\\,]+=`
	cookieQuoted = `"[^"\r\n\\]*"|\\"[^"\r\n\\]*\\"`
)

// foldedPatterns are the token kinds as a folder's name spells them (folderName: every character not a letter or a
// digit becomes "-", any case), for a role or a transcript folder made from a path that held one (task 207). Only the
// kinds with a fixed prefix: a password, cookie, bearer, key or database URL folded is a shape ordinary folder names
// have ("password-manager-application"), so those are caught only where the path is still whole (SPEC P4).
var foldedPatterns = []secretPattern{
	{"openrouter-key", regexp.MustCompile(`(?i)sk-or-v1-[a-z0-9]{20,}`)},
	{"sk-key", regexp.MustCompile(`(?i)\bsk-[a-z0-9-]{20,}`)},
	{"github-token", regexp.MustCompile(`(?i)gh[pousr]-[a-z0-9]{30,}`)}, // glued to a word too, as the whole kinds are
	{"github-pat", regexp.MustCompile(`(?i)github-pat-[a-z0-9-]{22,}`)},
	{"slack-webhook", regexp.MustCompile(`(?i)https---hooks-slack-com-services-+[a-z0-9]+(?:-+[a-z0-9]+){0,2}`)}, // its 3 parts, not the folders after (Codex)
	{"sendgrid-key", regexp.MustCompile(`(?i)\bsg-[a-z0-9-]{22}-[a-z0-9-]{43}`)},
	{"google-oauth-secret", regexp.MustCompile(`(?i)gocspx-[a-z0-9-]{20,}`)},
	{"mailgun-key", regexp.MustCompile(`(?i)\bkey-[0-9a-f]{32}\b`)},
	{"aws-key", regexp.MustCompile(`(?i)\bakia[0-9a-z]{16}\b`)},
	{"jwt", regexp.MustCompile(`(?i)\beyj[a-z0-9-]{10,}-[a-z0-9-]{10,}-[a-z0-9-]{10,}`)},
}

// secretSpan is one match of a secret pattern: where, which kind, and the marker that replaces it.
type secretSpan struct {
	from, to   int
	kind, mark string
}

// spans are the union of every match of every pattern in s from every start (task 211), so a secret that starts inside
// another's match is covered whole. Go's regexp finds where a match can start; from there cover runs every start at
// once. skip leaves a start out (foldedName's). cover takes every parse, not only Go's first: a cookie pair's marker
// read as a name takes the value after it ("Cookie: [REDACTED:sk-key]=x" takes x), and private-key's lazy body would
// reach any later END, so private-key keeps Go's matches, looked for again from the last five characters of each (two
// keys can share "-----").
func spans(s string, patterns []secretPattern, mark func(kind string) string, skip func(kind string, at int) bool) []secretSpan {
	var out []secretSpan
	for _, p := range patterns {
		for pos := 0; pos < len(s); {
			ix := p.re.FindStringIndex(s[pos:])
			if ix == nil {
				break
			}
			a, b := pos+ix[0], pos+ix[1]
			if p.name == "private-key" {
				out = append(out, secretSpan{a, b, p.name, mark(p.name)})
				pos = max(a+1, b-5)
				continue
			}
			var found [][2]int
			found, pos = cover(programs[p.re], s, a, b, func(at int) bool { return skip != nil && skip(p.name, at) })
			for _, f := range found {
				out = append(out, secretSpan{f[0], f[1], p.name, mark(p.name)})
			}
		}
	}
	return out
}

// programs are the patterns' compiled programs, for cover.
var programs = map[*regexp.Regexp]*syntax.Prog{}

func init() {
	for _, list := range [][]secretPattern{secretPatterns, foldedPatterns} {
		for _, p := range list {
			r, err := syntax.Parse(p.re.String(), syntax.Perl) // as regexp.Compile parses it
			if err == nil {
				programs[p.re], err = syntax.Compile(r.Simplify())
			}
			if err != nil {
				panic(err)
			}
		}
	}
}

// threads are an NFA's live states, one thread each, with the start it came from, in the order they were added.
type threads struct {
	sparse, dense []uint32
	start         []int
}

func newThreads(n int) *threads { return &threads{make([]uint32, n), make([]uint32, 0, n), make([]int, n)} }

func (t *threads) has(pc uint32) bool {
	i := t.sparse[pc]
	return int(i) < len(t.dense) && t.dense[i] == pc
}

func (t *threads) put(pc uint32, start int) {
	t.sparse[pc] = uint32(len(t.dense))
	t.dense = append(t.dense, pc)
	t.start[pc] = start
}

// cover runs prog over s from a with a thread from every start while any thread is alive or the start lies inside what
// has matched or inside s[a:b], Go's match (so a skipped start is not handed back to Go, which would find the end of the
// next one again), its assertions on the text's real neighbours (no slice-made word boundary). A state holds one
// thread, the earliest start's (threads are added in start order), so the run is linear. It returns the matches'
// union, joined as found, and where it stopped, past a.
func cover(prog *syntax.Prog, s string, a, b int, skip func(int) bool) ([][2]int, int) {
	cur, next := newThreads(len(prog.Inst)), newThreads(len(prog.Inst))
	var out [][2]int
	end := b
	var add func(l *threads, pc uint32, start, i int)
	add = func(l *threads, pc uint32, start, i int) {
		if l.has(pc) {
			return
		}
		l.put(pc, start)
		switch in := &prog.Inst[pc]; in.Op {
		case syntax.InstAlt, syntax.InstAltMatch:
			add(l, in.Out, start, i)
			add(l, in.Arg, start, i)
		case syntax.InstNop, syntax.InstCapture:
			add(l, in.Out, start, i)
		case syntax.InstEmptyWidth:
			if syntax.EmptyOp(in.Arg)&^emptyAt(s, i) == 0 {
				add(l, in.Out, start, i)
			}
		case syntax.InstMatch:
			for len(out) > 0 && out[len(out)-1][1] > start { // matches end in order: join the ones this overlaps
				start = min(start, out[len(out)-1][0])
				out = out[:len(out)-1]
			}
			out = append(out, [2]int{start, i})
			end = max(end, i)
		}
	}
	for i := a; ; {
		if (i == a || len(cur.dense) > 0 || i < end) && !skip(i) {
			add(cur, uint32(prog.Start), i, i)
		}
		if len(cur.dense) == 0 && i >= end && i > a || i >= len(s) {
			return out, max(i, a+1)
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		next.dense = next.dense[:0]
		for _, pc := range cur.dense {
			if in := &prog.Inst[pc]; stepRune(in, r) {
				add(next, in.Out, cur.start[pc], i+w)
			}
		}
		cur, next = next, cur
		i += w
	}
}

// emptyAt is which empty-width assertions hold at offset i of s, as regexp reads its neighbours.
func emptyAt(s string, i int) syntax.EmptyOp {
	r1, r2 := rune(-1), rune(-1)
	if i > 0 {
		r1, _ = utf8.DecodeLastRuneInString(s[:i])
	}
	if i < len(s) {
		r2, _ = utf8.DecodeRuneInString(s[i:])
	}
	return syntax.EmptyOpContext(r1, r2)
}

// joined are found sorted by start with each run of overlapping spans made one, named and marked by the one that
// starts first (the earlier pattern on a tie).
func joined(found []secretSpan) []secretSpan {
	found = slices.Clone(found)
	slices.SortStableFunc(found, func(a, b secretSpan) int { return a.from - b.from })
	var out []secretSpan
	for _, f := range found {
		if n := len(out); n > 0 && f.from < out[n-1].to {
			out[n-1].to = max(out[n-1].to, f.to)
		} else {
			out = append(out, f)
		}
	}
	return out
}

// replaceSpans replaces each run of overlapping spans in s once, by its first one's mark.
func replaceSpans(s string, found []secretSpan) string {
	var b strings.Builder
	at := 0
	for _, r := range joined(found) {
		b.WriteString(s[at:r.from] + r.mark)
		at = r.to
	}
	return b.String() + s[at:]
}

// inOriginal maps an offset of s with the runs rs replaced back onto s: inside a marker, to its run's start or end.
// Each run's marker offset and the shift after it are kept, so a lookup is a binary search (thousands of cookie headers
// finished by markers stay linear; Codex).
type inOriginal struct {
	rs         []secretSpan
	at, shift []int
}

func newInOriginal(rs []secretSpan) inOriginal {
	m := inOriginal{rs, make([]int, len(rs)), make([]int, len(rs))}
	shift := 0
	for i, r := range rs {
		m.at[i] = r.from - shift
		shift += r.to - r.from - len(r.mark)
		m.shift[i] = shift
	}
	return m
}

func (m inOriginal) of(x int, end bool) int {
	i, _ := slices.BinarySearch(m.at, x) // the first marker starting at or after x
	if i--; i < 0 {
		return x
	}
	if r := m.rs[i]; x < m.at[i]+len(r.mark) {
		if end {
			return r.to
		}
		return r.from
	}
	return x + m.shift[i]
}

// secretSpans are the whole kinds' matches in s and the ones a marker finishes (a cookie header whose pair was a key):
// each later pass runs on s with the earlier matches replaced, and its matches are mapped back onto s, until the
// replaced text stops changing. Each pass that changes it covers more of s or joins runs, so it ends.
func secretSpans(s string) []secretSpan {
	all := spans(s, secretPatterns, wholeMark, nil)
	for last := s; ; {
		t := replaceSpans(s, all)
		if t == last {
			break
		}
		last = t
		back := newInOriginal(joined(all))
		more := spans(t, secretPatterns, wholeMark, nil)
		if len(more) == 0 {
			break
		}
		for _, m := range more {
			all = append(all, secretSpan{back.of(m.from, false), back.of(m.to, true), m.kind, m.mark})
		}
	}
	return all
}

func wholeMark(kind string) string  { return "[REDACTED:" + kind + "]" }
func foldedMark(kind string) string { return "redacted-" + kind }

// foldRedacted is a folder-name-shaped s with the token kinds it spells replaced by redacted-<kind> (task 207).
func foldRedacted(s string) string { return replaceSpans(s, spans(s, foldedPatterns, foldedMark, nil)) }

// redactedFolded is s, shown, with what foldedName takes from it as a path replaced in s itself: whole kinds marked
// [REDACTED:kind], folded ones redacted-kind (task 211).
func redactedFolded(s string) string {
	p := strings.TrimPrefix(s, `\\?\`)
	_, found := pathSpans(p)
	byteOf := make([]int, 0, len(p)+1) // a rune index of p to its byte offset
	for i := range p {
		byteOf = append(byteOf, i)
	}
	byteOf = append(byteOf, len(p))
	for i := range found {
		found[i].from, found[i].to = byteOf[found[i].from], byteOf[found[i].to]
	}
	return s[:len(s)-len(p)] + replaceSpans(p, found)
}

// foldedName is folderName(path) with the secrets pathSpans finds replaced; a whole kind's marker is folded as redacting
// the path before folding it gave, so roles already stored stay the same. It is not folded again whole: the role has
// lost its folder separators, so a whole fold reads keys across folders and inside markers that are not there, and
// would merge two projects; a role whose folders, joined, spell a key fails storedRole and shows unreadable instead.
func foldedName(path string) string {
	f, found := pathSpans(strings.TrimPrefix(path, `\\?\`))
	for i, m := range found {
		if strings.HasPrefix(m.mark, "[") {
			found[i].mark = folderName(m.mark)
		}
	}
	return replaceSpans(f, found)
}

// pathSpans are the secrets of the path p as runs of its folded spelling f (folderName: one ASCII character for each
// rune of p), found in one pass so neither kind breaks the other's match (task 211): the whole kinds on p as given,
// marked [REDACTED:kind], and the folded ones on f, marked redacted-kind; where both match, the longer run goes, as
// overlapping runs are joined (a folded github-pat- past a whole one a - ended; Codex).
func pathSpans(p string) (string, []secretSpan) {
	f := strings.ToLower(notAlnum.ReplaceAllString(p, "-")) // folderName's fold, its prefix already off
	at := make([]int, len(p)+1) // a byte offset of p to its rune's index, which is its offset in f
	var sep []bool              // a rune index of p: a folder separator there
	n := 0
	for i, r := range p {
		at[i] = n
		sep = append(sep, r == '\\' || r == '/')
		n++
	}
	at[len(p)] = n
	var found []secretSpan
	for _, m := range secretSpans(p) {
		found = append(found, secretSpan{at[m.from], at[m.to], m.kind, m.mark})
	}
	// A folded key lies inside one folder's name, so it is looked for folder by folder and never takes the folders after
	// it (Codex: a folded-only SK- inside a whole key); whole keys are matched on the whole path above. A Slack webhook's
	// credentials are its path, so its folded spelling is looked for over the whole path.
	for _, fp := range foldedPatterns {
		for c := 0; c <= n; {
			e := c
			for e < n && (fp.name == "slack-webhook" || !sep[e]) {
				e++
			}
			for _, m := range spans(f[c:e], []secretPattern{fp}, foldedMark, nil) {
				m.from, m.to = m.from+c, m.to+c
				found = append(found, m)
			}
			c = e + 1
		}
	}
	return f, found
}

// stepRune says whether a rune instruction consumes r.
func stepRune(in *syntax.Inst, r rune) bool {
	switch in.Op {
	case syntax.InstRune:
		return in.MatchRune(r)
	case syntax.InstRune1:
		return r == in.Rune[0]
	case syntax.InstRuneAny:
		return true
	case syntax.InstRuneAnyNotNL:
		return r != '\n'
	}
	return false
}

// redacted is s with its secrets replaced, for text stored outside events (SPEC P1).
func redacted(s string) string { r, _ := redact(s); return r }

// redact replaces secrets with a marker and says which kinds it found ("" when none): every kind is matched on the text
// as given, overlapping matches are replaced once, and every kind that matched is named (task 211).
func redact(s string) (string, string) {
	found := secretSpans(s)
	kinds := make([]string, len(found))
	for i, f := range found {
		kinds[i] = f.kind
	}
	return replaceSpans(s, found), kindsIn(strings.Join(kinds, ","))
}

// kindsIn is the secret kinds named in a comma-separated list, each once, in the order redact checks them.
func kindsIn(list string) string {
	named := map[string]bool{}
	for _, k := range strings.Split(list, ",") {
		named[k] = true
	}
	var out []string
	for _, p := range secretPatterns {
		if named[p.name] {
			out = append(out, p.name)
			delete(named, p.name) // two patterns share assigned-secret
		}
	}
	return strings.Join(out, ",")
}

type anchorHit struct{ typ, value string }

var (
	pathRe = regexp.MustCompile(`(?:[A-Za-z]:[\\/])?(?:[\w.-]+[\\/])+[\w.-]+\.(?:md|go|mjs|js|ts|json|jsonl|py|sh|txt|yaml|yml|toml|db|ps1|html|csv)\b`)
	urlRe  = regexp.MustCompile(`https?://[^\s<>"'\x60)\]]+`)
)

// anchors extracts code-made tags: tools, paths, urls and the configured extra ones. Commit ids are text, not tags
// (SPEC G5).
func anchors(text, kind, toolName string) []anchorHit {
	var out []anchorHit
	seen := map[string]bool{}
	put := func(t, v string) {
		if !seen[t+v] {
			seen[t+v] = true
			out = append(out, anchorHit{t, v})
		}
	}
	if toolName != "" {
		put("tool", toolName)
	}
	switch kind {
	case "thinking", "injected", "summary":
		return out // anchors come from what was said or done, not from reasoning or re-sent text
	}
	textAnchors(text, put)
	if (kind == "prompt" || kind == "steering") && pinRe.MatchString(text) {
		put("pin", "user")
	}
	return out
}

// textAnchors puts the paths, the configured extra anchors and the urls a text names.
func textAnchors(text string, put func(typ, value string)) {
	slashed := strings.ReplaceAll(text, `\`, "/")
	for _, m := range pathRe.FindAllString(slashed, 200) {
		put("path", m)
	}
	for _, a := range extraAnchors {
		for _, m := range a.re.FindAllString(text, 50) {
			put(a.name, m)
		}
	}
	for _, m := range urlRe.FindAllString(text, 50) {
		put("url", strings.TrimRight(m, ".,;:"))
	}
}

// secretNamed is a text that held a secret or names a kind of one: a lesson's evidence never splits such a result at
// JSON's punctuation (SPEC L1).
var secretNamed = regexp.MustCompile(`(?i)\[REDACTED:|password|passwd|pwd|secret|token|api[ _-]?key|credential`)

// splitsAtJSON says a lesson's evidence may split this redacted result at JSON's punctuation (SPEC L1): not when it names a
// secret, was cut at import, or holds a JSON escape other than \\ (\u, \/, \n...), which can hide the space or text a pattern needs.
func splitsAtJSON(text string) bool {
	return !secretNamed.MatchString(withoutTokenCounts(text)) && !strings.Contains(text, " chars cut, full text in the raw copy") && !strings.Contains(strings.ReplaceAll(text, `\\`, ""), `\`) // a path's \\ hides no space
}

// hidesSecret says splitting this result at JSON's punctuation shows a secret the redactor missed in it whole, so it is
// no lesson's evidence at all (SPEC L1).
func hidesSecret(text string) bool { _, kinds := redact(wordsSpaced(text)); return kinds != "" }

// wordsSpaced is text split at JSON's punctuation with its words one ASCII space apart, as the matcher sees them: a
// no-break space splits words for strings.Fields but is no \s for the redaction patterns.
func wordsSpaced(text string) string { return strings.Join(strings.Fields(jsonSpaced(text)), " ") }

// tokenCounts are fields named like a model's usage counters ("…_tokens") whose value is a number. Such a number could
// be a code, but the same field written with spaces is quotable too, and no pattern redacts a bare number (SPEC L1's bar).
// Only the word "tokens" leaves the field's name: password_reset_tokens still names a password.
var tokenCounts = regexp.MustCompile(`(?i)"\w*_?tokens"\s*:\s*\d+\s*[,}]`)

func withoutTokenCounts(text string) string {
	return tokenCounts.ReplaceAllStringFunc(text, func(s string) string { return tokensWord.ReplaceAllString(s, "count") })
}

var tokensWord = regexp.MustCompile(`(?i)tokens`)
