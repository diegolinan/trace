package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// ruleTypedKinds are the kinds of event that carry words the user typed: prompts, steering, the words of a denied tool
// call and an answer to a question (SPEC D1).
const ruleTypedKinds = `('prompt', 'steering', 'refusal', 'answer')`

// answerLabel is a field's label at a line's start in a stored answer: never words of anybody, and a quote never
// spans two fields (Codex reviews of 228).
var answerLabel = regexp.MustCompile(`(?m)^(Q|A|Note): `)

// ruleAddCall matches a tool call that runs trace rule add, for callerSession's fallback.
var ruleAddCall = regexp.MustCompile(`(?i)trace(?:\.exe)?\\?["']?\s+rule\s+add\b`)

// recordCmds are the subcommands of rule, the user's rules and decisions (SPEC D1 to D3), and of lesson, what agents
// learned by testing (L1 to L3), with how each command is used.
var recordCmds = map[string]struct {
	subs  map[string]func(*sql.DB, opts, io.Writer) error
	usage string
}{
	"rule": {map[string]func(*sql.DB, opts, io.Writer) error{"add": ruleAdd, "drop": ruleDrop, "list": ruleList, "text": ruleText},
		`rule needs add -quote "<the user's words>" -text "<what it is about or decides>" [-decision] [-replaces <id>], text -text "<words>" <id>, drop <id> or list [-all]`},
	"lesson": {map[string]func(*sql.DB, opts, io.Writer) error{"add": lessonAdd, "drop": lessonDrop, "list": lessonList},
		`lesson needs add -text "<the lesson>" -evidence "<words of a tool result>" [-machine] [-about "<regexp>"] [-replaces <id>], drop <id> or list [-all]`},
}

// recordWait is how long rule add and lesson add wait for another process's import (SPEC D1).
var recordWait = time.Minute

// notFound is add's refusal when nothing in the session holds the quoted words.
type notFound struct{ error }

// cmdRecords runs the subcommand of rule or lesson (o.cmd) named first in o.args. It reads what is new first, as task
// does, so the message or tool result quoted is in the store; add waits for another process's import (SPEC D1).
func cmdRecords(o opts) error {
	run := recordCmds[o.cmd].subs[first(o.args)]
	if run == nil {
		return usageError{errors.New(recordCmds[o.cmd].usage)}
	}
	wait := time.Duration(0)
	if first(o.args) == "add" {
		wait = recordWait
	}
	imported := importLocked(o.dbPath, waitFor(wait), o.importFn(o.cmd))
	if err := quietSkip(imported); err != nil {
		fmt.Fprintf(os.Stderr, "trace: import before %s failed, using what is stored: %s\n", o.cmd, shown(err))
	}
	db, err := o.open(openDB)
	if err != nil {
		return err
	}
	defer db.Close()
	err = run(db, o, os.Stdout)
	if errors.Is(imported, errSkipped) && errors.As(err, new(notFound)) {
		return fmt.Errorf("%w\nanother TRACE import was still running after a minute, so the newest messages may not be read yet; retry in a minute", err)
	}
	return err
}

func first(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// ruleAdd ties a record to the newest message of the user in the calling session that holds the quote (SPEC D1).
func ruleAdd(db *sql.DB, o opts, w io.Writer) error {
	quote := ruleWords(o.quote)
	short := len(quote) < 3 // only as the whole message, with the agent's reading (SPEC D1b)
	if err := ruleFlagsCheck(o, len(quote), short); err != nil {
		return err
	}
	session := callerSession(db)
	ev, said, err := ruleMessage(db, session, quote, short, o.decision)
	if err != nil {
		return err
	}
	var kind string
	db.QueryRow(`select kind from event where id = ?`, ev).Scan(&kind)
	if kind == "suggestion" { // the record says the user sent it by accepting the model's words (SPEC D1, I12)
		o.text = strings.TrimSpace(o.text + " (sent by accepting a suggestion)")
	}
	now := clockNow().UTC().Format(time.RFC3339)
	return writeTx(db, w, func(w io.Writer) error {
		// both under the write lock, so two adds at once cannot both pass them (publish review 6f16371a0766), as lessonAdd
		if o.replaces != "" && !inForce(db, "rule", o.replaces) {
			return fmt.Errorf("rule %s is not in force; nothing stored", o.replaces)
		}
		if id, err := overlapping(db, ev, quote, o.replaces); err != nil || id != 0 {
			if err != nil {
				return err
			}
			return fmt.Errorf("those words are already recorded in force as #%d (trace rule list); nothing stored", id)
		}
		res, err := db.Exec(`insert into rule(event_id, quote, decision, session_id, added_at, about, reading)
		values (?, ?, ?, nullif(?, ''), ?, coalesce(nullif(?, ''), (select about from rule where id = ?)), nullif(?, ''))`, ev, said, o.decision, session, now, o.about, o.replaces, redacted(o.text))
		return recorded(db, "rule", res, err, said, session, now, o.replaces, w)
	})
}

// ruleFlagsCheck is why rule add's flags store nothing, or nil (SPEC D1, D1b, D11).
func ruleFlagsCheck(o opts, words int, short bool) error {
	switch {
	case words == 0 || short && o.text == "":
		return usageError{errors.New(`rule add needs -quote "<the user's words>", at least 3 words of one message, or a whole message of 1 or 2 words with -text "<what it decided>"; nothing stored`)}
	case len([]rune(o.text)) > 200:
		n := len([]rune(o.text))
		return usageError{fmt.Errorf(`rule add -text is %d characters, at most 200: cut %d or more; nothing stored`, n, n-200)}
	}
	if _, err := regexp.Compile(o.about); err != nil {
		return usageError{fmt.Errorf("-about %q is not a regexp (%v); nothing stored", o.about, err)}
	}
	return nil
}

// recorded says what an insert into table (rule or lesson) recorded and puts the one it replaces out of force (SPEC
// D1, L1).
func recorded(db *sql.DB, table string, res sql.Result, err error, said, session, now, replaces string, w io.Writer) error {
	if err != nil {
		return err
	}
	id, _ := res.LastInsertId()
	fmt.Fprintf(w, "%s %d recorded: %q\n", table, id, said)
	if replaces != "" {
		res, err := db.Exec(`update `+table+` set out_at = ?, out_session = nullif(?, ''), replaced_by = ? where id = ? and out_at is null`, now, session, id, replaces)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("%s %s is not in force, so it cannot be replaced; nothing stored", table, replaces)
		}
		fmt.Fprintf(w, "replaces %s\n", replaces)
	}
	return nil
}

// errOldAnswer refuses words found only in an answer stored before its format was marked whose line the mend could not
// read again: its question's lines cannot be told from the user's answer (task 228).
var errOldAnswer = errors.New("those words are in an answer stored before TRACE marked an answer's format, and its line in the raw copy could not be read again: the question's lines cannot be told from the user's answer there, so it gives no words of the user; quote a message the user typed; nothing stored")

// errAnswerPending refuses words found only in such an answer that the mend has not reached yet (Codex review of 228).
var errAnswerPending = errors.New("those words are in an answer stored before TRACE marked an answer's format, and the mend running in the background has not rebuilt it yet from its line: until then the question's lines cannot be told from the user's answer; quote a message the user typed, or try again when the mend is done; nothing stored")

// errSuggestion refuses a rule whose words only an accepted suggestion holds (I12).
var errSuggestion = errors.New("those words are from a suggestion the model wrote and the user accepted, not from a message the user typed; a suggestion is never recorded as the user's rule (as a decision, with -decision, it is), and no other message stands in for it; nothing stored")

// ruleMessage is the newest message of the user in the session whose words hold quote, as its id and the quoted span
// in the user's own spelling. With whole, that newest message must be the quote itself: an older message that is
// never stands in for it (SPEC D1b; Diego, #129). Otherwise an error: that message's length and start, that only an
// accepted suggestion holds the words (I12), or, when none holds them, the start of the user's last 3 messages.
func ruleMessage(db *sql.DB, session string, quote []string, whole, decision bool) (int64, string, error) {
	// one search over both: an older typed message never stands in for a newer suggestion with the same words
	id, said, last, oldAnswer, err := quotedEvent(db, `speaker = 'user' and (kind in `+ruleTypedKinds+` or kind = 'suggestion')`, session, quote, "")
	if err != nil {
		return 0, "", err
	}
	if said == "" && oldAnswer != nil {
		return 0, "", oldAnswer
	}
	if said == "" {
		return 0, "", notFound{fmt.Errorf("no message of the user in this session holds those words; nothing stored. The last ones:\n%s", strings.Join(last, "\n"))}
	}
	text, kind, mended, formatted, err := quotedMessage(db, id)
	if err != nil {
		return 0, "", err
	}
	if kind == "suggestion" && !decision { // a decision may be an accepted suggestion (#95); quoting more would not help a rule
		return 0, "", errSuggestion
	}
	// the message that holds the quote; redacted first, as quotedEvent matched it (in an older store too)
	if text, said = quotedPart(kind, shownText(text, mended), formatted, quote, whole); whole && len(ruleWords(text)) != len(quote) {
		return 0, "", fmt.Errorf("a quote of 1 or 2 words is taken only as the user's whole message; the newest message that holds %q has %d words: %q; quote 3 or more of its words, or all of it; nothing stored", said, len(ruleWords(text)), clip(strings.Join(strings.Fields(text), " "), 80))
	}
	return id, said, nil
}

// quotedEvent is the newest event of the session matching where whose words hold quote, as its id and the quoted span
// in the event's own spelling; when none does, said is "" and last has the start of the newest 3.
// With evidence (a lesson's, SPEC L1) the sessions searched are session and its subagents, which may have run the test,
// and JSON's punctuation separates words in each text (quote is already split so); a rule's quote never comes from a
// subagent, whose prompt is the agent's words. oldAnswer says an answer stored before its format was marked holds
// quote, and could not give it, as the error that says why (task 228); last skips what gives no words of the user.
func quotedEvent(db *sql.DB, where, session string, quote []string, evidence string) (id int64, said string, last []string, oldAnswer error, err error) {
	clause, args := mendedClause(db)
	rows, err := db.Query(`select id, text, kind, (1`+clause+`), (kind != 'answer' or answer_format is not null) from event e where (session_id = ? or (? and session_id in (select id from session where parent_id = ?))) and `+where+` order by ts desc, id desc limit 500`,
		append(args, session, evidence != "", session)...)
	if err != nil {
		return 0, "", nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var text, kind string
		var mended, formatted bool
		if rows.Scan(&id, &text, &kind, &mended, &formatted) != nil {
			continue // an event that cannot be read holds no quote (task 206)
		}
		text = shownText(text, mended) // as search shows it: an unmended event's glued fragment is gone (review b49c4181)
		q := quote
		if evidence != "" {
			if text, q = evidenceWords(text, evidence); q == nil {
				continue
			}
		}
		if _, said := quotedPart(kind, text, formatted, q, false); said != "" {
			return id, said, nil, nil, nil
		}
		if !formatted && oldAnswer == nil && slices.ContainsFunc(answerLabel.Split(text, -1), func(field string) bool { return quoteIn(field, q) != "" }) {
			oldAnswer = errOldAnswer
			if !mended {
				oldAnswer = errAnswerPending
			}
		}
		parts := slices.DeleteFunc(userParts(kind, text, formatted), func(p string) bool { return strings.TrimSpace(p) == "" })
		if len(parts) > 0 && len(last) < 3 {
			last = append(last, "- "+clip(strings.Join(strings.Fields(strings.Join(parts, " / ")), " "), 80))
		}
	}
	return 0, "", last, oldAnswer, rows.Err()
}

// evidenceWords are a lesson's evidence and a redacted text split alike, or a nil evidence when the text cannot be
// searched for it: it hides a secret, or the evidence has fewer than 3 words.
func evidenceWords(text, evidence string) (string, []string) {
	if hidesSecret(text) {
		return text, nil
	}
	q := ruleWords(evidence)
	if splitsAtJSON(text) {
		// redacted before the punctuation goes, as a password with a colon is two words after (review b83bb3255b473404),
		// and again after: a pattern may need the spaces
		text, q = redacted(wordsSpaced(redacted(text))), ruleWords(jsonSpaced(evidence))
	}
	if len(q) < 3 {
		return text, nil
	}
	return text, q
}

// userParts are the parts of an event's text that are each a whole message of the user: in an answer to a question
// with options, each chosen option and each note, as the question is the agent's words (task 219); else the text.
// A field's further lines are indented (answers); an answer stored before, with a line that is neither, cannot be
// told apart from the question, so it gives none.
func userParts(kind, text string, formatted bool) []string {
	if kind != "answer" {
		return []string{text}
	}
	if !formatted { // stored before its format was marked and not made again from its line (task 228)
		return nil
	}
	var parts []string
	var user bool
	last := "" // the field before: the parser writes Q, A, then an optional Note (review 2a2b2911)
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		q, a, n := strings.HasPrefix(line, "Q: "), strings.HasPrefix(line, "A: "), strings.HasPrefix(line, "Note: ")
		switch {
		case q || a || n:
			field := line[:strings.Index(line, ":")]
			if !slices.Contains(map[string][]string{"Q": {"", "A", "Note"}, "A": {"Q"}, "Note": {"A"}}[field], last) {
				return nil // out of order: an old record that cannot be told apart from its question
			}
			last = field
			if user = !q; user {
				parts = append(parts, line[strings.Index(line, " ")+1:])
			}
		case !strings.HasPrefix(line, "  "):
			return nil
		case user:
			parts[len(parts)-1] += "\n" + line[2:]
		}
	}
	if last == "Q" { // a question with no answer: a record cut short (task 228)
		return nil
	}
	return parts
}

// quotedMessage is an event as a quote is taken from it and checked against the quotes already taken (task 259): its
// stored text, kind, whether it is mended (shownText) and whether its format is marked (userParts).
func quotedMessage(db *sql.DB, id int64) (text, kind string, mended, formatted bool, err error) {
	clause, args := mendedClause(db)
	err = db.QueryRow(`select text, kind, (1`+clause+`), (kind != 'answer' or answer_format is not null) from event e where id = ?`, append(args, id)...).Scan(&text, &kind, &mended, &formatted)
	return
}

// quotedPart is the part of an event's text, a whole message of the user, that holds quote, as quotedField picks it.
// "" when none does.
func quotedPart(kind, text string, formatted bool, quote []string, whole bool) (part, said string) {
	parts := userParts(kind, text, formatted)
	if i := quotedField(parts, quote, whole); i >= 0 {
		return parts[i], quoteIn(parts[i], quote)
	}
	return "", ""
}

// quoteIn is the run of text's words that matches quote, folded, in text's own spelling, or "". A word of punctuation
// only ("¡", "¿.") counts on neither side, as in ruleWords; inside the run it is kept.
func quoteIn(text string, quote []string) string {
	if i := quoteAt(text, quote); i >= 0 && len(quote) > 0 {
		fields := strings.Fields(text)
		var at []int // the fields that fold to a word
		for j, f := range fields {
			if ruleFold(f) != "" {
				at = append(at, j)
			}
		}
		return strings.Join(fields[at[i]:at[i+len(quote)-1]+1], " ")
	}
	return ""
}

// quoteAt is the index, among text's folded words (ruleWords), of the first where quote matches, or -1.
func quoteAt(text string, quote []string) int {
	words := ruleWords(text)
	for i := 0; i+len(quote) <= len(words); i++ {
		if slices.Equal(words[i:i+len(quote)], quote) {
			return i
		}
	}
	return -1
}

// overlapping is the id of a record in force of message ev, other than replaces, whose words overlap quote's words
// in the message, or 0: one message can hold two rules, but not the same words twice (SPEC D1a).
func overlapping(db *sql.DB, ev int64, quote []string, replaces string) (int64, error) {
	text, kind, mended, formatted, err := quotedMessage(db, ev)
	if err != nil {
		return 0, err
	}
	// A quote is taken from the message as shown (ruleMessage; task 259), older ones were from the stored or the
	// redacted text: two quotes both found as shown are compared there alone; otherwise words overlap if they do in
	// any form, in the user's words only, where the quote is looked for (an answer's question is not; publish review
	// 52e6f8a4ad70).
	texts := [][]string{userParts(kind, shownText(text, mended), formatted), userParts(kind, text, formatted), userParts(kind, redacted(text), formatted)}
	rows, err := db.Query(`select id, quote from rule where event_id = ? and out_at is null and id != ?`, ev, replaces)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var said string
		if err := rows.Scan(&id, &said); err != nil {
			return 0, err
		}
		for k, parts := range texts {
			w := ruleWords(said)
			// an older quote taken with a glued fragment the shown message no longer has: without it, mended event or not
			// (reviews 90ad76e03f308ac0, 8bfe5062ed5050ed); found as it is, it is kept (review 60dd880c9a875275)
			if k == 0 && quotedField(parts, w, len(w) < 3) < 0 {
				w = ruleWords(shownText(said, false))
			}
			// each quote in the field it was or would be taken from (quotedPart): two fields are two messages (D1b)
			i, j := quotedField(parts, quote, len(quote) < 3), quotedField(parts, w, len(w) < 3)
			if i >= 0 && i == j {
				if at, s := quoteAt(parts[i], quote), quoteAt(parts[i], w); at >= 0 && s >= 0 && s < at+len(quote) && at < s+len(w) {
					return id, nil
				}
			}
			if k == 0 && i >= 0 && j >= 0 { // both placed in the shown text: decided there alone (publish review
				break // trace-c70935a08715-cac00a77791a); the older forms only for a quote not found in it
			}
		}
	}
	return 0, rows.Err()
}

// quotedField is the index of the part a quote is taken from, or -1, for rule add and its overlap check alike (task
// 259): with whole (a quote of 1 or 2 words, D1b) the part that is all of it, if one is, else, and without whole, the
// first part that holds it.
func quotedField(parts []string, quote []string, whole bool) int {
	first := -1
	for i, p := range parts {
		if quoteIn(p, quote) == "" {
			continue
		}
		if !whole || len(ruleWords(p)) == len(quote) {
			return i
		}
		if first < 0 {
			first = i
		}
	}
	return first
}

// jsonSpaced is s with JSON's punctuation as spaces, so that compact JSON has words (SPEC L1).
var jsonSpaced = strings.NewReplacer(`"`, " ", ",", " ", ":", " ", "{", " ", "}", " ", "[", " ", "]", " ").Replace

// ruleWords are a quote's words, folded, with empty ones left out.
func ruleWords(s string) []string {
	var out []string
	for _, f := range strings.Fields(s) {
		if w := ruleFold(f); w != "" {
			out = append(out, w)
		}
	}
	return out
}

// ruleFold is a word lower-cased, without accents, trimmed of punctuation at its ends. Then an ending ª or º glued
// after "!" or "?" goes too, with the signs before it: Unicode counts ª and º as letters, so "tenemos!ª!!!" (a Shift
// slip on a Spanish keyboard, where Shift gives ! ? and ª) kept "!ª" (task 261). Every other word folds as before:
// "1ª", "1.ª", "N.º", "ºC", "1º/ª", a lone "º" (Codex reviews 41af47dcf4cde3e9 to 235b49460abf03d1).
func ruleFold(w string) string {
	sign := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }
	s := []rune(strings.TrimFunc(fold.Replace(strings.ToLower(w)), sign))
	n := len(s) // one pass, in place: a long run of "!ª" stays linear (review d5f844d5dd690dff)
	for n > 2 && (s[n-1] == 'ª' || s[n-1] == 'º') && (s[n-2] == '!' || s[n-2] == '?') {
		for n--; n > 0 && sign(s[n-1]); n-- {
		}
	}
	return string(s[:n])
}

// inForce says whether a rule or a lesson (table) with this id is in force.
func inForce(db *sql.DB, table, id string) bool {
	return db.QueryRow(`select 1 from `+table+` where id = ? and out_at is null`, id).Scan(new(int)) == nil
}

// ruleDrop puts a record out of force with nothing replacing it: the user lifted it (SPEC D2).
func ruleDrop(db *sql.DB, o opts, w io.Writer) error { return dropRecord(db, "rule", o, w) }

// ruleText sets or replaces the agent's reading of a record in force (SPEC D1c).
func ruleText(db *sql.DB, o opts, w io.Writer) error {
	if n := len([]rune(o.text)); len(o.args) < 2 || n == 0 || n > 200 {
		return usageError{errors.New(`rule text needs a rule id and -text "<what it is about or decides>", at most 200 characters; nothing changed`)}
	}
	text := redacted(o.text) // the reading is stored and shown again, as the quote is (SPEC P1)
	res, err := db.Exec(`update rule set reading = ? where id = ? and out_at is null`, text, o.args[1])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("rule %s is not in force; nothing changed", o.args[1])
	}
	fmt.Fprintf(w, "rule %s: the agent's reading is now %q\n", o.args[1], text)
	return nil
}

// dropRecord puts a rule or a lesson (table) out of force with nothing replacing it (SPEC D2, L2).
func dropRecord(db *sql.DB, table string, o opts, w io.Writer) error {
	if len(o.args) < 2 {
		return usageError{fmt.Errorf("%[1]s drop needs a %[1]s id", table)}
	}
	res, err := db.Exec(`update `+table+` set out_at = ?, out_session = nullif(?, '') where id = ? and out_at is null`,
		clockNow().UTC().Format(time.RFC3339), callerSession(db), o.args[1])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%s %s is not in force; nothing changed", table, o.args[1])
	}
	fmt.Fprintf(w, "%s %s: dropped\n", table, o.args[1])
	return nil
}

// ruleList prints the records in force, newest first; with -all also those out of force (SPEC D3). A record whose
// message is no longer the user's (I9, I10) is never listed.
func ruleList(db *sql.DB, o opts, w io.Writer) error {
	where := "r.out_at is null"
	if o.all {
		where = "1"
	}
	rows, err := db.Query(`select r.id, e.ts, ` + flagSQL("r.decision") + `, r.quote, ` + replacedBySQL("r", "rule") + `, r.out_at is not null, coalesce(r.out_at, ''), coalesce(r.about, ''), coalesce(r.reading, '')
		from rule r join event e on e.id = r.event_id where ` + ruleUsersSQL + ` and ` + where + ` order by r.out_at is not null, r.id desc`)
	if err != nil {
		return err
	}
	defer rows.Close()
	// -text: every word in the quote, the reading or the about as shown, case and accents aside (task 269)
	words := strings.Fields(textFold(o.text))
	if len(words) == 0 && strings.TrimSpace(o.text) != "" { // terms that fold to nothing match nothing, not everything (review dc8fe7c552b1b618)
		fmt.Fprintln(w, "No rules or decisions match.")
		return nil
	}
	shown, bad := 0, 0
	for rows.Next() {
		var id, by int64
		var at, quote, out, about, reading string
		var decision int
		var gone bool
		if rows.Scan(&id, &at, &decision, &quote, &by, &gone, &out, &about, &reading) != nil || decision < 0 {
			if len(words) == 0 {
				fmt.Fprintln(w, "a record cannot be read") // never the driver's error: it can quote the value
			}
			bad++
			continue
		}
		quote, reading = redacted(quote), redacted(reading) // a kind redact learned since (Codex)
		// as shown: a hidden secret must not be found by trying its pieces (review 872ec524c0a6cc4a)
		if !allWords(textFold(quote+"\n"+reading+"\n"+redacted(about)), words) {
			continue
		}
		shown++
		fmt.Fprintf(w, "#%d %s %s: %s%s%s\n", id, local(at), ruleKind(decision == 1), ruleQuoted(fmt.Sprintf("%q", quote), reading), aboutNote(about), ruleOut(by, gone, out))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(words) > 0 && shown == 0 {
		fmt.Fprintln(w, "No rules or decisions match.")
	}
	if len(words) > 0 && bad > 0 {
		fmt.Fprintf(w, "%d records cannot be read, so -text could not look at them\n", bad)
	}
	return nil
}

// textFold is text lower-cased without accents, those written as a mark after the letter too (o + U+0301; review
// da1c758f7c1b70e9).
// Every script is decomposed (NFD) before the marks go, so a precomposed accent and its decomposed spelling match alike
// (reviews 68b44428615b0f40, 07392f3daea86070); the search index's folding, plain, stays SQLite's.
func textFold(s string) string {
	// full case folding: Σ and ς, ß and ss alike (review a0184818fead1866)
	var b strings.Builder
	letter := false // the last base rune is a letter: only an accent on a letter goes, so ≠ stays ≠ (review dc8fe7c552b1b618)
	// NFD before folding too: folding can turn a mark into a letter (U+0345) before the marks are put in order (publish
	// review trace-c39c36ac46c4-a7f89669771f)
	for _, r := range norm.NFD.String(cases.Fold().String(norm.NFD.String(s))) {
		if accentMark(r) && letter {
			continue
		}
		if !unicode.Is(unicode.M, r) {
			letter = unicode.IsLetter(r)
		}
		b.WriteRune(r)
	}
	// recomposed after: NFD also splits what is no accent, a Hangul syllable into its letters (review 6fa6ead78515948f)
	return norm.NFC.String(b.String())
}

// accentMark says r is a combining accent (the Combining Diacritical Marks blocks), not a mark a script writes vowels
// with, as Devanagari's (review 2fe56bc791638b49).
func accentMark(r rune) bool {
	// not the marks for symbols (U+20D0-20FF): a vector's arrow is meaning, not an accent (review d5f83f9e8e9ab613)
	return r >= 0x300 && r <= 0x36F || r >= 0x1AB0 && r <= 0x1AFF || r >= 0x1DC0 && r <= 0x1DFF || r >= 0xFE20 && r <= 0xFE2F
}

// allWords says every word is in text.
func allWords(text string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

// ruleUsersSQL keeps the records whose message is still the user's (SPEC D2); a decision's may be a suggestion the
// user accepted (D1, I12).
const ruleUsersSQL = `e.speaker = 'user' and (e.kind in ` + ruleTypedKinds + ` or e.kind = 'suggestion' and r.decision)`

func ruleKind(decision bool) string {
	if decision {
		return "decision"
	}
	return "rule"
}

// ruleOut is how a record out of force left: replaced by another (by, as replacedBySQL gives it), or dropped, and when.
func ruleOut(by int64, gone bool, out string) string {
	switch {
	case !gone:
		return ""
	case by > 0:
		return fmt.Sprintf(" (replaced by #%d, %s)", by, local(out))
	case by < 0:
		return " (replaced by a record that cannot be read, " + local(out) + ")"
	}
	return " (dropped " + local(out) + ")"
}

// ruleInstruction tells the agent when to record (SPEC D9).
const ruleInstruction = "When %[1]s gives you a rule or a decision, record it with %[2]s, then tell %[1]s in one line what you recorded. " +
	"The quote alone often does not say what it is about: give every record -text \"<what it is about or decides, in a few words>\". " +
	"A rule is how you must work from now on, beyond the task at hand; a decision is a choice about the work that later sessions must keep. " +
	"Do not record a hold for the moment, an approval or go for one step, a request for one task, a question, a complaint, an opinion, " +
	"or a restatement of one already recorded. When %[1]s reverses or replaces one, record the new one with -replaces <id>; when %[1]s lifts one, %[3]s. " +
	"A message with two rules gets two records, each with its own quote. " +
	"When %[1]s decides with a short answer to your question (\"sí\"), quote the whole message and add -text \"<what it decided>\". " +
	"When it is about certain files or commands, add -about \"<regexp>\" (for example -about \"publish\\.sh|git push\"): it then comes back right before such a tool call.\n"

// ruleRecord is a record in force as the block shows it.
type ruleRecord struct {
	id                      int64
	added, said, quote, sid string
	seq                     int
	decision                bool
	cwd, role, about        string
	reading                 string
	// bad: a value of it cannot be read, so only its id is shown; unplaced: its folder or role cannot be read, so it
	// is only counted (task 206)
	bad, unplaced bool
}

// ruleSection writes the card's records in force for a session of role in cwd, when there are any: each without the
// reply it answered, and no instruction, which the start block gave (SPEC D4). It says whether the store has any
// record at all (until it does, the caller shows the word-pattern section instead) and whether it wrote.
func ruleSection(db *sql.DB, w io.Writer, user, role, cwd string) (recorded, wrote bool, err error) {
	return recordsIn(db, w, user, role, cwd, capsAt(fitNoAnswering))
}

// rulesIn is the start block's section: the records with the caps of a step that fits the hook limit (SPEC B2), then
// the instruction.
func rulesIn(db *sql.DB, w io.Writer, user, role, cwd string, c caps) (recorded, wrote bool, err error) {
	if recorded, wrote, err = recordsIn(db, w, user, role, cwd, c); wrote {
		writeRuleInstruction(w, user)
	}
	return recorded, wrote, err
}

func recordsIn(db *sql.DB, w io.Writer, user, role, cwd string, c caps) (recorded, wrote bool, err error) {
	var n int
	db.QueryRow(`select count(*) from rule`).Scan(&n)
	if n == 0 {
		return false, false, nil
	}
	recs, err := ruleRecords(db, role, cwd)
	if err != nil || len(recs) == 0 {
		return true, false, err
	}
	writeRules(db, w, user, recs, c)
	return true, true, nil
}

// writeRuleInstruction tells the agent when and how to record (SPEC D9).
func writeRuleInstruction(w io.Writer, user string) {
	fmt.Fprintf(w, ruleInstruction+"\n", user, traceCmd("rule add", ` -quote "<the words>" [-decision]`), traceCmd("rule drop", " <id>"))
}

// ruleRecords are the records in force whose message is still the user's, from sessions in scope (SPEC D4): with roles,
// of the same role; without, in cwd, inside it or above it; any host. Newest first.
func ruleRecords(db *sql.DB, role, cwd string) ([]ruleRecord, error) {
	// the scope columns scan whatever is stored, and the others are checked in SQL, so one bad value never moves a record
	// into another folder's block
	rows, err := db.Query(`select r.id, coalesce(s.cwd, ''), coalesce(s.role, ''), coalesce(r.added_at, ''), coalesce(e.ts, ''), coalesce(r.quote, ''),
		`+flagSQL("r.decision")+`, coalesce(e.session_id, ''),
		case when typeof(e.seq) = 'integer' then e.seq else -1 end, coalesce(r.about, ''), coalesce(r.reading, '')
		from rule r join event e on e.id = r.event_id left join session s on s.id = e.session_id
		where r.out_at is null and ` + ruleUsersSQL + ` order by r.id desc`) // then by time, in Go: TRACE's reading of it
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ruleRecord
	for rows.Next() {
		var r ruleRecord
		var decision int
		err := rows.Scan(&r.id, &r.cwd, &r.role, &r.added, &r.said, &r.quote, &decision, &r.sid, &r.seq, &r.about, &r.reading)
		r.decision, r.bad = decision == 1, err != nil || decision < 0 || r.seq < 0
		// a folder TRACE did not write places a record nowhere, even for a caller with no folder (Codex); a role equal to
		// the caller's places it whatever it is
		badCwd := len(cfg.Roles) == 0 && r.cwd != "" && !storedPath(r.cwd)
		in := err == nil && !badCwd && ruleInScope(r, role, cwd)
		r.unplaced = !in && (err != nil || badCwd || len(cfg.Roles) > 0 && !storedRole(r.role))
		if in || r.unplaced {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b ruleRecord) int { return byNewest(a.added, b.added) })
	return out, rows.Err()
}

// readRecords are the records that can be read whole; a bad one is only ever shown by its id (task 206).
func readRecords(recs []ruleRecord) []ruleRecord {
	return slices.DeleteFunc(slices.Clone(recs), func(r ruleRecord) bool { return r.bad || r.unplaced })
}

func ruleInScope(r ruleRecord, role, cwd string) bool {
	if len(cfg.Roles) > 0 {
		return r.role == role
	}
	return cwd == "" || r.cwd == "" || matchable(r.cwd) && (inFolder(r.cwd, cwd) || inFolder(cwd, r.cwd))
}

// writeRules writes up to 8 rules, then up to 5 decisions of the last 14 days (fewer to fit the hook limit), and how
// many more are in force.
func writeRules(db *sql.DB, w io.Writer, user string, recs []ruleRecord, c caps) {
	since := clockNow().Add(-14 * 24 * time.Hour)
	var rules, decisions []ruleRecord
	unplaced := 0
	for _, r := range recs {
		switch {
		case r.unplaced:
			unplaced++
		case !r.decision && len(rules) < c.rules: // a bad one, whose kind may not be known, takes a rule's place
			rules = append(rules, r)
		case r.decision && notBefore(r.added, since) && len(decisions) < c.decisions:
			decisions = append(decisions, r)
		}
	}
	fmt.Fprintf(w, "### What %[1]s set as rules and decisions (recorded; in force until replaced; what %[1]s says now wins)\n", user)
	for _, r := range append(rules, decisions...) {
		switch {
		case r.bad:
			fmt.Fprintf(w, "- #%d cannot be read\n", r.id)
		case c.answering:
			fmt.Fprintln(w, ruleLine(db, r))
		default:
			fmt.Fprintln(w, hitWords(ruleHit(r)))
		}
	}
	if more := len(recs) - unplaced - len(rules) - len(decisions); more > 0 {
		fmt.Fprintf(w, "and %d more: %s\n", more, traceCmd("rule list", ""))
	}
	if unplaced > 0 {
		fmt.Fprintf(w, "%d more in force cannot be placed in a folder or role: %s\n", unplaced, traceCmd("rule list", ""))
	}
	fmt.Fprintln(w)
}

// ruleLine is a record as the block shows it: id, when, kind, the quote, and the end of the reply it answered.
func ruleLine(db *sql.DB, r ruleRecord) string { return refusalLine(db, ruleHit(r)) }

// ruleQuoted is the user's quote, quoted, with the agent's reading of a short answer apart and named as the agent's
// (SPEC D1b).
func ruleQuoted(quoted, reading string) string {
	if reading == "" {
		return quoted
	}
	return quoted + ` (the agent's reading: "` + reading + `")`
}

func ruleHit(r ruleRecord) lastingHit {
	return lastingHit{sid: r.sid, seq: r.seq, ts: r.said, text: ruleQuoted(`"`+r.quote+`"`, r.reading), label: fmt.Sprintf("#%d %s", r.id, ruleKind(r.decision))}
}

// ruleNetQuestion asks the agent about messages it may not have recorded from (SPEC D6, D7).
const ruleNetQuestion = "Did %s set a rule or decision in these messages that you have not recorded? Record it with %s, or go on.\n"

// ruleTyped is one message the user typed: when, and its words.
type ruleTyped struct{ ts, text string }

// ruleTypedSince are the user's typed messages in session after the last record made in it and after since, oldest
// first.
func ruleTypedSince(db *sql.DB, session, since string) []ruleTyped {
	rows, err := db.Query(`select ts, text from event where session_id = ?1 and speaker = 'user' and kind in `+ruleTypedKinds+`
		and ts > max(coalesce((select max(added_at) from rule where session_id = ?1), ''), ?2) order by ts, id`, session, since)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []ruleTyped
	for rows.Next() {
		var m ruleTyped
		if rows.Scan(&m.ts, &m.text) != nil {
			m = ruleTyped{text: unreadWord} // its time shows as unreadable too (task 206)
		}
		out = append(out, m)
	}
	return out
}

// ruleNetText is the question with the messages, the newest 20 at most, verbatim and clipped.
func ruleNetText(msgs []ruleTyped) string {
	var b strings.Builder
	fmt.Fprintf(&b, ruleNetQuestion, userName(), traceCmd("rule add", ` -quote "<the words>"`))
	if len(msgs) > 20 {
		fmt.Fprintf(&b, "(the newest 20 of %d)\n", len(msgs))
		msgs = msgs[len(msgs)-20:]
	}
	for _, m := range msgs {
		fmt.Fprintf(&b, "- %s: %s\n", local(m.ts), clip(strings.Join(strings.Fields(pasted.ReplaceAllString(m.text, "[pasted text]")), " "), 300))
	}
	return b.String()
}

// promptNet is the net at a prompt (SPEC D6): once the user has typed 10 messages in this session since the last record
// made in it and since the last time it was asked, the question with those messages; never for a subagent.
func promptNet(in hookInput, store *lazyStore, beforeNet func()) string {
	if in.Event != "UserPromptSubmit" || in.AgentID != "" || in.SessionID == "" {
		return ""
	}
	if _, err := os.Stat(store.path); err != nil {
		return ""
	}
	d := store.open()
	if d == nil {
		return ""
	}
	beforeNet()
	var asked string
	d.QueryRow(`select at from rule_ask where session_id = ?`, in.SessionID).Scan(&asked)
	msgs := ruleTypedSince(d, in.SessionID, asked)
	if len(msgs) < 10 {
		return ""
	}
	// The newest message shown, not the clock: a message imported late is still counted next time.
	// The question is ready before it is marked asked: a prompt's time running out after the mark leaves only the return
	// (SPEC A11a; the clip and a failed write are task 307).
	text := ruleNetText(msgs)
	d.ExecContext(store.cutCtx(), `insert into rule_ask(session_id, at) values (?1, ?2) on conflict(session_id) do update set at = ?2`, in.SessionID, msgs[len(msgs)-1].ts)
	return text
}

// beforeNet runs as the net starts reading: a test makes it slow there, as a cold read of a long session is (task 271).
var beforeNet = func() {}

// compactNet is the net after a compaction (SPEC D7): the question with the messages since the last record made in
// this session, or "" when there are none.
func compactNet(db *sql.DB, session string) string {
	if db == nil || session == "" {
		return ""
	}
	if msgs := ruleTypedSince(db, session, ""); len(msgs) > 0 {
		return ruleNetText(msgs) + "\n"
	}
	return ""
}
