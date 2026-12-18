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
)

// ruleTypedKinds are the kinds of event that carry words the user typed: prompts, steering, the words of a denied tool
// call and an answer to a question (SPEC D1).
const ruleTypedKinds = `('prompt', 'steering', 'refusal', 'answer')`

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

// cmdRecords runs the subcommand of rule or lesson (o.cmd) named first in o.args. It reads what is new first, as task
// does, so the message or tool result quoted is in the store.
func cmdRecords(o opts) error {
	run := recordCmds[o.cmd].subs[first(o.args)]
	if run == nil {
		return usageError{errors.New(recordCmds[o.cmd].usage)}
	}
	if err := importNow(o.dbPath, o.importFn(o.cmd)); err != nil {
		fmt.Fprintf(os.Stderr, "trace: import before %s failed, using what is stored: %v\n", o.cmd, err)
	}
	db, err := openDB(o.dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	return run(db, o, os.Stdout)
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
	if o.replaces != "" && !inForce(db, "rule", o.replaces) {
		return fmt.Errorf("rule %s is not in force; nothing stored", o.replaces)
	}
	if id, err := overlapping(db, ev, quote, o.replaces); err != nil || id != 0 {
		if err != nil {
			return err
		}
		return fmt.Errorf("those words are already recorded in force as #%d (trace rule list); nothing stored", id)
	}
	now := clockNow().UTC().Format(time.RFC3339)
	return writeTx(db, w, func(w io.Writer) error {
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

// errSuggestion refuses a rule whose words only an accepted suggestion holds (I12).
var errSuggestion = errors.New("those words are from a suggestion the model wrote and the user accepted, not from a message the user typed; a suggestion is never recorded as the user's rule (as a decision, with -decision, it is), and no other message stands in for it; nothing stored")

// ruleMessage is the newest message of the user in the session whose words hold quote (with whole, are quote), as its
// id and the quoted span in the user's own spelling; when none does, an error with the start of the user's last 3
// messages, or that only an accepted suggestion holds them (I12), with no messages to quote in its place.
func ruleMessage(db *sql.DB, session string, quote []string, whole, decision bool) (int64, string, error) {
	// one search over both: an older typed message never stands in for a newer suggestion with the same words
	id, said, last, err := quotedEvent(db, `speaker = 'user' and (kind in `+ruleTypedKinds+` or kind = 'suggestion')`, session, quote, whole, "")
	if err != nil {
		return 0, "", err
	}
	var kind string
	if said != "" {
		if err := db.QueryRow(`select kind from event where id = ?`, id).Scan(&kind); err != nil {
			return 0, "", err
		}
	}
	if said != "" && (kind != "suggestion" || decision) { // a decision may be an accepted suggestion (#95)
		return id, said, nil
	}
	if said != "" {
		return 0, "", errSuggestion
	}
	if whole { // a short quote that a longer message holds: say so, not that no message holds it (SPEC D1b)
		if id, part, _, err := quotedEvent(db, `speaker = 'user' and (kind in `+ruleTypedKinds+` or kind = 'suggestion')`, session, quote, false, ""); err != nil || part != "" {
			if err != nil {
				return 0, "", err
			}
			var text, kind string
			if err := db.QueryRow(`select text, kind from event where id = ?`, id).Scan(&text, &kind); err != nil {
				return 0, "", err
			}
			if kind == "suggestion" && !decision { // quoting more of it would not help
				return 0, "", errSuggestion
			}
			text = redacted(text) // counted as shown and as matched, in an older store too
			return 0, "", fmt.Errorf("a quote of 1 or 2 words is taken only as the user's whole message; the newest message that holds %q has %d words: %q; quote 3 or more of its words, or all of it; nothing stored", part, len(ruleWords(text)), clip(strings.Join(strings.Fields(text), " "), 80))
		}
	}
	return 0, "", fmt.Errorf("no message of the user in this session holds those words; nothing stored. The last ones:\n%s", strings.Join(last, "\n"))
}

// quotedEvent is the newest event of the session matching where whose words hold quote (with whole, are quote), as its
// id and the quoted span in the event's own spelling; when none does, said is "" and last has the start of the newest 3.
// With evidence (a lesson's, SPEC L1) the sessions searched are session and its subagents, which may have run the test,
// and JSON's punctuation separates words in each text (quote is already split so); a rule's quote never comes from a
// subagent, whose prompt is the agent's words.
func quotedEvent(db *sql.DB, where, session string, quote []string, whole bool, evidence string) (id int64, said string, last []string, err error) {
	rows, err := db.Query(`select id, text from event where (session_id = ? or (? and session_id in (select id from session where parent_id = ?))) and `+where+` order by ts desc, id desc limit 500`, session, evidence != "", session)
	if err != nil {
		return 0, "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var text string
		rows.Scan(&id, &text)
		text = redacted(text) // an older store may hold a secret its import missed; first, as the patterns need JSON's punctuation
		q := quote
		if evidence != "" { // both sides split alike, and 3 words in that mode
			q = ruleWords(evidence)
			if hidesSecret(text) {
				continue
			}
			if splitsAtJSON(text) {
				text, q = redacted(wordsSpaced(text)), ruleWords(jsonSpaced(evidence)) // again: a pattern may need the spaces
			}
			if len(q) < 3 {
				continue
			}
		}
		if said := quoteIn(text, q); said != "" && (!whole || len(ruleWords(text)) == len(q)) {
			return id, said, nil, nil
		}
		if len(last) < 3 {
			last = append(last, "- "+clip(strings.Join(strings.Fields(text), " "), 80))
		}
	}
	return 0, "", last, rows.Err()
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
	var text string
	if err := db.QueryRow(`select text from event where id = ?`, ev).Scan(&text); err != nil {
		return 0, err
	}
	// Older quotes were found in the stored message, newer ones in the redacted one: words overlap if they do in either.
	texts := []string{text, redacted(text)}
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
		w := ruleWords(said)
		for _, t := range texts {
			if at, s := quoteAt(t, quote), quoteAt(t, w); at >= 0 && s >= 0 && s < at+len(quote) && at < s+len(w) {
				return id, nil
			}
		}
	}
	return 0, rows.Err()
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

// ruleFold is a word lower-cased, without accents, trimmed of punctuation at its ends.
func ruleFold(w string) string {
	return strings.TrimFunc(fold.Replace(strings.ToLower(w)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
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
	rows, err := db.Query(`select r.id, e.ts, r.decision, r.quote, coalesce(r.replaced_by, 0), coalesce(r.out_at, ''), coalesce(r.about, ''), coalesce(r.reading, '')
		from rule r join event e on e.id = r.event_id where ` + ruleUsersSQL + ` and ` + where + ` order by r.out_at is not null, r.id desc`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, by int64
		var at, quote, out, about, reading string
		var decision bool
		rows.Scan(&id, &at, &decision, &quote, &by, &out, &about, &reading)
		fmt.Fprintf(w, "#%d %s %s: %s%s%s\n", id, local(at), ruleKind(decision), ruleQuoted(fmt.Sprintf("%q", quote), reading), aboutNote(about), ruleOut(by, out))
	}
	return rows.Err()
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

// ruleOut is how a record out of force left: replaced by another, or dropped, and when.
func ruleOut(by int64, out string) string {
	switch {
	case out == "":
		return ""
	case by != 0:
		return fmt.Sprintf(" (replaced by #%d, %s)", by, local(out))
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
	rows, err := db.Query(`select r.id, r.added_at, e.ts, r.quote, r.decision, e.session_id, e.seq, coalesce(s.cwd, ''), coalesce(s.role, ''), coalesce(r.about, ''), coalesce(r.reading, '')
		from rule r join event e on e.id = r.event_id left join session s on s.id = e.session_id
		where r.out_at is null and ` + ruleUsersSQL + ` order by r.added_at desc, r.id desc`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ruleRecord
	for rows.Next() {
		var r ruleRecord
		rows.Scan(&r.id, &r.added, &r.said, &r.quote, &r.decision, &r.sid, &r.seq, &r.cwd, &r.role, &r.about, &r.reading)
		if ruleInScope(r, role, cwd) {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func ruleInScope(r ruleRecord, role, cwd string) bool {
	if len(cfg.Roles) > 0 {
		return r.role == role
	}
	return cwd == "" || r.cwd == "" || inFolder(r.cwd, cwd) || inFolder(cwd, r.cwd)
}

// writeRules writes up to 8 rules, then up to 5 decisions of the last 14 days (fewer to fit the hook limit), and how
// many more are in force.
func writeRules(db *sql.DB, w io.Writer, user string, recs []ruleRecord, c caps) {
	since := clockNow().UTC().Add(-14 * 24 * time.Hour).Format(time.RFC3339)
	var rules, decisions []ruleRecord
	for _, r := range recs {
		switch {
		case !r.decision && len(rules) < c.rules:
			rules = append(rules, r)
		case r.decision && r.added >= since && len(decisions) < c.decisions:
			decisions = append(decisions, r)
		}
	}
	fmt.Fprintf(w, "### What %[1]s set as rules and decisions (recorded; in force until replaced; what %[1]s says now wins)\n", user)
	for _, r := range append(rules, decisions...) {
		if c.answering {
			fmt.Fprintln(w, ruleLine(db, r))
		} else {
			fmt.Fprintln(w, hitWords(ruleHit(r)))
		}
	}
	if more := len(recs) - len(rules) - len(decisions); more > 0 {
		fmt.Fprintf(w, "and %d more: %s\n", more, traceCmd("rule list", ""))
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
		rows.Scan(&m.ts, &m.text)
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
func promptNet(in hookInput, store *lazyStore) string {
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
	var asked string
	d.QueryRow(`select at from rule_ask where session_id = ?`, in.SessionID).Scan(&asked)
	msgs := ruleTypedSince(d, in.SessionID, asked)
	if len(msgs) < 10 {
		return ""
	}
	// The newest message shown, not the clock: a message imported late is still counted next time.
	d.Exec(`insert into rule_ask(session_id, at) values (?1, ?2) on conflict(session_id) do update set at = ?2`, in.SessionID, msgs[len(msgs)-1].ts)
	return ruleNetText(msgs)
}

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
