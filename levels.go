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

// levels are a task's levels, top first; each goes only under the one before it (SPEC T10, T11).
var levels = []string{"epic", "story", "task", "subtask"}

// levelRank is a level's place in levels, or -1 for any other word.
func levelRank(level string) int {
	for i, l := range levels {
		if l == level {
			return i
		}
	}
	return -1
}

// fitsUnder says why a task at level cannot sit under a parent at parentLevel ("" for none), or nil when it can: a
// parent is exactly one level up, an epic has none, a subtask must have one (SPEC T11); a task may also go straight
// under an epic, beside the stories, as in Jira (reminders hung under epics had become stories).
func fitsUnder(level, parentLevel string) error {
	rank := levelRank(level)
	switch {
	case level == "task" && parentLevel == "epic":
		return nil
	case rank < 0:
		return fmt.Errorf("%q is not a level: epic, story, task or subtask", level)
	case parentLevel == "" && level == "subtask":
		return errors.New("a subtask goes under a task (-under <id>)")
	case parentLevel == "":
		return nil
	case rank == 0:
		return errors.New("an epic goes under nothing")
	case levelRank(parentLevel) != rank-1:
		return fmt.Errorf("%s goes under %s, not under %s", level, levels[rank-1], parentLevel)
	}
	return nil
}

// taskTag is what shows a task's level, points, parent and progress to the agent (SPEC T13, T15, T16), scanned from
// tagSQL.
type taskTag struct {
	level, parentLevel string
	parent             int64
	points             int
	started            bool
}

// dest is where a row's tagSQL columns are scanned into.
func (g *taskTag) dest() []any {
	return []any{&g.level, &g.parentLevel, &g.parent, &g.points, &g.started}
}

// String is "story, 3 points, in epic 3, in progress", "epic, 8 points", "epic", "in progress", or "" for a task with
// no parent not started, the only kind there was before levels.
func (g taskTag) String() string {
	var parts []string
	if g.parent != 0 || g.level != "task" {
		parts = append(parts, known(g.level, storedLevel(g.level)))
	}
	if g.points < 0 { // a stored point not 1-13, its own or a story's under an epic: never shown, nor a sum that gives it away
		parts = append(parts, "points cannot be read")
	} else if g.points > 0 {
		parts = append(parts, pointsText(g.points))
	}
	if g.parent < 0 {
		parts = append(parts, "its parent cannot be read")
	} else if g.parent != 0 {
		parts = append(parts, fmt.Sprintf("in %s %d", known(g.parentLevel, storedLevel(g.parentLevel)), g.parent))
	}
	if g.started {
		parts = append(parts, "in progress")
	}
	return strings.Join(parts, ", ")
}

// tagged is "task <id>" with its level tag in parentheses when it has one.
func tagged(id int64, tag string) string {
	if tag == "" {
		return fmt.Sprintf("task %d", id)
	}
	return fmt.Sprintf("task %d (%s)", id, tag)
}

// tagSQL selects a task t's taskTag: its level, its parent's level, its parent's id (0 for none), its points, an
// epic's being the sum of its stories' not dropped (SPEC T15), and whether it is in progress (SPEC T16); it needs
// "left join task p on p.id = t.parent_id". total, not sum: sum's overflow fails the whole read (the alarm's batch); total
// is exact up to 2^53 and rounds above it, which only hand-edited points reach (the CLI stores 1 to 13).
const tagSQL = `t.level, coalesce(p.level, ''), case when t.parent_id is null then 0 when p.id is null then -1 else t.parent_id end,
	case when t.level = 'epic' then (select case when max(coalesce(c.points, 0) not in (0, 1, 2, 3, 5, 8, 13)) then -1 else cast(total(c.points) as integer) end from task c
	where c.parent_id = t.id and coalesce(c.closed_how, '') != 'drop') when coalesce(t.points, 0) not in (0, 1, 2, 3, 5, 8, 13) then -1 else coalesce(t.points, 0) end, t.started_at is not null`

// openLevel is an open task's level, or an error naming it as not open.
func openLevel(db *sql.DB, id string) (string, error) {
	var level string
	if err := db.QueryRow(`select level from task where id = ? and closed_at is null`, id).Scan(&level); err != nil {
		return "", fmt.Errorf("task %s is not an open task", id)
	}
	if !storedLevel(level) {
		return "", unread(id, "its stored level")
	}
	return level, nil
}

// placeTask resolves task add's -level and -under: the level (below the parent's when not given, else task) and the
// parent's id (0 for none), or why it cannot be placed (SPEC T10, T11). A reminder (a time, no kind or points) under
// an epic is a task, never a story to refine (task 197), read from the parent level read here (Codex review 9c9a7e56).
func placeTask(db *sql.DB, level, under string, reminder bool) (string, int64, error) {
	parentLevel := ""
	var parent int64
	if under != "" {
		if err := db.QueryRow(`select id, level from task where id = ? and closed_at is null`, under).Scan(&parent, &parentLevel); err != nil {
			return level, parent, fmt.Errorf("-under %s is not an open task; nothing stored", under)
		}
		if !storedLevel(parentLevel) {
			return level, parent, fmt.Errorf("%v; nothing stored", unread(under, "its stored level"))
		}
	}
	if level == "" && reminder && parentLevel == "epic" {
		level = "task"
	} else if level == "" {
		level = below[parentLevel]
	}
	if err := fitsUnder(level, parentLevel); err != nil {
		return level, parent, fmt.Errorf("%v; nothing stored", err)
	}
	return level, parent, nil
}

// below is the level a task takes under a parent at each level when -level is not given: task with no parent, and
// subtask under a subtask, which fitsUnder then refuses.
var below = map[string]string{"": "task", "epic": "story", "story": "task", "task": "subtask", "subtask": "subtask"}

// recordMove sets what a move or level change changed on an open task, with when and the session that ran it
// (SPEC T11).
func recordMove(db *sql.DB, set string, value any, id string) error {
	_, err := db.Exec(`update task set `+set+` = ?1, moved_at = ?2, moved_session = nullif(?3, '') where id = ?4`,
		value, clockNow().UTC().Format(time.RFC3339), callerSession(db), id)
	return err
}

// taskUnder moves an open task under another open task one level up, or out of its parent with none (SPEC T11), in
// one write transaction, so the parent it checks is still open when the task moves.
func taskUnder(db *sql.DB, args []string, w io.Writer) error {
	return checkedTx(db, w, func(w io.Writer) error { return moveUnder(db, args, w) })
}

func moveUnder(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 3 {
		return usageError{errors.New("task under needs a task id and a parent id or none")}
	}
	id, errID := strconv.ParseInt(args[1], 10, 64)
	p, errP := strconv.ParseInt(args[2], 10, 64)
	if errID != nil || (errP != nil && args[2] != "none") { // SQLite would read "2.0" as task 2 (Codex review 37b4774a)
		return fmt.Errorf("task under needs whole task ids, or none; nothing changed")
	}
	args = []string{args[0], strconv.FormatInt(id, 10), args[2]}
	if args[2] != "none" {
		args[2] = strconv.FormatInt(p, 10)
	}
	level, err := openLevel(db, args[1])
	if err != nil {
		return fmt.Errorf("%v; nothing changed", err)
	}
	var parent any
	parentLevel := ""
	if args[2] != "none" {
		if parentLevel, err = openLevel(db, args[2]); err != nil {
			return fmt.Errorf("%v; nothing changed", err)
		}
		parent = args[2]
	}
	relevel := ""
	if err := fitsUnder(level, parentLevel); err != nil {
		// T11a: a move under a parent at another level takes the level below it in the same step, so a task never
		// has to stand loose on the way; setLevel below refuses it if points or open children do not fit
		r := levelRank(parentLevel) + 1
		if parent == nil || args[1] == args[2] || r < 1 || r >= len(levels) {
			return fmt.Errorf("%v; nothing changed", err)
		}
		relevel = levels[r]
	}
	if parent == nil && level != "epic" {
		var reminder int
		if err := db.QueryRow(`select due is not null from task where id = ?`, args[1]).Scan(&reminder); err != nil {
			return err
		}
		if reminder == 0 {
			if err := needsParent(db, "nothing changed", args[1]); err != nil { // SPEC T11a: a task is not taken out to stand loose
				return err
			}
		}
	}
	if parent != nil { // the parent would close only after the task: not if the task already depends on the parent (T33)
		if loop, err := dependsOn(db, id, p); err != nil {
			return err
		} else if loop {
			return fmt.Errorf("task %s already depends on task %s (it waits on it), so it cannot go under it; nothing changed", args[1], args[2])
		}
	}
	if err := recordMove(db, "parent_id", parent, args[1]); err != nil {
		return err
	}
	where := "none"
	if parent != nil {
		where = "task " + args[2]
	}
	if relevel != "" {
		if err := setLevel(db, []string{"level", args[1], relevel}, io.Discard); err != nil {
			return err // the write transaction rolls the move back
		}
		where += ", now a " + relevel
	}
	fmt.Fprintf(w, "task %s: under %s\n", args[1], where)
	return nil
}

// taskLevel changes an open task's level, keeping its parent one level up and its open children one level down
// (SPEC T10), in one write transaction, so the parent and children it checks do not move meanwhile.
func taskLevel(db *sql.DB, args []string, w io.Writer) error {
	return checkedTx(db, w, func(w io.Writer) error { return setLevel(db, args, w) })
}

func setLevel(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 3 {
		return usageError{errors.New("task level needs a task id and a level")}
	}
	_, kind, points, err := openSize(db, args[1])
	if err == nil {
		err = keptSize(args[1], kind, points)
	}
	if err != nil {
		return fmt.Errorf("%v; nothing changed", err)
	}
	var parentLevel string
	var hasParent bool
	if err := db.QueryRow(`select t.parent_id is not null, coalesce(p.level, '') from task t left join task p on p.id = t.parent_id where t.id = ?`, args[1]).Scan(&hasParent, &parentLevel); err != nil {
		return fmt.Errorf("%v; nothing changed", unread(args[1], "its parent"))
	}
	if hasParent && !storedLevel(parentLevel) { // a parent gone or malformed is no "none"
		return fmt.Errorf("%v; nothing changed", unread(args[1], "its parent's stored level"))
	}
	if err := fitsUnder(args[2], parentLevel); err != nil {
		return fmt.Errorf("%v; nothing changed", err)
	}
	if err := sized(args[2], kind, points); err != nil {
		return fmt.Errorf("%v; nothing changed", err) // a kind or points only a story has (SPEC T14, T15)
	}
	if !hasParent && args[2] != "epic" { // an epic made a story would stand loose beside the other epics (T11a)
		var reminder bool
		if err := db.QueryRow(`select due is not null from task where id = ?`, args[1]).Scan(&reminder); err != nil {
			return err
		}
		if !reminder {
			if err := needsParent(db, "nothing changed", args[1]); err != nil {
				return err
			}
		}
	}
	children, err := openChildLevels(db, args[1])
	if err != nil {
		return fmt.Errorf("the tasks under it cannot be read: %v; nothing changed", err)
	}
	for _, child := range children {
		if levelRank(child) < 0 { // never the stored value: it can be anything
			return errors.New("an open task under it has a level that is not one; nothing changed")
		}
		if err := fitsUnder(child, args[2]); err != nil {
			return fmt.Errorf("an open task under it is a %s: %v; move the tasks under it first (task under <id> <parent>), then this one; nothing changed", child, err)
		}
	}
	if err := relevelHeld(db, args[1], args[2]); err != nil {
		return err
	}
	if err := recordMove(db, "level", args[2], args[1]); err != nil {
		return err
	}
	fmt.Fprintf(w, "task %s: %s\n", args[1], args[2])
	return nil
}

// openChildLevels is the level of each open task directly under a task, every one of them.
func openChildLevels(db *sql.DB, task string) ([]string, error) {
	rows, err := db.Query(`select distinct level from task where parent_id = ? and closed_at is null`, task)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var levels []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		levels = append(levels, l)
	}
	return levels, rows.Err()
}

// relevelHeld says why the board holds an open task's change to level: a story in the open sprint becoming anything
// else (a sprint holds stories, SPEC T18), or a task in progress becoming a story while another story is (SPEC T16).
func relevelHeld(db *sql.DB, id, level string) error {
	var started, inSprint, story bool
	if err := db.QueryRow(`select started_at is not null, coalesce(sprint_id = `+openSprintSQL+`, 0), level = 'story' from task where id = ?`, id).Scan(&started, &inSprint, &story); err != nil {
		return err
	}
	switch {
	case inSprint && level != "story":
		return fmt.Errorf("task %s is in the sprint: take it out first (task sprint out %s); nothing changed", id, id)
	case started && level == "story":
		if err := storyInProgress(db, id); err != nil || story { // already a story: refined when it started
			return err
		}
		// T15a: a story in progress is refined, and a task cannot carry points before it is a story (Codex review f21a8812)
		return fmt.Errorf("task %s is in progress, and a story starts only refined: stop it (task stop %s), make it a story, refine it, then start it; nothing changed", id, id)
	}
	return nil
}

// openChildren is the open tasks directly under a task as task <n> (<level>): "<words>", joined, or "" (SPEC T12); a
// failed read is an error, never "none".
func openChildren(db *sql.DB, task string) (string, error) {
	rows, err := db.Query(`select id, level, text from task where parent_id = ? and closed_at is null order by id`, task)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var id int64
		var level, text string
		if err := rows.Scan(&id, &level, &text); err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("task %d (%s): %q", id, known(level, storedLevel(level)), clip(text, 300)))
	}
	return strings.Join(parts, "; "), rows.Err()
}

// treeOrder puts tasks in tree order: each top task (no open parent) in the order given, then its children the same
// way, depth first; depth says how deep each one sits (SPEC T13).
func treeOrder(ids, parents []int64) (order []int, depth []int) {
	at := map[int64]int{}
	for i, id := range ids {
		at[id] = i
	}
	kids := map[int64][]int{}
	var walk func(i, d int)
	walk = func(i, d int) {
		order, depth = append(order, i), append(depth, d)
		for _, k := range kids[ids[i]] {
			walk(k, d+1)
		}
	}
	var tops []int
	for i, p := range parents {
		if _, open := at[p]; open { // no task has id 0
			kids[p] = append(kids[p], i)
		} else {
			tops = append(tops, i)
		}
	}
	for _, i := range tops {
		walk(i, 0)
	}
	return order, depth
}
