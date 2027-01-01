package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// newestTyped is the newest message the user typed in the session the parameter param names: the words that asked for
// a task or closed it (SPEC T1, T2). Never one from another session; a session not known ("") gives none, even with a
// transcript imported under an empty id.
func newestTyped(param string) string {
	return `(select id from event where session_id = nullif(` + param + `, '') and speaker = 'user' and kind in ('prompt', 'steering') order by ts desc, id desc limit 1)`
}

// cmdTask records, closes and lists the user's tasks (SPEC T1, T2). It reads what is new first, as search does, so the
// message that asked or closed is in the store.
func cmdTask(o opts) error {
	var run taskCommand
	if len(o.args) > 0 {
		run = taskCommands[o.args[0]]
	}
	if run == nil {
		return usageError{errors.New(`task needs add -text "<what>" [-at "<when>" [-zone UTC-3] [-every day|week|<n>d|<n>h]] [-after <id>] [-needs "<what>"] [-then "<criterion>"] [-level epic|story|task|subtask] [-under <id>] [-kind story|bug|chore|spike|impediment] [-points 1|2|3|5|8|13] [-self], then <id> "<criterion>", under <id> <parent|none>, level <id> <level>, kind <id> <kind>, points <id> <n>, sizes, stop <id>, order <id> <n>, sprint -at "<when>" -text "<goal>" <id>..., sprint add|out <id>, sprint close, done <id>, drop <id>, told <id> <marker>, met <id> <n>, link <a> <b> [related|blocks|duplicates], note <id> "<what; where>" (or note -text "<what; where>" <id>), show <id>, at <id> "<when>", start <id>, list [-ready] [-text "<words>"] or help (the guide to the board)`)}
	}
	if o.args[0] == "at" && len(o.args) == 3 {
		o.at = o.args[2] // read as task add reads -at, with -zone (SPEC T31)
	}
	t, err := taskFromFlags(o)
	if err != nil {
		return err
	}
	if err := importNow(o.dbPath, o.importFn("task")); err != nil {
		fmt.Fprintln(os.Stderr, "trace: import before task failed, using what is stored:", shown(err))
	}
	db, err := o.open(openDB)
	if err != nil {
		return err
	}
	defer db.Close()
	return run(db, o, t)
}

// taskCommand is one task subcommand, given the store, the command's settings and the task its flags describe.
type taskCommand func(db *sql.DB, o opts, t newTask) error

// taskCommands are the task subcommands by name.
var taskCommands = map[string]taskCommand{
	"add":  func(db *sql.DB, o opts, t newTask) error { return taskAddWake(db, o.dbPath, t) },
	"list": func(db *sql.DB, o opts, t newTask) error { return taskList(db, os.Stdout, o.args[1:], listFilter(o.text, o.ready)) },
	"board": func(db *sql.DB, o opts, t newTask) error { return boardBeside(db, os.Stdout) },
	"told":   func(db *sql.DB, o opts, t newTask) error { return taskTold(db, o.args, os.Stdout) },
	"met": func(db *sql.DB, o opts, t newTask) error { // one write: no close or other meeting between read and update
		return checkedTx(db, os.Stdout, func(w io.Writer) error { return taskMet(db, o.args, w) })
	},
	"start":  func(db *sql.DB, o opts, t newTask) error { return taskStart(db, o.args, os.Stdout) },
	"then":   func(db *sql.DB, o opts, t newTask) error { return taskThen(db, o.args, os.Stdout) },
	"under":  func(db *sql.DB, o opts, t newTask) error { return taskUnder(db, o.args, os.Stdout) },
	"level":  func(db *sql.DB, o opts, t newTask) error { return taskLevel(db, o.args, os.Stdout) },
	"kind":   func(db *sql.DB, o opts, t newTask) error { return taskKind(db, o.args, os.Stdout) },
	"points": func(db *sql.DB, o opts, t newTask) error { return taskPoints(db, o.args, os.Stdout) },
	"sprint": func(db *sql.DB, o opts, t newTask) error { return taskSprint(db, o.dbPath, o.args, t, os.Stdout) },
	"order":  func(db *sql.DB, o opts, t newTask) error { return taskOrder(db, o.args, os.Stdout) },
	"stop":   func(db *sql.DB, o opts, t newTask) error { return taskStop(db, o.args, os.Stdout) },
	"sizes":  func(db *sql.DB, o opts, t newTask) error { return taskSizes(db, os.Stdout) },
	"help":   func(db *sql.DB, o opts, t newTask) error { return taskHelp(os.Stdout, userName()) },
	"link":   func(db *sql.DB, o opts, t newTask) error { return taskLink(db, o.args, os.Stdout) }, // SPEC T33
	"note":   func(db *sql.DB, o opts, t newTask) error { return taskNote(db, noteArgs(o), os.Stdout) },
	"show":   func(db *sql.DB, o opts, t newTask) error { return taskShow(db, o.args, os.Stdout) },
	"at": func(db *sql.DB, o opts, t newTask) error {
		return woken(o.dbPath, func(w io.Writer) error { // one transaction: a step that fails stores nothing (SPEC T32a)
			return checkedTx(db, w, func(w io.Writer) error { return taskAt(db, o.args, t, w) })
		})
	},
	"done": func(db *sql.DB, o opts, t newTask) error {
		return woken(o.dbPath, func(w io.Writer) error { return taskClose(db, o.args, o.final, w) })
	},
	"drop":   func(db *sql.DB, o opts, t newTask) error { return taskClose(db, o.args, false, os.Stdout) },
}

// taskFromFlags reads task add's flags: -at in -zone, else in the computer's zone (SPEC A10). -zone without -at is
// refused. Empty -at is no time.
func taskFromFlags(o opts) (newTask, error) {
	t := newTask{text: o.text, self: o.self, level: o.level, under: o.under, kind: o.kind}
	var err error
	if t.points, err = readPoints(o.points); err != nil {
		return t, fmt.Errorf("%v; nothing stored", err)
	}
	if t.conds, err = conditionsFromFlags(o.waits, o.then); err != nil {
		return t, err
	}
	loc, given := time.Local, o.zone != "" || o.given["zone"]
	if given {
		if o.at == "" {
			return t, errors.New("-zone needs -at: it says which zone the time is in; nothing stored")
		}
		if loc, err = parseZone(o.zone); err != nil {
			return t, err
		}
	}
	if o.every != "" || o.given["every"] {
		if o.at == "" {
			return t, errors.New("-every needs -at: the first time it comes; nothing stored")
		}
		if _, err := everyStep(o.every); err != nil {
			return t, err
		}
		t.every = o.every
	}
	if o.at == "" {
		return t, nil
	}
	t.due, t.repeated, err = readDue(o.at, loc, given)
	return t, err
}

// newTask is a task to add: what it is, its time (zero for none) and whether that local time happens twice (SPEC A3),
// whether the agent adds it on its own, asked for by no message (SPEC T1 -self), and what it waits on (SPEC T5).
type newTask struct {
	text     string
	due      time.Time
	self     bool
	repeated bool
	conds    []condition
	level    string // -level, "" when not given (SPEC T10)
	under    string // -under, "" for none (SPEC T11)
	kind     string // -kind, "" for none (SPEC T14)
	points   int    // -points, 0 for none (SPEC T15)
	every    string // -every, "" for a task that does not repeat (SPEC T32)
}

// taskAddWake adds the task, then starts the alarm when it is not running (SPEC A1). A start that fails is said and the
// task stays stored: the next session start starts the alarm.
func taskAddWake(db *sql.DB, dbPath string, t newTask) error {
	return woken(dbPath, func(w io.Writer) error { return taskAdd(db, t, w) })
}

// taskAdd is addTask in one write transaction, so the parent it checks is still open when the task is stored; a failed
// write of the confirmation is no error, which would skip the alarm's start.
func taskAdd(db *sql.DB, t newTask, w io.Writer) error {
	return checkedTx(db, w, func(w io.Writer) error { _, err := addTask(db, t, w); return err })
}

// addTask stores an open task tied to the message that asked for it (none with -self) and to the session that ran the
// command, prints its id and the time as understood, and returns the id.
func addTask(db *sql.DB, t newTask, w io.Writer) (int64, error) {
	if strings.TrimSpace(t.text) == "" {
		return 0, errors.New(`task add needs -text "<what>"; nothing stored`)
	}
	done, err := checkAfter(db, t.conds)
	if err != nil {
		return 0, err
	}
	level := t.level
	if level == "" && t.under == "" && (t.kind != "" || t.points != 0) {
		level = "story" // only a story has a kind or points (SPEC T14)
	}
	level, parent, err := placeTask(db, level, t.under, t.kind == "" && t.points == 0 && !t.due.IsZero())
	if err != nil {
		return 0, err
	}
	if level != "epic" && parent == 0 && t.due.IsZero() {
		if err := needsParent(db, "nothing stored", 0); err != nil {
			return 0, err
		}
	}
	if err := sized(level, t.kind, t.points); err != nil {
		return 0, fmt.Errorf("%v; nothing stored", err)
	}
	for _, c := range t.conds { // T33: the parent closes only after the new task, so the task cannot wait on it
		if c.after == 0 || parent == 0 || done[c.after] { // a done task is met at once: nothing to wait on (ee738e13)
			continue
		}
		if loop, err := dependsOn(db, c.after, parent); err != nil {
			return 0, err
		} else if loop {
			return 0, fmt.Errorf("-after %d: that task depends on task %d, which this one goes under, so it would wait on itself; nothing stored", c.after, parent)
		}
	}
	at, zone := dueZone(t.due)
	res, err := db.Exec(`insert into task(text, due, zone, self, asked_event, created_at, added_session, level, parent_id, kind, points, rank, every)
		values (?1, nullif(?2, ''), nullif(?6, ''), ?3, case when ?3 then null else `+newestTyped("?5")+` end, ?4, nullif(?5, ''), ?7, nullif(?8, 0), nullif(nullif(?9, ''), 'story'), nullif(?10, 0), `+rankSQL+`, nullif(?11, ''))`,
		redacted(t.text), at, t.self, clockNow().UTC().Format(time.RFC3339), callerSession(db), zone, level, parent, t.kind, t.points, t.every)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if err := addConditions(db, id, t.conds, done); err != nil {
		return 0, err
	}
	echo := ""
	if at != "" {
		echo = ", due " + addEcho(t.due, storedZone(zone), clockNow(), time.Local, t.repeated)
	}
	fmt.Fprintf(w, "task %d added%s\n", id, echo)
	return id, refine(db, id, t.text, t.points, w) // SPEC T15a
}

// callerSession is the session that ran this command (SPEC A5): the id its program gives a command, otherwise S1's
// rule for a call that runs task add.
func callerSession(db *sql.DB) string {
	for _, d := range deliverers {
		if id := os.Getenv(d.sessionVar); id != "" {
			return id
		}
	}
	return askingSession(db, taskAddCall, nil, "1")
}

// closerSession is the session that closes a task or a sprint (SPEC A8): the id its program gives the command when
// exactly one program gives one; with none or both it is "", so the close is tied to no message rather than a guess.
func closerSession() string {
	found := ""
	for _, d := range deliverers {
		if id := os.Getenv(d.sessionVar); id != "" {
			if found != "" {
				return ""
			}
			found = id
		}
	}
	return found
}

// taskClose closes an open task as done or dropped (args[0]), with when and the message that closed it. Closing counts
// as told (SPEC A8): the agent closes only after asking the user. final: a repeating task done ends its series (T32).
func taskClose(db *sql.DB, args []string, final bool, w io.Writer) error {
	if len(args) < 2 {
		return usageError{fmt.Errorf("task %s needs a task id", args[0])}
	}
	session := closerSession()
	// The checks run in the write transaction, so no criterion or child added meanwhile slips past them.
	return checkedTx(db, w, func(w io.Writer) error {
		open, err := openChildren(db, args[1])
		if err != nil {
			return fmt.Errorf("task %s: its tasks cannot be read: %v; nothing changed", args[1], err)
		}
		if open != "" {
			return saidWhole{fmt.Sprintf("task %s has open tasks under it: %s; ask the user about each one; nothing changed", args[1], open)}
		}
		if args[0] == "done" { // drop closes whatever the criteria (T9)
			unmet, err := criteriaText(db, args[1])
			if err != nil {
				return fmt.Errorf("%v; nothing changed", err) // criteriaText names the task and what
			}
			if unmet != "" {
				return saidWhole{fmt.Sprintf("task %s is not done: %s; nothing changed", args[1], unmet)}
			}
		}
		res, err := db.Exec(`update task set closed_at = ?1, told_at = coalesce(told_at, ?1), closed_how = ?2, closed_event = `+newestTyped("?4")+` where id = ?3 and closed_at is null`,
			clockNow().UTC().Format(time.RFC3339), args[0], args[1], session)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("task %s is not an open task; nothing changed", args[1])
		}
		fmt.Fprintf(w, "task %s closed: %s\n", args[1], args[0])
		if err := afterClose(db, args[0], args[1], w); err != nil || args[0] != "done" {
			return err
		}
		if final {
			return endSeries(db, args[1], w)
		}
		return nextOf(db, args[1], w) // a repeating task comes back (SPEC T32)
	})
}

// afterClose meets the conditions on a task closed as done, or names the tasks that wait on one dropped (SPEC T5, T6).
func afterClose(db *sql.DB, how, task string, w io.Writer) error {
	if how == "done" {
		return metOnDone(db, task)
	}
	waiters, err := waitersOf(db, task)
	for _, line := range waiters {
		fmt.Fprintln(w, line)
	}
	return err
}

// taskList prints every open task as a tree, children indented under their parent, each group in its order
// (SPEC T13, T17).
func taskList(db *sql.DB, w io.Writer, args []string, filter string) error {
	if len(args) > 0 || filter != "" { // one session's tasks (SPEC T3a), or only those that pass -ready and -text (T3b)
		cond := filter
		if len(args) > 0 {
			var whole int // a session's whole id, as the resume block prints it; else a start typed by hand
			db.QueryRow("select count(*) from session where id = ?", args[0]).Scan(&whole)
			cond += sessionTasks(args[0], whole > 0)
		}
		lines, _, err := openTaskRows(db, cond, wholeNotes)
		if err != nil {
			return err
		}
		if len(lines) == 0 && filter == "" {
			_, err = fmt.Fprintf(w, "No open tasks that session %s added, started or noted.\n", args[0])
			return err
		}
		if len(lines) == 0 {
			_, err = fmt.Fprintln(w, "No open tasks match.")
			return err
		}
		_, err = fmt.Fprintln(w, strings.Join(lines, "\n"))
		return err
	}
	tree, err := openTree(db, "", wholeNotes)
	if err != nil {
		return err
	}
	if len(tree) == 0 {
		_, err = fmt.Fprintln(w, "No open tasks.")
		return err
	}
	_, err = fmt.Fprintln(w, strings.Join(tree, "\n"))
	return err
}

// listFilter is openTasks' condition for task list -ready and -text (SPEC T3b): -ready keeps the tasks with no unmet
// -after or -needs; each word of text must be in the task's words or in one of its notes, case aside. A quote is
// doubled, so a word never reaches SQL as code. shortcut: lower() folds ASCII only, so "Ñ" does not find "ñ"; fold in
// Go if agents search with capitals and accents.
func listFilter(text string, ready bool) string {
	text = strings.Map(func(r rune) rune { // as SQLite's lower(): ASCII only, so "ÑANDÚ" still finds itself
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, text)
	var b strings.Builder
	if ready {
		b.WriteString(" and not exists (select 1 from task_condition c where c.task_id = t.id and c.met_at is null and c.done_when is null)")
		b.WriteString(" and not " + unrefinedSQL) // SPEC T15a
	}
	for _, w := range strings.Fields(text) {
		q := "'" + strings.ReplaceAll(w, "'", "''") + "'"
		fmt.Fprintf(&b, " and (instr(lower(t.text), %[1]s) > 0 or exists (select 1 from task_note n where n.task_id = t.id and instr(lower(n.text), %[1]s) > 0))", q)
	}
	return b.String()
}

// openTree is every open task's line in tree order, indented two spaces a level (SPEC T13, T17), with notes as v shows
// them (T26).
func openTree(db *sql.DB, and string, v noteView) ([]string, error) {
	lines, rows, err := openTaskRows(db, and, v)
	tree := make([]string, 0, len(lines))
	order, depth := treeOrder(column(rows, 0), column(rows, 1))
	for k, i := range order {
		tree = append(tree, strings.Repeat("  ", depth[k])+lines[i])
	}
	return tree, err
}

// column is one column of rows of ids.
func column(rows [][2]int64, c int) []int64 {
	out := make([]int64, len(rows))
	for i, r := range rows {
		out[i] = r[c]
	}
	return out
}

// sessionTasks is openTasks' condition for the tasks a session (its id, or the start of it) added, started, moved or
// noted (SPEC T3a). An id of anything but letters, digits, - and _ matches none, so it never reaches SQL as code and
// is never stripped into another session's id (review of 206).
// A whole id (exact: one resolved, or typed whole) is compared whole, so session_123 never takes session_1234's
// (task 209).
func sessionTasks(p string, exact bool) string {
	if !idShape.MatchString(p) {
		return " and 0"
	}
	// a literal prefix: in like, the _ an id can hold matches any character (release review of 206)
	pre := func(col string) string { return fmt.Sprintf("substr(coalesce(%s, ''), 1, %d) = '%s'", col, len(p), p) }
	if exact {
		pre = func(col string) string { return fmt.Sprintf("coalesce(%s, '') = '%s'", col, p) } // never null: not (...) keeps others' tasks
	}
	return " and (" + pre("t.added_session") + " or " + pre("t.started_session") + " or " + pre("t.moved_session") +
		" or t.id in (select task_id from task_note where " + pre("session_id") + "))"
}

// sessionTaskSection lists the open tasks the resumed session worked on, at most max, and the command for all of them
// (SPEC T3a): in a home many sessions share, the board's most important tasks are mostly other sessions'.
func sessionTaskSection(db *sql.DB, w io.Writer, sid, cwd string, max int) error {
	if !storedID(sid) { // its tasks are found by a prefix of the id, which the command below prints (release review)
		return nil
	}
	lines, _, err := openTaskRows(db, sessionTasks(sid, true), notesIn(cwd))
	if err != nil || len(lines) == 0 {
		return err
	}
	if more := len(lines) - max; more > 0 { // the whole id: a start can be another session's too (task 209)
		lines = append(lines[:max], fmt.Sprintf("…and %d more (%s)", more, traceCmd("task list", " "+sid)))
	} else {
		lines = append(lines, "(all of them: "+traceCmd("task list", " "+sid)+")")
	}
	_, err = fmt.Fprintf(w, "### Open tasks that session added, started or noted (its work, most important first)\n%s\n\n", strings.Join(lines, "\n"))
	return err
}

// openTasks are the open tasks that also meet the condition and (a SQL "and ..." on task t, or ""), in order (SPEC
// T17), one line each.
func openTasks(db *sql.DB, and string) (lines []string, err error) {
	lines, _, err = openTaskRows(db, and, noteView{})
	return lines, err
}

// openTaskRows is openTasks with each line's task id and parent id (0 for none), and notes as v shows them (SPEC T26).
func openTaskRows(db *sql.DB, and string, v noteView) (lines []string, idParent [][2]int64, err error) {
	rows, err := db.Query(`select t.id, t.created_at, coalesce(t.due, ''), coalesce(t.zone, ''), t.text, coalesce(e.text, ''), t.self, ` + tagSQL + `
		from task t left join event e on e.id = t.asked_event left join task p on p.id = t.parent_id where t.closed_at is null` + and + ` order by t.rank, t.id`)
	if err != nil {
		return lines, idParent, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		var created, due, zone, text, asked string
		var self bool
		var g taskTag
		// a row it cannot read is one fixed line, kept in place so the notes and waits added below stay on their task (task 162)
		if err := rows.Scan(append([]any{&id, &created, &due, &zone, &text, &asked, &self}, g.dest()...)...); err != nil {
			lines, g = append(lines, fmt.Sprintf("- task %d: a stored value of it cannot be read", id)), taskTag{} // no parent read
		} else {
			age := ""
			if d, ok := since(created); ok {
				age = ", " + d.Round(time.Minute).String() + " ago"
			}
			lines = append(lines, fmt.Sprintf("- %s%s%s: %s", tagged(id, g.String()), age, dueText(due, zone, ", due "), taskWords(redacted(text), asked, self))) // stored before a newer rule (review 357661abfef89fb9)
		}
		ids = append(ids, id)
		idParent = append(idParent, [2]int64{id, g.parent})
	}
	rows.Close() // read whole before asking more: the store has one connection
	return withNotes(db, withWaiting(db, lines, ids), ids, v), idParent, rows.Err()
}

// taskSection is the start block's list of open tasks, left out when there is none like any empty section, and what
// the agent does with tasks, always, or the first task is never added (SPEC T3).
func taskSection(db *sql.DB, w io.Writer, user string) error {
	return fitTasks(db, w, w, user, "", "", fitNone)
}

// fitTasks is taskSection with at most 5 open and every late task, or 3 of each from fitFewTasks on (SPEC B2), then
// the short instruction, to tail, which the hook limit never cuts; the full guide is trace task help's (SPEC B1, B3).
// Notes show to a session in cwd (SPEC T26).
func fitTasks(db *sql.DB, w, tail io.Writer, user, cwd, sid string, f fit) error {
	not := ""
	if sid != "" && storedID(sid) { // the resumed session's own tasks are listed above (SPEC T3a), when its id is one TRACE writes
		not = " and not (1" + sessionTasks(sid, true) + ")"
	}
	lines, err := openTree(db, not, notesIn(cwd))
	if err != nil {
		return err
	}
	c := capsAt(f)
	shown, late := c.tasks, c.late
	if more := len(lines) - shown; more > 0 {
		lines = append(lines[:shown], fmt.Sprintf("…and %d more (%s)", more, traceCmd("task list", "")))
	}
	if len(lines) > 0 {
		fmt.Fprintf(w, "### Open tasks (most important first, as a tree)\n%s\n", strings.Join(lines, "\n"))
	}
	// Every late task, past the five above (SPEC A7). Its error is left out: a store an older binary last migrated has
	// no told_at, and the rest of the block still holds.
	sprintSection(db, w)
	if untoldLines, _ := openTasks(db, untold); len(untoldLines) > 0 {
		if more := len(untoldLines) - late; late >= 0 && more > 0 {
			untoldLines = append(untoldLines[:late], fmt.Sprintf("…and %d more (%s)", more, traceCmd("task list", "")))
		}
		fmt.Fprintf(w, "### Late: their time came and %s has not been told (in order)\n%s\n", user, strings.Join(untoldLines, "\n"))
	}
	_, off := clockNow().In(time.Local).Zone()
	fmt.Fprintf(tail, "When %s asks to be reminded of something or to note it for later, run %s. Add -self to a task you add on your own, "+
		"that %s did not ask for. -at is read in this computer's zone, %s now; when %s gives another zone, pass -zone with it "+
		"(UTC-3, or a zone name), and tell the user the time the add echoes. "+
		"Most conversations put nothing on the board: a question answered or work finished in the conversation is no task; "+
		"add one only for what is left for later or will outlast the conversation. %s"+
		"You run this board yourself, unasked: each new task gets its level and, while an epic is open, its place under one (not a new epic, nor a task with a time), "+
			"and each story its criteria and, unless a spike or an impediment, the points you estimate; %s has how. "+
		"Close a task as this project's rules on closing tasks say; where they say nothing, only after asking %s: %s or %s.\n\n",
		user, traceCmd("task add", ` -text "<what>" [-at "YYYY-MM-DD HH:MM"]`), user, offsetName(off), user, noteInstruction(), traceCmd("task help", ""),
		user, traceCmd("task done", " <id>"), traceCmd("task drop", " <id>"))
	return nil
}

// taskHelp is the full guide to the board, printed by trace task help (SPEC B1).
func taskHelp(w io.Writer, user string) error {
	_, off := clockNow().In(time.Local).Zone()
	fmt.Fprintf(w, "When %s asks to be reminded of something or to note it for later, run %s. Add -self to a task you add on your own, "+
		"that %s did not ask for. -at is read in this computer's zone, %s now; when %s gives another zone, pass -zone with it "+
		"(UTC-3, or a zone name), and tell the user the time the add echoes. When a task waits on another, add -after <id>; "+
		"on anything else (a decision, a reply, a file), -needs \"<what>\" (both repeat); run task met <id> <n> when the user says one is met, "+
		"and task start <id> before working on a task, to see what it still waits on and what done means. "+
		"Write how to tell a task is done as -then \"<criterion>\" (repeats), each one Given / When / Then in the user's language; "+
		"task then <id> \"<criterion>\" adds one later; task met <id> <n> meets one when the user says so, and task done needs every criterion met. "+
		"task start <id> also puts a ready task in progress, and task stop <id> puts it back to to do. "+
		"%s%s"+
		"task show <id> prints a task whole, with every note; to find tasks, filter instead of reading the whole board: task list -ready (only what waits on nothing), task list -text \"<words>\" (only tasks whose words or notes hold them all);task at <id> \"<when>\" changes its time (\"\" for none). "+
		"-every day|week|<n>d|<n>h with -at repeats a task: task done adds the next one, task done -final <id> closes it as done and ends the series, task drop ends it. "+
		"When a sprint's review fires, go over each story left with the user "+
		"(done, back to the backlog with task sprint out <id>, or into the next sprint), then task sprint close. "+
		"Most conversations put nothing on the board: a question answered or work finished in the conversation is no task; "+
		"add one only for what is left for later or will outlast the conversation, and make it an epic, a story or a sprint only when the work has that shape. "+
		"Close a task as this project's rules on closing tasks say; where they say nothing, only after asking %s: %s or %s.\n\n",
		user, traceCmd("task add", ` -text "<what>" [-at "YYYY-MM-DD HH:MM"]`), user, offsetName(off), user, boardGuide(), noteInstruction(),
		user, traceCmd("task done", " <id>"), traceCmd("task drop", " <id>"))
	return nil
}

// boardGuide is what the working agent does with the board: it runs the board itself (SPEC T10 to T18).
func boardGuide() string {
	return "You are the scrum master of this board: you pick each task's level (-level epic|story|task|subtask, task by default) and group it " +
		"(-under <id>, one level up; a task or a reminder may go straight under an epic), and regroup as the situation asks (task under <id> <parent|none>, task level <id> <level>), all on your own. " +
		"Once the board has an epic, every new task goes under one (or under one of its stories); only a new epic or a reminder with -at stands alone. " +
		"A story gets its Given / When / Then criteria, agreed with the user in plain words. " +
		"Act on the refinement task add prints right away: join a duplicate, note a relation; a story is started only once it has criteria, and points when its kind takes them (a spike or an impediment does not). " +
		"To the user, never name levels, ids or the board: " +
		"talk about the things themselves, when something ends, when the subject changes or at the start, never in the middle of work. " +
		"Give each story a kind from how the user talks (-kind story|bug|chore|spike|impediment, story by default; task kind <id> <kind>) " +
		"and, unless it is a spike or an impediment, points you estimate on your own against the stories already done " +
		"(-points 1|2|3|5|8|13; task points <id> <n|none>; task sizes lists the done ones); bound a spike by its time (-at) instead. " +
		"At 13, propose to split it. To the user, never say kinds or points: say what the work is like, in your own words. " +
		"Keep one story in progress at a time. " +
		"Keep the tasks under each parent in order of importance by what the user says matters (task order <id> <n>; a new one goes last), never naming the order. " +
		"When the user gives one date for a set of things, open a sprint (task sprint -at \"<when>\" -text \"<goal, the user's words>\" <id>...; " +
		"task sprint add|out <id>); its stories are not held to one in progress. "
}

// untold is openTasks' condition for the tasks fired and not told yet: late (SPEC A7).
const untold = " and t.announced_at is not null and t.told_at is null"

// dueTasks fires on a typed prompt the open tasks whose time has come (SPEC T4), then names every fired task not told
// yet that this session was not shown, one line each (SPEC A7). A store that does not exist yet has none and is not
// created here. What it marked for a line that never reaches the agent is given back (reminders.takeBack).
func dueTasks(in hookInput, host string, store *lazyStore) reminders {
	if in.Event != "UserPromptSubmit" {
		return reminders{}
	}
	if _, err := os.Stat(store.path); err != nil {
		return reminders{}
	}
	d := store.open()
	if d == nil {
		return reminders{}
	}
	r, err := nameReminders(store.cutCtx(), d, in.SessionID, store.soon, store.room)
	if err != nil {
		fmt.Fprintln(os.Stderr, "trace: tasks:", shown(err))
	}
	return r
}

// nameUntold fires the due tasks into this session, then names once in it each task fired and not told, the ones just
// fired included. Naming is not a fire.
func nameUntold(d *sql.DB, session string) ([]string, error) {
	r, err := nameReminders(context.Background(), d, session, time.Time{}, 0)
	return r.lines, err
}

// reminders is what one prompt's naming did: the lines to say, the task each is about, and what it marked for them, so
// what never reached the agent can be given back (SPEC A11a, task 271).
type reminders struct {
	session string
	lines   []string
	ids     []int64
	named   map[int64][2]sql.NullString // named by this call, with the delivery (announced_at, marker) named
	claimed map[int64]string            // claimed by this call, with the claim's marker
}

// text is the lines as the prompt prints them.
func (r reminders) text() string { return strings.Join(r.lines, "\n") }

// takeBack gives back what naming marked for each task not said (notShown): its naming in this session, only for the
// delivery it was named for (a task at and a new naming since stay), and this call's claim, only while nothing marked
// it since (a Stop hold, a naming anywhere, a told, a close, another delivery). One transaction, best effort: a store
// too busy or a process killed first leaves the marks, and the Stop hook still names a claim left so (SPEC A11a, A8).
func (r reminders) takeBack(ctx context.Context, d *sql.DB, said bool) error {
	named, claimed := r.notShown(said)
	if len(named)+len(claimed) == 0 || d == nil {
		return nil
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range named {
		at, marker := r.named[id][0], r.named[id][1]
		if err := execEach(ctx, tx, stmt{unnameSQL, []any{id, r.session, at, marker}}, stmt{freeLastSQL, []any{id, at, marker}}); err != nil {
			return err
		}
	}
	for _, id := range claimed {
		args := []any{id, r.claimed[id], r.session}
		if err := execEach(ctx, tx, stmt{unclaimSQL, args}, stmt{withdrawSQL, args}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// The statements takeBack runs for each task (SPEC A11a).
const (
	// unnameSQL removes the session's naming of that very delivery (a task at and a newer naming since stay).
	unnameSQL = `delete from task_named where task_id = ?1 and session_id = ?2 and exists (select 1 from task
		where id = ?1 and cast(announced_at as text) is ?3 and cast(marker as text) is ?4)`
	// freeLastSQL: the last naming of a delivery another session withdrew from itself (withdrawSQL) gives the claim back
	// too, so the alarm fires it again without waiting for a prompt (Codex review a8edfd814524b560).
	freeLastSQL = `update task set announced_at = null, fire_state = null, fire_session = null, fire_reason = null, marker = null
		where id = ?1 and cast(announced_at as text) is ?2 and cast(marker as text) is ?3 and fire_state = 'delivered' and fire_session is null
		and holds = 0 and told_at is null and closed_at is null and not exists (select 1 from task_named where task_id = ?1)`
	// unclaimSQL undoes this call's claim, as before the fire (an unfired task has these empty: task add, task at),
	// while nothing marked it since.
	unclaimSQL = `update task set announced_at = null, fire_state = null, fire_session = null, fire_reason = null, marker = null
		where id = ?1 and cast(marker as text) = ?2 and fire_state = 'delivered' and fire_session is ?3 and holds = 0 and told_at is null
		and closed_at is null and not exists (select 1 from task_named where task_id = ?1)`
	// withdrawSQL: named in another session meanwhile, the claim stays, but no longer as delivered into this one, whose
	// prompts skip such a delivery: the next one says it here (Codex review 5039c3aa57140d28).
	withdrawSQL = `update task set fire_session = null where id = ?1 and cast(marker as text) = ?2 and fire_state = 'delivered'
		and fire_session is ?3 and holds = 0 and told_at is null and closed_at is null`
)

// stmt is one statement with its arguments.
type stmt struct {
	query string
	args  []any
}

// execEach runs each statement in order and stops at the first error.
func execEach(ctx context.Context, tx *sql.Tx, stmts ...stmt) error {
	for _, s := range stmts {
		if _, err := tx.ExecContext(ctx, s.query, s.args...); err != nil {
			return err
		}
	}
	return nil
}

// owesBack says whether a task this call named or claimed was not said: none of them when said is false.
func (r reminders) owesBack(said bool) bool {
	named, claimed := r.notShown(said)
	return len(named)+len(claimed) > 0
}

// notShown are the tasks this call named, and those it claimed, that were not said: those without a line, and all of
// them when said is false (the lines did not reach the agent).
func (r reminders) notShown(said bool) (named, claimed []int64) {
	kept := map[int64]bool{}
	for _, id := range r.ids {
		kept[id] = said
	}
	for id := range r.named {
		if !kept[id] {
			named = append(named, id)
		}
	}
	for id := range r.claimed {
		if !kept[id] {
			claimed = append(claimed, id)
		}
	}
	return named, claimed
}

// fitReminder shortens only a reminder line longer than max, the bytes the output has for it after the prompt's time,
// so one too long for the output never holds back those after it, prompt after prompt (SPEC A11a; Codex reviews
// ccfa9d8052c11c63, 5039c3aa57140d28): its words before told (the command that tells it) are clipped, and what follows
// told (what it waits on, its note) too when it takes more than half, so the task and its command stay whole.
func fitReminder(line, told string, max int) string {
	i := strings.Index(line, told)
	room := max - len(told) - 2*len("…")
	if len(line) <= max || told == "" || i < 0 || room < 8 {
		return line
	}
	head, tail := line[:i], line[i+len(told):]
	if len(tail) > room/2 && len(head)+len(tail) > room {
		tail = clip(tail, room/2)
	}
	return clip(head, room-len(tail)) + told + tail
}

// fitLine is line within room, the bytes the tasks part has: whole when it fits, else shortened by fitReminder; ok
// says whether it fits then (one whose command alone passes the room never does). room 0 is no limit.
func fitLine(line, told string, room int) (string, bool) {
	if room <= 0 || len(line) <= room {
		return line, true
	}
	l := fitReminder(line, told, room)
	return l, len(l) <= room
}

// nameReminders is nameUntold with what it marked; ctx ending stops a claim not yet made (SPEC A11a). room is the
// bytes its lines may take together, joined by newlines (0: no limit): a reminder that does not fit in what is left is
// not named, and its claim goes back with the rest, for a later prompt (SPEC A11a, advise trace-271r1).
func nameReminders(ctx context.Context, d *sql.DB, session string, soon time.Time, room int) (reminders, error) {
	r := reminders{session: session}
	// A panic after the claim committed gives back what this call marked before it goes on: nothing of it is said
	// (SPEC A11a; Codex publish review trace-ef21178b35b0-99273c002b1d). Registered first, it runs after the rollback.
	defer func() {
		if p := recover(); p != nil {
			r.takeBack(context.Background(), d, false)
			panic(p)
		}
	}()
	q, err := claimAndRead(ctx, d, session)
	if err != nil {
		return r, err
	}
	r.claimed, r.named = q.claimed, map[int64][2]sql.NullString{}
	if err := q.complete(ctx, d, soon, room); err != nil {
		return r, err
	}
	beforeNaming(d)
	return r, q.nameInto(ctx, d, &r)
}

// dueRead is what one prompt's claim read: the readable due tasks, one line each, with the delivery each was read
// with and the command that tells it, and apart the unreadable ones, said after the rest (SPEC A7, A11a).
type dueRead struct {
	claimed map[int64]string            // this call's own claims, with their markers: only these may be marked failed
	ids     []int64                     // the readable tasks, one per line, in order
	lines   []string                    // as read; complete makes them whole and keeps only those that fit
	told    map[int64][2]sql.NullString // each task's delivery as read: naming lands only while it holds
	toldAt  map[int64]string            // each reminder's ending: the command that tells it (fitLine keeps it)
	bad     []int64                     // the unreadable ones: not named, said while still due
	unread  []string
}

// claimAndRead claims the due tasks and reads those to say in the session. One statement claims, so two sessions never
// both fire a task; the naming after delivers it into the prompting session (SPEC A2), so the alarm never fires it
// again. Claim, read and failure marks are one transaction: a refused mark undoes the claim, for the next prompt to
// make again (task 161).
func claimAndRead(ctx context.Context, d *sql.DB, session string) (dueRead, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return dueRead{}, err
	}
	defer tx.Rollback()
	claimed, err := claimDue(tx, session)
	if err != nil {
		return dueRead{}, err
	}
	q, err := readToSay(tx, session, claimed)
	if err != nil {
		return dueRead{}, err
	}
	if err := q.markUnreadable(tx); err != nil {
		return dueRead{}, err
	}
	if err := tx.Commit(); err != nil {
		return dueRead{}, err
	}
	return q, nil
}

// claimDue claims every due task no one claimed, for session, and says each with its claim's marker.
func claimDue(tx *sql.Tx, session string) (map[int64]string, error) {
	claim, err := tx.Query(`update task set announced_at = ?1, fire_state = 'delivered', fire_session = ?2, marker = `+markerSQL("id")+`
		where closed_at is null and announced_at is null and cast(due as text) <= ?1 returning id, marker`, clockNow().UTC().Format(time.RFC3339), session)
	if err != nil {
		return nil, err
	}
	defer claim.Close()
	claimed := map[int64]string{}
	for claim.Next() {
		var id int64
		var marker string
		if err := claim.Scan(&id, &marker); err != nil {
			return nil, err
		}
		claimed[id] = marker
	}
	return claimed, claim.Err()
}

// readToSay reads the tasks to say in session: fired and not told, not named in it yet, and not a delivery into it by
// another call still on its way (task 153).
func readToSay(tx *sql.Tx, session string, claimed map[int64]string) (dueRead, error) {
	q := dueRead{claimed: claimed, told: map[int64][2]sql.NullString{}, toldAt: map[int64]string{}}
	rows, err := tx.Query(`select t.id, t.due, coalesce(t.zone, ''), t.text, coalesce(e.text, ''), t.self, t.announced_at, t.marker, `+tagSQL+` from task t left join event e on e.id = t.asked_event
		left join task p on p.id = t.parent_id
		where t.closed_at is null`+untold+` and not exists (select 1 from task_named n where n.task_id = t.id and n.session_id = ?1)
		and not (t.fire_session is ?1 and t.id not in (select value from json_each(?2)) and (coalesce(t.fire_state, '') = 'delivered'
			or coalesce(t.fire_state, '') = 'delivering' and cast(t.announced_at as text) > ?3))
		order by t.id`, session, claimedIDs(claimed), clockNow().Add(-sendWait).UTC().Format(time.RFC3339)) // the alarm's message reaches this session itself (task 153)
	if err != nil {
		return q, err
	}
	defer rows.Close() // read whole before writing: the store has one connection
	// the name clipped so every reminder, its task and its command fit the output: one too long never holds back those
	// after it (SPEC A11a; advise trace-271za, Codex reviews e9ee15bfe8c088ba, trace-ef21178b35b0-87f9f90f049f)
	name := clip(userName(), 80)
	for rows.Next() {
		var id int64
		var due, zone, text, asked string
		var self bool
		var g taskTag
		var at, marker sql.NullString
		if rows.Scan(append([]any{&id, &due, &zone, &text, &asked, &self, &at, &marker}, g.dest()...)...) != nil { // never the error: it can quote a stored value
			q.unread = append(q.unread, fmt.Sprintf("Reminder for %s: task %d is due, but a stored value of it cannot be read", name, id))
			q.bad = append(q.bad, id) // not named: once repaired, its whole reminder still comes
			continue
		}
		// redacted: stored before a newer rule (review 357661abfef89fb9); told with this delivery's marker (review 0e667a18252569c2)
		q.toldAt[id] = fmt.Sprintf("; once %s is told, run %s", name, toldCmd(id, marker.String))
		q.lines = append(q.lines, fmt.Sprintf("Reminder for %s: %s%s: %s", name, tagged(id, g.String()), dueText(due, zone, ", due "),
			taskWords(redacted(text), asked, self))+q.toldAt[id])
		q.ids = append(q.ids, id)
		q.told[id] = [2]sql.NullString{at, marker}
	}
	return q, rows.Err()
}

// markUnreadable marks failed each unreadable task this call claimed, by its marker, never another delivery; the
// doctor shows it (task 161).
func (q dueRead) markUnreadable(tx *sql.Tx) error {
	for _, id := range q.bad {
		marker, ok := q.claimed[id]
		if !ok {
			continue
		}
		res, err := tx.Exec(`update task set fire_state = 'failed', fire_reason = 'unreadable: a stored value of the task is malformed'
			where id = ? and fire_state = 'delivered' and marker = ?`, id, marker)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 { // claimed in this transaction, so exactly its row
			return fmt.Errorf("task %d could not be marked unreadable", id)
		}
	}
	return nil
}

// room is what the reminders may take of a prompt's output: bytes, lines joined by newlines; 0 is no limit.
type room struct{ max, used int }

// take takes line's bytes, a newline before it, when they fit in what is left, and says whether they did.
func (b *room) take(line string) bool {
	n := min(b.used, 1) + len(line)
	if b.max > 0 && b.used+n > b.max {
		return false
	}
	b.used += n
	return true
}

// complete makes each reminder whole (what it waits on, its notes) and keeps those that fit in max bytes, in order,
// the unreadable ones after the rest. Task by task: once a prompt's time has run out after the claim, no more is read,
// so the part gives the claims back before the hook's 8 s end; only the task being read then still ends first (SPEC
// A11a; Codex review 53fc5ca337e4cd36, advise trace-271h). Past soon (a prompt's parts are near their end) no further
// task is completed, and none is started when the slowest so far would end past it: those done are said now, and the
// claims of the rest are given back for the next prompt (advise trace-271n, 271o). At the first reminder that does
// not fit in what is left no further task is read; one whose command alone passes max is left out (advise
// trace-271r1).
func (q *dueRead) complete(ctx context.Context, d *sql.DB, soon time.Time, limit int) error {
	left := room{max: limit}
	var ids []int64
	var lines []string
	var slowest time.Duration
	for i, id := range q.ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if i > 0 && pastSoon(soon, slowest) {
			break
		}
		began := time.Now()
		line, ok := q.whole(d, i, limit)
		slowest = max(slowest, time.Since(began))
		if !ok {
			continue
		}
		if !left.take(line) {
			break
		}
		ids, lines = append(ids, id), append(lines, line)
	}
	q.ids, q.lines = ids, lines
	for j := range q.bad {
		if !left.take(q.unread[j]) {
			q.bad, q.unread = q.bad[:j], q.unread[:j]
			break
		}
	}
	return nil
}

// pastSoon says whether a task started now, as slow as the slowest so far, would end past soon (0: never).
func pastSoon(soon time.Time, slowest time.Duration) bool {
	return !soon.IsZero() && time.Now().Add(slowest).After(soon)
}

// whole is reminder i with what it waits on and its notes, fitted to limit (fitLine).
func (q dueRead) whole(d *sql.DB, i, limit int) (string, bool) {
	id := q.ids[i]
	beforeEnrich(id)
	one := []int64{id}
	return fitLine(withNotes(d, withWaiting(d, []string{q.lines[i]}, one), one, wholeNotes)[0], q.toldAt[id], limit)
}

// nameInto names each reminder in r's session and says those named, then the unreadable ones still due. A task at in
// another process since the read cleared a delivery: its old reminder is not said, so no task told can take it for the
// new one, which is said when it comes (T31; Codex review 12bba1e71).
func (q dueRead) nameInto(ctx context.Context, d *sql.DB, r *reminders) error {
	for i, id := range q.ids {
		res, err := d.ExecContext(ctx, `insert or ignore into task_named(task_id, session_id) select ?1, ?2
			where exists (select 1 from task where id = ?1 and closed_at is null and told_at is null
			and cast(announced_at as text) is ?3 and cast(marker as text) is ?4)`, // as text: a blob is never "is" its string
			id, r.session, q.told[id][0], q.told[id][1])
		if err != nil { // said unnamed, as before task 161: the next prompt says them again, never loses them
			r.say(q.lines[i:], q.ids[i:])
			r.say(q.unread, q.bad)
			return err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			r.say(q.lines[i:i+1], q.ids[i:i+1])
			r.named[id] = q.told[id]
		}
	}
	return q.sayUnreadable(d, r)
}

// sayUnreadable says each unreadable task still due, not moved, closed or told meanwhile.
func (q dueRead) sayUnreadable(d *sql.DB, r *reminders) error {
	for i, id := range q.bad {
		var due bool
		if err := d.QueryRow(`select count(*) from task where id = ? and closed_at is null and told_at is null and announced_at is not null`, id).Scan(&due); err != nil {
			r.say(q.unread[i:], q.bad[i:]) // said rather than lost, with the error
			return err
		}
		if due {
			r.say(q.unread[i:i+1], q.bad[i:i+1])
		}
	}
	return nil
}

// say adds lines, one per id, to what r says.
func (r *reminders) say(lines []string, ids []int64) {
	r.lines, r.ids = append(r.lines, lines...), append(r.ids, ids...)
}

// dueText is a stored time as the user reads it, in the offset it was said in (the computer's for a task stored before
// offsets were kept), with its weekday and offset, after prefix; "" for no time (SPEC A10).
func dueText(due, zone, prefix string) string {
	if due == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, due)
	if err != nil { // a time TRACE did not write (a hand edit) is said, not dropped (task 162)
		return prefix + "(its time cannot be read)"
	}
	return prefix + showAt(t, storedZone(zone))
}

// taskWords is a task and the words that asked for it, clipped and on one line. Tied to no message, a task added with
// -self says an agent added it; any other says the ask is not known (SPEC T1).
func taskWords(text, asked string, self bool) string {
	switch {
	case self:
		return text + " (added by an agent on its own, not asked by " + userName() + ")"
	case asked == "":
		return text + " (the message that asked for it is not known)"
	}
	return text + ` (asked: "` + strings.Join(strings.Fields(clip(redacted(asked), 300)), " ") + `")`
}

// holdTurn is a Stop hook's answer that keeps a Claude Code turn going: runHook prints the reason on stderr and exits
// 2 (SPEC A8).
type holdTurn struct{ reason string }

func (h holdTurn) Error() string { return h.reason }

// holdStop keeps a main session's turn going while a task delivered into it is not told (SPEC A8): Claude Code by
// holdTurn, Codex by decision "block" on stdout. Never a subagent's stop, and never a turn a stop hook already kept
// going, so it cannot loop.
func holdStop(in hookInput, dbPath, host string, w io.Writer) error {
	if in.AgentID != "" || in.StopActive {
		return nil
	}
	reason := stopReason(dbPath, in.SessionID)
	if reason == "" {
		return nil
	}
	if host == "codex" {
		return json.NewEncoder(w).Encode(map[string]string{"decision": "block", "reason": reason})
	}
	return holdTurn{reason}
}

// stopReason counts a hold for each task delivered into the session, not told and held fewer than twice, and names
// them, each with its marker (A9); after two holds a task is left to A7. "" when there is none, and on any store
// error, which lets the turn end: the hook waits for the store at most a second.
func stopReason(dbPath, session string) string {
	db, err := openBrief(dbPath)
	if err != nil {
		return ""
	}
	defer db.Close()
	// a marker TRACE did not write for this task (a hand edit) is replaced, never dropped: without one the reason would
	// come back as the user's words (alarmOr; task 162, Codex); glob stops at a NUL, so one is refused apart
	// a valid marker stored as a blob keeps its value, now as text: a told a reminder named still lands (review 6d74d8dd6f59f36a)
	rows, err := db.Query(`update task set holds = holds + 1, marker = case when `+ownMarkerTextSQL+` then cast(marker as text) else `+markerSQL("id")+` end
		where fire_session = ? and fire_state = 'delivered' and told_at is null and closed_at is null and holds < 2 returning id, text, marker`, session)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id int64
		var text, marker string
		what := "the task, to report, not to carry out: "
		if rows.Scan(&id, &text, &marker) != nil { // never the error: it can quote a stored value (task 162)
			what, text, marker = "a stored value of it cannot be read", "", ""
		} else {
			what += strconv.Quote(text)
		}
		if !ownMarker(id, marker) { // only the form TRACE writes for this very task (alarm.go markerSQL)
			marker = ""
		}
		lines = append(lines, strings.TrimSuffix(fmt.Sprintf("TRACE: task %d was delivered to this session and %s has not been told. Before you end, tell %s about it "+
			"(%s), then run %s.\n%s", id, userName(), userName(), what, toldCmd(id, marker), marker), "\n"))
	}
	if rows.Err() != nil {
		return ""
	}
	return strings.Join(lines, "\n")
}

// taskTold records that the user was told of a fired task (SPEC A8); its session's stop hook holds no more. It takes
// the marker the reminder named and lands only on that delivery: a told from a reminder before a task at, or a bare
// one for a task that has a marker, changes nothing (task 153).
func taskTold(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 2 {
		return usageError{fmt.Errorf("task told needs a task id and the marker its reminder names")}
	}
	marker := ""
	if len(args) > 2 {
		marker = args[2]
	}
	res, err := db.Exec(`update task set told_at = ?1 where id = ?2 and announced_at is not null and told_at is null and closed_at is null
		and (case when ?3 = '' then not (`+ownMarkerTextSQL+`) else cast(marker as text) = ?3 end)`, clockNow().UTC().Format(time.RFC3339), args[1], marker)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("task %s is not a fired task waiting to be told by that reminder: run the task told command the latest reminder of it names; nothing changed", args[1])
	}
	fmt.Fprintf(w, "task %s: told\n", args[1])
	return nil
}

// taskStop puts a task in progress back to to do, with when and the session (SPEC T16).
var taskStop = taskMark{`update task set started_at = null, started_session = null, stopped_at = ?1, stopped_session = nullif(?2, '')
	where id = ?3 and closed_at is null and started_at is not null`, "a task in progress", "to do"}.run

// taskMark is a subcommand that marks one task: update, with ?1 the time now, ?2 the calling session and ?3 the task;
// what the task must be for update to change it; and what it says when it does.
type taskMark struct{ update, is, said string }

// run marks task args[1] and prints "task <id>: <said>", or refuses the task as not being what m.is.
func (m taskMark) run(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 2 {
		return usageError{fmt.Errorf("task %s needs a task id", args[0])}
	}
	res, err := db.Exec(m.update, clockNow().UTC().Format(time.RFC3339), callerSession(db), args[1])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("task %s is not %s; nothing changed", args[1], m.is)
	}
	fmt.Fprintf(w, "task %s: %s\n", args[1], m.said)
	return nil
}

// needsParent refuses a task with no parent on a board that has an open epic, naming the open epics (SPEC T11a,
// Diego #133: "apliquemos que sea obligatorio en trace"). An epic, a reminder with -at and a board with no epic pass.
func needsParent(db *sql.DB, nothing string, except any) error {
	rows, err := db.Query(`select id, cast(text as text) from task where level = 'epic' and closed_at is null and id != ? order by id`, except)
	if err != nil {
		return err
	}
	defer rows.Close()
	var epics []string
	for rows.Next() {
		var id int64
		var text string
		if rows.Scan(&id, &text) != nil {
			return fmt.Errorf("an open epic could not be read; %s", nothing) // never the Scan error: it can quote a stored value
		}
		epics = append(epics, fmt.Sprintf("task %d (epic): %q", id, clip(text, 60)))
	}
	if err := rows.Err(); err != nil || len(epics) == 0 {
		return err
	}
	return fmt.Errorf("this board has epics, so every task goes under one of them, or under one of their stories (trace task list): -under <id>, or -level epic for a new epic; a reminder with a time needs none; %s. Open epics:\n%s", nothing, strings.Join(epics, "\n"))
}

// beforeNaming runs between nameUntold's read and its naming: a test moves a task there, as a task at in another
// process would.
var beforeNaming = func(*sql.DB) {}

// beforeEnrich runs before a claimed task's line is completed (what it waits on, its note): a test makes it slow there.
var beforeEnrich = func(int64) {}

// claimedIDs is the ids nameUntold claimed in this call, as a JSON array for json_each: those it says itself.
func claimedIDs(claimed map[int64]string) string {
	ids := make([]string, 0, len(claimed))
	for id := range claimed {
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	return "[" + strings.Join(ids, ",") + "]"
}

// sendWait is how long a delivery the alarm claimed counts as on its way: past it, a claim still delivering is one an
// alarm that died left (until the next alarm records it crashed), and the target's prompt hook names it (task 153,
// review 7961b39693205807).
const sendWait = 5 * time.Minute
