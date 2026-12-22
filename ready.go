package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// SPEC T5 to T7: conditions of ready. A task can wait on another task (-after) or on anything else, in words
// (-needs). Conditions are numbered once per task, in the order given, and fixed when the task is added.

// listFlag is a flag that repeats: each use adds one value.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ", ") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// exitCodeError ends the command with its own exit code (task start: 3 when not ready).
type exitCodeError struct {
	code int
	error
}

// condition is one condition to add: the task it waits on, the words of what it needs, or a criterion of done (then).
type condition struct {
	after       int64
	needs, then string
}

// waitFlag adds an -after or -needs value, tagged, to the one list both share, so their order given is kept (SPEC T5).
type waitFlag struct {
	list *listFlag
	tag  string
}

func (f waitFlag) String() string     { return "" }
func (f waitFlag) Set(v string) error { *f.list = append(*f.list, f.tag+v); return nil }

// conditionsFromFlags reads -after (task ids) and -needs mixed, in the order given (SPEC T5), then -then (SPEC T8); an
// id that is not a number and an empty criterion are refused.
func conditionsFromFlags(waits, then []string) ([]condition, error) {
	var out []condition
	for _, wv := range waits {
		if a, ok := strings.CutPrefix(wv, "after:"); ok {
			id, err := strconv.ParseInt(a, 10, 64)
			if err != nil || id <= 0 { // ids start at 1; 0 would be stored as no condition at all
				return nil, fmt.Errorf("-after %q is not a task id; nothing stored", a)
			}
			out = append(out, condition{after: id})
			continue
		}
		if n := strings.TrimPrefix(wv, "needs:"); strings.TrimSpace(n) == "" {
			return nil, errors.New("-needs needs what it waits on, in words; nothing stored")
		} else {
			out = append(out, condition{needs: n})
		}
	}
	for _, c := range then {
		if strings.TrimSpace(c) == "" {
			return nil, errors.New("-then needs a criterion in words; nothing stored")
		}
		out = append(out, condition{then: c})
	}
	return out, nil
}

// checkAfter refuses an -after on an unknown or dropped task, and says whether the task it names is done (SPEC T5).
func checkAfter(db *sql.DB, conds []condition) (done map[int64]bool, err error) {
	done = map[int64]bool{}
	for _, c := range conds {
		if c.after == 0 {
			continue
		}
		var how sql.NullString
		// closed_at decides: a label on an open task (a hand edit) is no close, and a closed task whose close state TRACE
		// never writes cannot be waited on (task 161)
		if err := db.QueryRow(`select case when closed_at is null then null when closed_how in ('done', 'drop') then closed_how else 'unread' end
			from task where id = ?`, c.after).Scan(&how); err != nil {
			return nil, fmt.Errorf("-after %d: no such task; nothing stored", c.after)
		}
		if how.String == "unread" {
			return nil, fmt.Errorf("-after %d: its stored close state cannot be read; nothing stored", c.after)
		}
		if how.String == "drop" {
			return nil, fmt.Errorf("-after %d: that task was dropped; nothing stored", c.after)
		}
		done[c.after] = how.String == "done"
	}
	return done, nil
}

// addConditions stores a new task's conditions; an -after on a task already done is stored as met.
func addConditions(db *sql.DB, task int64, conds []condition, done map[int64]bool) error {
	now := clockNow().UTC().Format(time.RFC3339)
	for i, c := range conds {
		met := ""
		if done[c.after] { // done holds -after ids only
			met = now
		}
		if _, err := db.Exec(`insert into task_condition(task_id, n, after_id, needs, done_when, met_at) values (?, ?, nullif(?, 0), nullif(?, ''), nullif(?, ''), nullif(?, ''))`,
			task, i+1, c.after, redacted(c.needs), redacted(c.then), met); err != nil {
			return err
		}
	}
	return nil
}

// metOnDone meets every -after condition on a task just closed as done (SPEC T5).
func metOnDone(db *sql.DB, task string) error {
	_, err := db.Exec(`update task_condition set met_at = ? where after_id = ? and met_at is null`, clockNow().UTC().Format(time.RFC3339), task)
	return err
}

// waitersOf names the open tasks with an unmet condition on task, for task drop (SPEC T6).
func waitersOf(db *sql.DB, task string) ([]string, error) {
	rows, err := db.Query(`select distinct c.task_id from task_condition c join task t on t.id = c.task_id
		where c.after_id = ? and c.met_at is null and t.closed_at is null order by c.task_id`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, fmt.Sprintf("task %d waits on it", id))
	}
	return out, rows.Err()
}

// taskMet meets condition n of an open task: a -needs, or an -after whose task was dropped. It records when, the
// session and the user's newest typed message in it (SPEC T6).
func taskMet(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 3 {
		return usageError{errors.New("task met needs a task id and a condition number")}
	}
	// the task waited on as it is, never the stored id or label: only a task still open holds its condition; one gone or
	// closed in any way (a hand edit can leave it unmet) is met like a dropped one (task 161)
	var after sql.NullInt64
	var closed bool
	err := db.QueryRow(`select a.id, a.closed_at is not null from task_condition c join task t on t.id = c.task_id
		left join task a on a.id = c.after_id where c.task_id = ? and c.n = ? and c.met_at is null and t.closed_at is null`,
		args[1], args[2]).Scan(&after, &closed)
	if err != nil {
		return fmt.Errorf("task %s has no open condition %s; nothing changed", args[1], args[2])
	}
	if after.Valid && !closed {
		return fmt.Errorf("condition %s of task %s waits on task %d, still open: it is met when that task is done; nothing changed", args[2], args[1], after.Int64)
	}
	// run in checkedTx, so the read above holds; met_at is null and one row keep another session's meeting (Codex, 161)
	res, err := db.Exec(`update task_condition set met_at = ?1, met_session = nullif(?2, ''), met_event = `+newestTyped("?2")+`
		where task_id = ?3 and n = ?4 and met_at is null`, clockNow().UTC().Format(time.RFC3339), callerSession(db), args[1], args[2])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return fmt.Errorf("task %s: condition %s could not be met; nothing changed", args[1], args[2])
	}
	fmt.Fprintf(w, "task %s: condition %s met\n", args[1], args[2])
	return nil
}

// taskStart checks a task before work on it starts: ready, and then in progress (SPEC T16), or what it waits on with
// exit 3, recording nothing (SPEC T7).
func taskStart(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 2 {
		return usageError{errors.New("task start needs a task id")}
	}
	var id int64
	var g taskTag
	if err := db.QueryRow(`select t.id, `+tagSQL+` from task t left join task p on p.id = t.parent_id where t.id = ? and t.closed_at is null`, args[1]).Scan(append([]any{&id}, g.dest()...)...); errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s is not an open task", args[1])
	} else if err != nil {
		return fmt.Errorf("task %s cannot be read; nothing changed", args[1]) // never err: it can quote a stored value
	}
	name := tagged(id, g.String())
	readWait := func() (string, error) {
		waiting, err := waitingOn(db, id, 0)
		if err != nil {
			return "", fmt.Errorf("what %s waits on cannot be read; nothing changed", name) // never err: it can quote a stored value
		}
		lacks, err := unrefined(db, id) // SPEC T15a: a story starts refined
		if err != nil {
			return "", fmt.Errorf("%s cannot be read; nothing changed", name)
		}
		return strings.Trim(waiting+"; "+lacks, "; "), nil
	}
	waiting, err := readWait() // a blocked task is told so without the write lock
	if err != nil {
		return err
	}
	if waiting != "" { // closed by another process meanwhile: not "not ready"
		var open bool
		if err := db.QueryRow(`select exists (select 1 from task where id = ? and closed_at is null)`, id).Scan(&open); err != nil {
			return fmt.Errorf("%s cannot be read; nothing changed", name)
		} else if !open {
			return fmt.Errorf("task %s is not an open task", args[1])
		}
	}
	if waiting == "" {
		if err := writeTx(db, io.Discard, func(io.Writer) error { // read again under the lock that writes the start
			var open bool
			if err := db.QueryRow(`select exists (select 1 from task where id = ? and closed_at is null)`, id).Scan(&open); err != nil {
				return fmt.Errorf("%s cannot be read; nothing changed", name)
			} else if !open {
				return fmt.Errorf("task %s is not an open task", args[1]) // closed by another process since it was read
			}
			if waiting, err = readWait(); err != nil || waiting != "" {
				return err
			}
			return startOpen(db, id)
		}); err != nil {
			return err
		}
	}
	if waiting == "" {
		fmt.Fprintf(w, "%s is ready; now in progress\n", name)
	} else {
		fmt.Fprintf(w, "%s is not ready: %s\n", name, waiting)
	}
	if done, err := criteriaText(db, args[1]); err != nil {
		fmt.Fprintf(w, "done when: cannot be read: %s\n", shown(err))
	} else if done != "" {
		fmt.Fprintf(w, "done when: %s\n", done)
	}
	if note := noteOf(db, id, wholeNotes); note != "" {
		fmt.Fprintln(w, note)
	}
	if waiting != "" {
		return exitCodeError{3, fmt.Errorf("task %d is not ready", id)}
	}
	return nil
}

// taskThen adds a criterion of done to an open task, with the task's next condition number (SPEC T8).
func taskThen(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 3 || strings.TrimSpace(args[2]) == "" {
		return usageError{errors.New(`task then needs a task id and a criterion in words; nothing stored`)}
	}
	// the smallest number free from 1 to the new count, the range the readers accept: a malformed number (a hand edit)
	// neither overflows nor gives the next (task 161)
	res, err := db.Exec(`with recursive k(v) as (select 1 union all select v + 1 from k
		where v <= (select count(*) from task_condition where task_id = ?2))
		insert into task_condition(task_id, n, done_when) select id, (select min(v) from k
		where v not in (select n from task_condition where task_id = ?2 and typeof(n) = 'integer')), ?1
		from task where id = ?2 and closed_at is null`, redacted(args[2]), args[1])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("task %s is not an open task; nothing stored", args[1])
	}
	id, _ := res.LastInsertId()
	var n int64
	db.QueryRow(`select n from task_condition where rowid = ?`, id).Scan(&n)
	fmt.Fprintf(w, "task %s: criterion %d added\n", args[1], n)
	return nil
}

// criteriaText is a task's unmet criteria of done as then <n>: "<words>", joined, or "" when none is unmet (SPEC T9);
// a failed read is an error, never "none".
func criteriaText(db *sql.DB, task string) (string, error) {
	rows, err := db.Query(`select case when n between 1 and (select count(*) from task_condition k where k.task_id = task_condition.task_id) then n else -1 end, done_when from task_condition where task_id = ? and done_when is not null and met_at is null order by n`, task)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var n int64
		var words string
		if err := rows.Scan(&n, &words); err != nil || n < 1 {
			return "", unread(task, "its criteria")
		}
		parts = append(parts, fmt.Sprintf("then %d: %s", n, strconv.Quote(strings.Join(strings.Fields(clip(words, 300)), " "))))
	}
	return strings.Join(parts, "; "), rows.Err()
}

// waitingOn is "waiting on: ..." with a task's unmet conditions, at most limit (0: all) and how many more, or "" when
// it waits on nothing (SPEC T7). -needs words are clipped to one line and quoted. A failed read is an error, never "".
func waitingOn(db *sql.DB, task int64, limit int) (string, error) {
	parts, err := unmetConditions(db, task, conditionText)
	if err != nil || len(parts) == 0 {
		return "", err
	}
	if limit > 0 && len(parts) > limit {
		parts = append(parts[:limit], fmt.Sprintf("and %d more", len(parts)-limit))
	}
	return "waiting on: " + strings.Join(parts, "; "), nil
}

// unmetConditions is each unmet condition of a task, in order, as show writes it (SPEC T7, T24).
func unmetConditions(db *sql.DB, task int64, show func(n, after int64, needs, how string, waits bool) string) ([]string, error) {
	rows, err := db.Query(`select case when c.n between 1 and (select count(*) from task_condition k where k.task_id = c.task_id) then c.n else -1 end, case when c.after_id is not null and a.id is null then -1 else coalesce(c.after_id, 0) end, coalesce(c.needs, ''), case when a.closed_at is null then '' when a.closed_how in ('done', 'drop') then a.closed_how else 'unread' end,
		exists (select 1 from task_condition x where x.task_id = c.after_id and x.met_at is null and x.done_when is null)
		from task_condition c left join task a on a.id = c.after_id where c.task_id = ? and c.met_at is null and c.done_when is null order by c.n`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var parts []string
	bad := false
	for rows.Next() {
		var n, after int64
		var needs, how string
		var waits bool
		// after < 0: a task it waits on is no task; neither a task nor words: nothing to wait on (task 162)
		if err := rows.Scan(&n, &after, &needs, &how, &waits); err != nil || after < 0 || n < 1 || how == "unread" || after == 0 && strings.TrimSpace(needs) == "" {
			bad, parts = true, append(parts, "cannot be read") // the board shows the others beside it; every caller gets the error
			continue
		}
		parts = append(parts, show(n, after, needs, how, waits))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if bad {
		return parts, unread(task, "its conditions")
	}
	return parts, nil
}

// conditionText is one unmet condition as shown: need n: "<words>", or after task <id> and its state.
func conditionText(n, after int64, needs, how string, waits bool) string {
	if after == 0 {
		return fmt.Sprintf("need %d: %s", n, strconv.Quote(strings.Join(strings.Fields(clip(needs, 300)), " ")))
	}
	state := "open"
	switch {
	case how == "drop":
		state = "dropped"
	case how == "done": // done, though its condition is unmet (a hand edit): task met clears it
		state = "done"
	case waits:
		state = "open, itself waiting"
	}
	return fmt.Sprintf("after task %d (%s)", after, state)
}

// withWaiting adds to each task line what its task waits on, at most three conditions (SPEC T7).
func withWaiting(db *sql.DB, lines []string, ids []int64) []string {
	for i, id := range ids {
		lines[i] += staleOf(db, id) // SPEC T34
		if l, err := linksOf(db, id, "related: "); err == nil && l != "" { // SPEC T33
			lines[i] += " " + l
		}
		if w, err := waitingOn(db, id, 3); err != nil {
			lines[i] += " waiting on: cannot be read" // never the error: these lines reach sessions, and it can quote a stored value
		} else if w != "" {
			lines[i] += " " + w
		}
		if r, err := unrefined(db, id); err == nil && r != "" { // SPEC T15a
			lines[i] += " " + r
		}
	}
	return lines
}
