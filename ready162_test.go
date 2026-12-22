package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

// A condition with nothing to wait on (a hand edit) is no condition TRACE writes: start says it cannot be read, and
// the board shows that, not an empty need (task 162, Codex 18/12).
func TestEmptyConditionCannotBeRead(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "empty")
	tkTrace(t, root, "task", "add", "-text", "blank")
	db := tkStore(t, root)
	mustExec(t, db, `insert into task_condition(task_id, n) values (1, 1)`)
	mustExec(t, db, `insert into task_condition(task_id, n, needs) values (2, 1, '   ')`)
	d, err := boardRead(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Details) != 2 {
		t.Fatalf("the board has %d cards, want both tasks", len(d.Details))
	}
	for _, c := range d.Details {
		if !slices.Equal(c.Waits, []string{"cannot be read"}) {
			t.Errorf("task %d waits %q", c.ID, c.Waits)
		}
	}
	for _, id := range []string{"1", "2"} {
		if _, errOut, code := rdRun(t, root, "task", "start", id); code == 0 || !strings.Contains(errOut, "cannot be read") || strings.Contains(errOut, `""`) {
			t.Errorf("start %s: exit %d, %q", id, code, errOut)
		}
	}
}

// A criterion numbered past its task's count (a hand edit), which task done refuses, is not shown as a normal one on
// the board, and a met one of them does not count as met (task 162, review of v0.3.104).
func TestBoardCriterionOutOfRangeCannotBeRead(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "story")
	tkTrace(t, root, "task", "then", "1", "first")
	tkTrace(t, root, "task", "then", "1", "second secret")
	tkTrace(t, root, "task", "then", "1", "third secret")
	db := tkStore(t, root)
	mustExec(t, db, `update task_condition set n = 900, met_at = '2026-12-04T18:00:00Z' where done_when = 'second secret'`)
	mustExec(t, db, `update task_condition set n = 1.5, met_at = '2026-12-04T18:00:00Z' where done_when = 'third secret'`) // in range, no integer (Codex)
	d, err := boardRead(db)
	if err != nil {
		t.Fatal(err)
	}
	c := d.Details[0]
	if len(c.Criteria) != 3 || c.Criteria[0].Text != "first" || c.Criteria[1] != (boardCriterion{Text: "cannot be read"}) || c.Criteria[2] != (boardCriterion{Text: "cannot be read"}) || c.Met != 0 {
		t.Errorf("criteria %+v, met %d", c.Criteria, c.Met)
	}
}

// A sprint whose review is no task, or no number (a hand edit), is not closed, and the refusal quotes neither the
// stored value nor a driver error (task 162, review of v0.3.104).
func TestSprintCloseWithABadReviewQuotesNothing(t *testing.T) {
	for _, bad := range []string{"987654", "'secret'"} {
		root := spRoot(t)
		tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
		tkTrace(t, root, "task", "sprint", "out", "1")
		db := tkStore(t, root)
		mustExec(t, db, `update sprint set review_task = `+bad)
		_, errOut, code := rdRun(t, root, "task", "sprint", "close")
		if code == 0 || !strings.Contains(errOut, "nothing changed") || strings.Contains(errOut, strings.Trim(bad, "'")) || strings.Contains(errOut, "sql") {
			t.Errorf("review %s: exit %d, %q", bad, code, errOut)
		}
		if got := mutStr(t, db, `select closed_at is null from sprint`); got != "1" {
			t.Errorf("review %s: the sprint closed", bad)
		}
	}
}

// A review_task edited to name another task, a self reminder of another goal or a task with the review's words that
// is no self reminder, closes neither the sprint nor that task; a goal the redactor cut still closes (task 162, Codex).
func TestSprintCloseClosesOnlyItsOwnReview(t *testing.T) {
	for name, other := range map[string][]string{
		"other goal": {"-text", "review the sprint: another goal", "-self"},
		"not self":   {"-text", "review the sprint: goal"},
	} {
		root := spRoot(t)
		tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
		tkTrace(t, root, "task", "sprint", "out", "1")
		tkTrace(t, root, append([]string{"task", "add"}, other...)...)
		db := tkStore(t, root)
		mustExec(t, db, `update sprint set review_task = (select max(id) from task)`)
		if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, "its review cannot be read; nothing changed") {
			t.Errorf("%s: exit %d, %q", name, code, errOut)
		}
		if got := mutStr(t, db, `select (select closed_at is null from sprint) || (select count(*) from task where closed_at is not null)`); got != "10" {
			t.Errorf("%s: sprint open and no task closed, got %s", name, got)
		}
	}
	// another sprint's review, same goal: the sprint's own review would stay open (Codex)
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	tkTrace(t, root, "task", "sprint", "close")
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-11T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	db := tkStore(t, root)
	mustExec(t, db, `update sprint set review_task = (select review_task from sprint where id = 1) where id = 2`)
	if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, "its review cannot be read") {
		t.Errorf("another sprint's review: exit %d, %q", code, errOut)
	}
	root = spRoot(t)
	key := "sk-" + strings.Repeat("a", 24)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "rotate "+key, "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	db = tkStore(t, root)
	if got := mutStr(t, db, `select instr(goal, ?) = 0 from sprint`, key); got != "1" {
		t.Fatal("the goal was not redacted, so this case checks nothing")
	}
	if out, errOut, code := rdRun(t, root, "task", "sprint", "close"); code != 0 {
		t.Errorf("redacted goal: exit %d, %q %q", code, out, errOut)
	}
}

// The start block's sprint line and the board take the sprint's end from its own review only: a review_task edited to
// another task says it cannot be read, never lends that task's time (task 162 (4), Codex 22/12).
func TestSprintEndComesOnlyFromItsOwnReview(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "add", "-text", "other", "-at", "2026-12-25T10:00:00Z")
	db := tkStore(t, root)
	var own bytes.Buffer
	sprintSection(db, &own)
	mustExec(t, db, `update sprint set review_task = (select max(id) from task)`)
	var edited bytes.Buffer
	sprintSection(db, &edited)
	d, err := boardRead(db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(own.String(), "cannot be read") || !strings.Contains(edited.String(), "until (its review cannot be read)") || d.SprintDue != "(its review cannot be read)" {
		t.Errorf("own %q, edited %q, board %q", own.String(), edited.String(), d.SprintDue)
	}
}

// A sprint whose own review has no time (task at took it) says so, never a blank "until" (Codex review).
func TestSprintEndOfAReviewWithNoTime(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = null where id = (select review_task from sprint)`)
	var out bytes.Buffer
	sprintSection(db, &out)
	d, err := boardRead(db)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "until (its review has no time)") || d.SprintDue != "(its review has no time)" {
		t.Errorf("start %q, board %q", out.String(), d.SprintDue)
	}
}
