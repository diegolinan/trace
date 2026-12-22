package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// openSprintSQL is the open sprint's id; at most one is open (SPEC T18).
const openSprintSQL = `(select id from sprint where closed_at is null)`

// outsideSprintSQL is true when the sprint id of is not the open sprint's: outside it, kanban's one story in progress
// holds (SPEC T16, T18).
func outsideSprintSQL(of string) string {
	return `coalesce(` + of + `, 0) != coalesce(` + openSprintSQL + `, -1)`
}

// taskSprint opens a sprint with -at, -text and story ids, or runs add, out or close on the open one (SPEC T18).
func taskSprint(db *sql.DB, dbPath string, args []string, t newTask, w io.Writer) error {
	if len(args) > 1 {
		if mark, ok := sprintMarks[args[1]]; ok {
			return mark.run(db, args[1:], w)
		}
		if args[1] == "close" {
			return checkedTx(db, w, func(w io.Writer) error { return sprintClose(db, w) }) // no story joins between check and close
		}
		if args[1] == "out" {
			return checkedTx(db, w, func(w io.Writer) error { return sprintOut(db, args[1:], w) })
		}
	}
	var out strings.Builder // printed after the alarm's start, as woken does (SPEC A1)
	if err := checkedTx(db, &out, func(w io.Writer) error { return sprintOpen(db, args[1:], t, w) }); err != nil {
		return err
	}
	if err := wakeAlarm(dbPath); err != nil {
		fmt.Fprintln(os.Stderr, "trace: the sprint is stored; the alarm did not start, the next session start will start it:", err)
	}
	io.WriteString(w, out.String())
	return nil
}

// sprintMarks put an open story into the open sprint or take one out of it, back to the backlog (SPEC T18).
var sprintMarks = map[string]taskMark{
	"add": {`update task set sprint_id = ` + openSprintSQL + ` where id = ?3 and closed_at is null and level = 'story' and ` +
		outsideSprintSQL("sprint_id") + ` and ` + openSprintSQL + ` is not null`, "an open story outside the open sprint", "in the sprint"},
}

var sprintOutMark = taskMark{`update task set sprint_id = null where id = ?3 and closed_at is null and sprint_id = ` + openSprintSQL,
	"a story in the open sprint", "back to the backlog"}

// sprintOut takes a story out of the open sprint, refused when it is in progress and another story outside the sprint
// is too (SPEC T16, T18); run inside a write transaction, which the refusal rolls back.
func sprintOut(db *sql.DB, args []string, w io.Writer) error {
	if err := sprintOutMark.run(db, args, w); err != nil {
		return err
	}
	var started bool
	// level too: an older build could leave a demoted, started task in a sprint; out, it is no story in progress
	if err := db.QueryRow(`select started_at is not null and level = 'story' from task where id = ?`, args[1]).Scan(&started); err != nil {
		return err
	}
	if started {
		return storyInProgress(db, args[1]) // now outside the sprint, it is held like a start
	}
	return nil
}

// sprintOpen stores a sprint: its end, its goal in the user's words and its open stories, and adds its review as a
// task due at the end, so the alarm fires it (SPEC T18); run inside one write transaction, so a story it checks cannot
// change level before it joins (SPEC T9).
func sprintOpen(db *sql.DB, ids []string, t newTask, w io.Writer) error {
	var open int64
	var goal string
	switch err := db.QueryRow(`select id, goal from sprint where closed_at is null`).Scan(&open, &goal); {
	case err == nil:
		return fmt.Errorf("sprint %d is open (%q); close it first (task sprint close); nothing stored", open, goal)
	case !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("the open sprint cannot be read: %v; nothing stored", err)
	}
	if err := sprintNeeds(db, ids, t); err != nil {
		return fmt.Errorf("%v; nothing stored", err)
	}
	var added strings.Builder
	if err := addTask(db, newTask{text: "review the sprint: " + t.text, due: t.due, self: true, repeated: t.repeated}, &added); err != nil {
		return err
	}
	res, err := db.Exec(`insert into sprint(goal, review_task, opened_at, opened_session) values (?, (select max(id) from task), ?, nullif(?, ''))`,
		redacted(t.text), clockNow().UTC().Format(time.RFC3339), callerSession(db))
	if err != nil {
		return err
	}
	sprint, _ := res.LastInsertId()
	for _, id := range ids {
		if _, err := db.Exec(`update task set sprint_id = ? where id = ?`, sprint, id); err != nil {
			return err
		}
	}
	var stored int // an id given twice ("1 1", "1 01") is one story
	if err := db.QueryRow(`select count(*) from task where sprint_id = ?`, sprint).Scan(&stored); err != nil {
		return err
	}
	fmt.Fprintf(w, "sprint %d open: %d stories; its review is %s", sprint, stored, strings.Replace(added.String(), " added", "", 1))
	return nil
}

// sprintNeeds says what a sprint to open lacks: an end, a goal, and stories, each an open story.
func sprintNeeds(db *sql.DB, ids []string, t newTask) error {
	switch {
	case t.due.IsZero():
		return errors.New("a sprint needs its end (-at)")
	case strings.TrimSpace(t.text) == "":
		return errors.New("a sprint needs its goal in the user's words (-text)")
	case len(ids) == 0:
		return errors.New("a sprint needs its stories (their ids)")
	}
	for _, id := range ids {
		var n int
		if err := db.QueryRow(`select count(*) from task where id = ? and closed_at is null and level = 'story'`, id).Scan(&n); err != nil {
			return fmt.Errorf("task %s cannot be read: %v", id, err)
		} else if n == 0 {
			return fmt.Errorf("task %s is not an open story", id)
		}
	}
	return nil
}

// sprintTally is a sprint's stories and points done and in all (dropped ones left out), and its open stories as
// "task <id>" (SPEC T18). One statement, so the tally and the list are the same moment's (task 154).
func sprintTally(db *sql.DB, sprint int64) (done, all, donePoints, allPoints int, left []string, err error) {
	// a row with closed_how 'drop' but closed_at null is still open: it is listed, and only the tally leaves it out; one
	// labelled done but open is not counted done (task 161)
	rows, err := db.Query(`select id, level, text, closed_at is null, count(*) filter (where closed_at is not null and closed_how = 'done') over (),
		count(*) filter (where coalesce(closed_how, '') != 'drop') over (),
		case when max(coalesce(points, 0) not in (0, 1, 2, 3, 5, 8, 13)) filter (where coalesce(closed_how, '') != 'drop') over () then -1 else coalesce(sum(points) filter (where closed_at is not null and closed_how = 'done' and points in (1, 2, 3, 5, 8, 13)) over (), 0) end,
		case when max(coalesce(points, 0) not in (0, 1, 2, 3, 5, 8, 13)) filter (where coalesce(closed_how, '') != 'drop') over () then -1 else coalesce(sum(points) filter (where coalesce(closed_how, '') != 'drop' and points in (1, 2, 3, 5, 8, 13)) over (), 0) end
		from task where sprint_id = ? and (closed_at is null or coalesce(closed_how, '') != 'drop') order by rank, id`, sprint)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var level, text string
		var open bool
		if err = rows.Scan(&id, &level, &text, &open, &done, &all, &donePoints, &allPoints); err != nil {
			return
		}
		if open {
			left = append(left, fmt.Sprintf("task %d (%s): %q", id, known(level, storedLevel(level)), clip(text, 300)))
		}
	}
	err = rows.Err()
	return
}

// tallyText is "<d> of <n> stories done, <p> of <q> points".
func tallyText(done, all, donePoints, allPoints int) string {
	if allPoints < 0 { // a stored point not 1-13: no total that gives it away
		return fmt.Sprintf("%d of %d stories done, points cannot be read", done, all)
	}
	return fmt.Sprintf("%d of %d stories done, %d of %d points", done, all, donePoints, allPoints)
}

// sprintClose closes the open sprint and its review once no story in it is open: the agent first goes over each one
// with the user (SPEC T18).
func sprintClose(db *sql.DB, w io.Writer) error {
	var sprint int64
	var stored sql.NullInt64
	var reviewOpen sql.NullBool // one read: a review_task naming no task or no number (a hand edit) is never printed (task 162)
	if err := db.QueryRow(`select s.id, r.id, r.closed_at is null from sprint s ` + reviewJoin + ` where s.closed_at is null`).Scan(&sprint, &stored, &reviewOpen); errors.Is(err, sql.ErrNoRows) {
		return errors.New("no sprint is open; nothing changed")
	} else if err != nil {
		return fmt.Errorf("the open sprint cannot be read: %v; nothing changed", err)
	} else if !stored.Valid {
		return fmt.Errorf("sprint %d: its review cannot be read; nothing changed", sprint)
	}
	review := stored.Int64
	done, all, donePoints, allPoints, left, err := sprintTally(db, sprint)
	if err != nil {
		return fmt.Errorf("sprint %d: its stories cannot be read: %v; nothing changed", sprint, err)
	}
	if len(left) > 0 {
		return saidWhole{fmt.Sprintf("sprint %d has open stories: %s; ask the user about each one: done, back to the backlog (task sprint out <id>) or into the next sprint; nothing changed",
			sprint, strings.Join(left, "; "))}
	}
	// An open review is closed as done, so it passes what task done checks (SPEC T9); a closed one is left as it is.
	if reviewOpen.Bool {
		open, err := openChildren(db, fmt.Sprint(review))
		if err != nil {
			return fmt.Errorf("the review, task %d: its tasks cannot be read: %v; nothing changed", review, err)
		}
		if open != "" {
			return saidWhole{fmt.Sprintf("the review, task %d, has open tasks under it: %s; ask the user about each one; nothing changed", review, open)}
		}
		unmet, err := criteriaText(db, fmt.Sprint(review))
		if err != nil {
			return fmt.Errorf("the review: %v; nothing changed", err) // criteriaText names the task and what
		}
		if unmet != "" {
			return saidWhole{fmt.Sprintf("the review, task %d, is not done: %s; nothing changed", review, unmet)}
		}
	}
	now, session := clockNow().UTC().Format(time.RFC3339), closerSession()
	if _, err := db.Exec(`update sprint set closed_at = ?, closed_session = nullif(?, '') where id = ?`, now, session, sprint); err != nil {
		return err
	}
	res, err := db.Exec(`update task set closed_at = ?1, told_at = coalesce(told_at, ?1), closed_how = 'done', closed_event = `+newestTyped("?3")+`
		where id = ?2 and closed_at is null`, now, review, session) // tied to the user's words, as task done does
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 { // closed done here, not dropped before: a task -after it is met, as task done does
		if err := metOnDone(db, fmt.Sprint(review)); err != nil {
			return err
		}
	}
	fmt.Fprintf(w, "sprint %d closed: %s\n", sprint, tallyText(done, all, donePoints, allPoints))
	return nil
}

// reviewJoin joins sprint s to its review r only when r is what sprintOpen wrote for it: review_task an integer, r a
// self task titled 'review the sprint: ' and the goal, and held by no other sprint, so an edited review_task neither
// closes another task nor lends its time (task 162, Codex). A consistency check, not proof: a self task with the very
// same text would still pass (story 205).
const reviewJoin = `left join task r on r.id = s.review_task and typeof(s.review_task) = 'integer' and r.self = 1 and r.text = 'review the sprint: ' || s.goal
	and not exists (select 1 from sprint o where o.review_task = s.review_task and o.id != s.id)`

// sprintEnd is when the open sprint ends, its review's time, or why there is none: its review is not its own, or has
// no time (task at took it away), never a blank (Codex).
func sprintEnd(review sql.NullInt64, due, zone string) string {
	switch {
	case !review.Valid:
		return "(its review cannot be read)"
	case due == "":
		return "(its review has no time)"
	}
	return dueText(due, zone, "")
}

// sprintSection is the start block's open sprint: its goal, its end, what is done and what is left (SPEC T18).
func sprintSection(db *sql.DB, w io.Writer) {
	var sprint int64
	var review sql.NullInt64
	var goal, due, zone, end string
	if err := db.QueryRow(`select s.id, s.goal, r.id, coalesce(r.due, ''), coalesce(r.zone, '') from sprint s `+reviewJoin+`
		where s.closed_at is null`).Scan(&sprint, &goal, &review, &due, &zone); errors.Is(err, sql.ErrNoRows) {
		return
	} else if err != nil {
		fmt.Fprintf(w, "### Sprint\nthe open sprint cannot be read: %s\n", shown(err))
		return
	}
	end = sprintEnd(review, due, zone)
	done, all, donePoints, allPoints, left, err := sprintTally(db, sprint)
	if err != nil { // a failed read is not "nothing done, nothing left"
		fmt.Fprintf(w, "### Sprint: %q, until %s\nits stories cannot be read: %s\n", goal, end, shown(err))
		return
	}
	var ids []string
	for _, l := range left {
		ids = append(ids, l[:strings.Index(l, " (")])
	}
	fmt.Fprintf(w, "### Sprint: %q, until %s\n%s; left: %s\n", goal, end, tallyText(done, all, donePoints, allPoints), strings.Join(ids, ", "))
}
