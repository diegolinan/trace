package main

import (
	"strings"
	"testing"
)

// A task whose only open conditions are criteria of done (-then) is not "itself waiting" for the task after it.
func TestCriteriaAreNotWaiting(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "write it")
	tkTrace(t, root, "task", "then", "1", "the draft reads well")
	tkTrace(t, root, "task", "add", "-text", "publish it", "-after", "1")
	if out, _, _ := rdRun(t, root, "task", "list"); !strings.Contains(out, "after task 1 (open)") || strings.Contains(out, "itself waiting") {
		t.Errorf("a criterion counts as waiting:\n%s", out)
	}
}

// A task row the board cannot read is an error, never a card shown with half its values.
func TestBoardRowUnreadable(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "write it")
	db := tkStore(t, root)
	mustExec(t, db, `update task set self = 2 where id = 1`)
	if _, err := boardRead(db); err == nil {
		t.Error("a row with self = 2 is read as a card")
	}
	mustExec(t, db, `update task set self = 'sk-secret-123' where id = 1`)
	if _, err := boardRead(db); err == nil || strings.Contains(err.Error(), "sk-secret") {
		t.Errorf("the board's error quotes the stored value, or there is none: %v", err)
	}
	mustExec(t, db, `update task set self = 0, points = 'sk-secret-456' where id = 1`)
	// points not 1-13 read as "cannot be read" since task 161, so the start goes and the value stays out
	if out, errOut, code := rdRun(t, root, "task", "start", "1"); code != 0 || strings.Contains(out+errOut, "sk-secret") || !strings.Contains(out, "now in progress") {
		t.Errorf("task start: %d %s %s", code, out, errOut)
	}
	if out, _, _ := rdRun(t, root, "task", "list"); strings.Contains(out, "sk-secret") || !strings.Contains(out, "points cannot be read") {
		t.Errorf("task list: %s", out)
	}
}

// A due task with a malformed value is a failed delivery by id, and the others still go.
func TestAlarmRowUnreadable(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	tkTrace(t, root, "task", "add", "-text", "two")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z'`)
	mustExec(t, db, `update task set self = 2 where id = 1`)
	due, err := toFire(db, "2026-01-02T00:00:00Z")
	if err != nil || len(due) != 1 || due[0].id != 2 {
		t.Fatalf("due: %+v, %v", due, err)
	}
	if got := mutStr(t, db, `select fire_state || '|' || (announced_at is not null) from task where id = 1`); got != "failed|1" {
		t.Errorf("the malformed task is %q, not a failed delivery", got)
	}
}

// task level checks every open task under it, not the first one read (mixed levels only come from an older store or
// a hand edit: the CLI keeps children one rank down).
func TestLevelChecksEveryChild(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "the story", "-level", "story")
	tkTrace(t, root, "task", "add", "-text", "a subtask", "-under", "1", "-level", "task")
	tkTrace(t, root, "task", "add", "-text", "a task", "-under", "1", "-level", "task")
	mustExec(t, tkStore(t, root), `update task set level = 'subtask' where id = 2`)
	if _, _, code := rdRun(t, root, "task", "level", "1", "task"); code == 0 {
		t.Errorf("a task under it was missed: level is now %s", mutStr(t, tkStore(t, root), `select level from task where id = 1`))
	}
}

// An unreadable due task before a healthy one takes none of the healthy one's notes, and is not named.
func TestHookUnreadableKeepsOthersWhole(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	tkTrace(t, root, "task", "add", "-text", "two")
	tkTrace(t, root, "task", "note", "2", "the note of two")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z'`)
	mustExec(t, db, `update task set self = 2 where id = 1`)
	lines, err := nameUntold(db, "s9")
	if err != nil || len(lines) != 2 {
		t.Fatalf("lines: %q %v", lines, err)
	}
	for _, l := range lines {
		if strings.Contains(l, "task 1 is due") == strings.Contains(l, "the note of two") {
			t.Errorf("a note went to the wrong reminder: %q", lines)
		}
	}
	if got := mutStr(t, db, `select count(*) from task_named where task_id = 1`); got != "0" {
		t.Errorf("the unreadable task was named")
	}
}
