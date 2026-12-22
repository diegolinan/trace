package main

import (
	"strings"
	"testing"
)

// task then numbers the new criterion from the numbers TRACE writes, never from a malformed one (a hand edit), and
// says a number it wrote (task 161).
func TestThenNumbersPastMalformedOnes(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "the story", "-level", "story")
	tkTrace(t, root, "task", "then", "1", "first")
	db := tkStore(t, root)
	mustExec(t, db, `update task_condition set n = 9223372036854775807 where task_id = 1`)
	out, _, code := rdRun(t, root, "task", "then", "1", "second")
	if code != 0 || !strings.Contains(out, "criterion 1 added") || strings.Contains(out, "9223372036854775807") {
		t.Errorf("task then, exit %d: %q", code, out)
	}
}

// A condition waiting on a task that no longer exists (a hand edit) can be met, as one on a dropped task, and its
// stored id is not shown as a task still open (task 161).
func TestMetOnAGoneTask(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "first")
	tkTrace(t, root, "task", "add", "-text", "second", "-after", "1")
	db := tkStore(t, root)
	mustExec(t, db, `update task_condition set after_id = 777 where task_id = 2`)
	out, errs, code := rdRun(t, root, "task", "met", "2", "1")
	if code != 0 || strings.Contains(out+errs, "777") {
		t.Errorf("task met, exit %d: %q %q", code, out, errs)
	}
}

// A criterion added after a hand renumbering takes a number the readers accept: the smallest free one up to the new
// count, so the board and task start read it (Codex review 3aa73161e).
func TestThenTakesANumberReadersAccept(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "the story", "-level", "story")
	tkTrace(t, root, "task", "then", "1", "first")
	db := tkStore(t, root)
	mustExec(t, db, `update task_condition set n = 42 where task_id = 1`)
	if out, _, code := rdRun(t, root, "task", "then", "1", "second"); code != 0 || !strings.Contains(out, "criterion 1 added") {
		t.Errorf("task then, exit %d: %q", code, out)
	}
}

// task met reads a missing prerequisite stored as text, and does not meet one still open under a stale drop label
// (Codex review 3aa73161e).
func TestMetReadsTheTaskNotTheLabel(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "first")
	tkTrace(t, root, "task", "add", "-text", "second", "-after", "1")
	tkTrace(t, root, "task", "add", "-text", "third", "-after", "1")
	db := tkStore(t, root)
	mustExec(t, db, `update task_condition set after_id = 'missing' where task_id = 2`)
	if _, errs, code := rdRun(t, root, "task", "met", "2", "1"); code != 0 {
		t.Errorf("a condition on a missing task stored as text was refused: %s", errs)
	}
	mustExec(t, db, `update task set closed_how = 'drop' where id = 1`)
	if _, _, code := rdRun(t, root, "task", "met", "3", "1"); code == 0 {
		t.Error("met a condition on a task still open under a drop label")
	}
}

// An -after on an open task with a stale close label (a hand edit) waits on it: done is not met, drop is not refused;
// and what a task waits on shows such a task as open (Codex review 4077c45c6).
func TestAfterReadsClosedAtNotTheLabel(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "labelled done")
	tkTrace(t, root, "task", "add", "-text", "labelled drop")
	db := tkStore(t, root)
	mustExec(t, db, `update task set closed_how = 'done' where id = 1`)
	mustExec(t, db, `update task set closed_how = 'drop' where id = 2`)
	if _, errs, code := rdRun(t, root, "task", "add", "-text", "third", "-after", "1", "-after", "2"); code != 0 {
		t.Fatalf("an -after on open tasks was refused: %s", errs)
	}
	if got := mutStr(t, db, `select count(*) from task_condition where task_id = 3 and met_at is null`); got != "2" {
		t.Errorf("%s of the 2 conditions on open tasks are unmet, want 2", got)
	}
	var hows []string
	if _, err := unmetConditions(db, 3, func(_, _ int64, _, how string, _ bool) string { hows = append(hows, how); return "" }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(hows, ",") != "," {
		t.Errorf("close labels shown for open tasks: %q", hows)
	}
}

// A prerequisite closed with a close state TRACE never writes (a hand edit) is no open task: a new -after on it is
// refused as unreadable, an existing one shows as unreadable, and task met can meet it (Codex, trace-161).
func TestClosedPrerequisiteWithABadLabel(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "first")
	tkTrace(t, root, "task", "add", "-text", "second", "-after", "1")
	db := tkStore(t, root)
	mustExec(t, db, `update task set closed_at = '2026-12-01T10:00:00Z', closed_how = 'bogus' where id = 1`)
	if _, errs, code := rdRun(t, root, "task", "add", "-text", "third", "-after", "1"); code == 0 || !strings.Contains(errs, "cannot be read") || strings.Contains(errs, "bogus") {
		t.Errorf("a new -after on a badly closed task, exit %d: %s", code, errs)
	}
	if parts, err := unmetConditions(db, 2, conditionText); err == nil || len(parts) != 1 || parts[0] != "cannot be read" {
		t.Errorf("the waiting output: %q %v", parts, err)
	}
	if _, errs, code := rdRun(t, root, "task", "met", "2", "1"); code != 0 {
		t.Errorf("task met refused a condition on a closed task: %s", errs)
	}
}

// A done prerequisite whose condition is unmet (a hand edit) shows done, not open (Codex review 5d7735eb5).
func TestDonePrerequisiteShowsDone(t *testing.T) {
	if got := conditionText(1, 7, "", "done", false); got != "after task 7 (done)" {
		t.Errorf("shown %q", got)
	}
}
