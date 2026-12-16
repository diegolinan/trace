package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// SPEC T18 and T9: task sprint close closes the review as done only as task done would: not while a criterion of the
// review is unmet or a task under it is open (Codex, task 144).
func TestSprintCloseChecksTheReview(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "done", "1")
	tkTrace(t, root, "task", "then", "5", "the demo is recorded")
	if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, "nothing changed") {
		t.Errorf("close with the review's criterion unmet: exit %d, %q", code, errOut)
	}
	tkTrace(t, root, "task", "met", "5", "1")
	tkTrace(t, root, "task", "add", "-text", "a step of the review", "-under", "5")
	if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, "nothing changed") {
		t.Errorf("close with a task under the review open: exit %d, %q", code, errOut)
	}
	db := tkStore(t, root)
	if got := mutStr(t, db, `select (select count(*) from sprint where closed_at is null) || ':' || (select closed_at is null from task where id = 5)`); got != "1:1" {
		t.Errorf("a refused close changed the sprint or its review: %q", got)
	}
	tkTrace(t, root, "task", "drop", "6")
	if out := tkTrace(t, root, "task", "sprint", "close"); !strings.Contains(out, "sprint 1 closed") {
		t.Errorf("close once the review is clear: %q", out)
	}
	if got := mutStr(t, db, `select closed_event is not null from task where id = 5`); got != "1" {
		t.Errorf("the review's close is tied to no message of the user: %q", got)
	}
	// a review dropped with a criterion unmet does not hold the sprint open
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-11T18:00:00Z", "-text", "next", "2")
	tkTrace(t, root, "task", "then", "7", "the demo is recorded")
	tkTrace(t, root, "task", "drop", "7")
	tkTrace(t, root, "task", "sprint", "out", "2")
	if out, errOut, code := rdRun(t, root, "task", "sprint", "close"); code != 0 {
		t.Errorf("close with the review dropped: exit %d, %q %q", code, out, errOut)
	}
	// a sprint whose review row is missing is not closed as if it were fine
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-18T18:00:00Z", "-text", "third", "2")
	tkTrace(t, root, "task", "sprint", "out", "2")
	rzExec(t, db, `delete from task where id = (select review_task from sprint where closed_at is null)`)
	if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, "nothing changed") {
		t.Errorf("close with the review missing: exit %d, %q", code, errOut)
	}
}

// SPEC T18: sprint open counts the stories it stored, so an id given twice is one story (Codex, task 144).
func TestSprintOpenCountsEachStoryOnce(t *testing.T) {
	root := spRoot(t)
	if out := tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1", "1", "01"); !strings.Contains(out, "sprint 1 open: 1 stories") {
		t.Errorf("sprint open prints %q", out)
	}
}

// SPEC T5: -after and -needs are numbered in the order given, mixed; -then ones come after them (T8) (Codex, task 144).
func TestConditionsNumberedInTheOrderGiven(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "add", "-text", "x", "-needs", "Ana says yes", "-then", "it is sent", "-after", "1", "-needs", "the draft")
	got := mutStr(t, tkStore(t, root), `select group_concat(n || '=' || coalesce(after_id, needs, done_when), ';') from (select * from task_condition where task_id = 5 order by n)`)
	if got != "1=Ana says yes;2=1;3=the draft;4=it is sent" {
		t.Errorf("conditions %q", got)
	}
}

// SPEC T5: a condition -after a task an older build closed as done without meeting it is met once, at that close
// (Codex, task 144).
func TestOldUnmetAfterConditionsAreMet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`insert into task(id, text, created_at, closed_at, closed_how) values (1, 'review', '2026-12-01', '2026-12-04T18:00:00Z', 'done')`,
		`insert into task(id, text, created_at, closed_at, closed_how) values (2, 'dropped', '2026-12-01', '2026-12-04T18:00:00Z', 'drop')`,
		`insert into task(id, text, created_at) values (3, 'waits', '2026-12-02')`,
		`insert into task_condition(task_id, n, after_id) values (3, 1, 1), (3, 2, 2)`,
		`pragma user_version = 5`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	if db, err = openDB(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := mutStr(t, db, `select group_concat(n || '=' || coalesce(met_at, '-'), ';') from (select * from task_condition order by n)`); got != "1=2026-12-04T18:00:00Z;2=-" {
		t.Errorf("conditions after the upgrade %q", got)
	}
}

// SPEC T31 and T32a: task at stores nothing when a later step of it fails (Codex, task 144).
func TestTaskAtFailingHalfWayStoresNothing(t *testing.T) {
	root := spRoot(t)
	db := tkStore(t, root)
	rzExec(t, db, `insert into task_named(task_id, session_id) values (4, 's1')`)
	rzExec(t, db, `create trigger fail_named before delete on task_named begin select raise(abort, 'locked'); end`)
	before := mutStr(t, db, `select coalesce(due, '-') from task where id = 4`)
	if _, _, code := rdRun(t, root, "task", "at", "4", "2026-12-20T10:00:00Z"); code == 0 {
		t.Fatal("task at went through a failing step")
	}
	if got := mutStr(t, db, `select coalesce(due, '-') from task where id = 4`); got != before {
		t.Errorf("task at stored its time though it failed: %q, was %q", got, before)
	}
}
