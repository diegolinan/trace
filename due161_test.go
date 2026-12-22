package main

import (
	"strings"
	"testing"
)

// A due stored as a blob (a hand edit) still comes due: the prompt hook claims and says it, as the alarm reads it
// (task 161 item 1).
func TestBlobDueComesDue(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "blob due")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = cast('2026-01-01T00:00:00Z' as blob)`)
	if due, err := toFire(db, "2026-11-12T10:00:00Z"); err != nil || len(due) != 1 {
		t.Errorf("the alarm did not read the blob due: %+v %v", due, err)
	}
	lines, err := nameUntold(db, "s9")
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "blob due") {
		t.Errorf("the hook did not say the blob due: %q %v", lines, err)
	}
}

// A repeating task whose due is gone (a hand edit; task at refuses it) is not closed as done with the series ended in
// silence: done refuses, nothing changes (task 161 item 2).
func TestSeriesWithoutDueIsNotEndedSilently(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "weekly", "-at", "2026-12-01 10:00", "-every", "week")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = null where id = 1`)
	if _, _, code := rdRun(t, root, "task", "done", "1"); code == 0 {
		t.Error("done closed a series whose time is gone with no word")
	}
	if got := mutStr(t, db, `select closed_at is null from task where id = 1`); got != "1" {
		t.Error("the refused done closed the task")
	}
}

// A daily series due in 1700 gets its next time after now, not an overflowed one (task 161 item 3).
func TestSeriesFromLongAgoComesNext(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "daily", "-at", "2026-12-01 10:00", "-every", "day")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '1700-01-01T10:00:00Z' where id = 1`)
	if _, errs, code := rdRun(t, root, "task", "done", "1"); code != 0 {
		t.Fatalf("done: %s", errs)
	}
	next := mutStr(t, db, `select due from task where id = 2`)
	if next <= clockNow().UTC().Format("2006-01-02T15:04:05Z") || next > "2100" {
		t.Errorf("next due %q, want just after now", next)
	}
}

// A series whose next time would pass year 9999 is refused, not stored as a time no reader parses (Codex review
// ffce4a9e6).
func TestSeriesPastYear9999IsRefused(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "daily", "-at", "2026-12-01 10:00", "-every", "day")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '9999-12-31T10:00:00Z' where id = 1`)
	if _, _, code := rdRun(t, root, "task", "done", "1"); code == 0 {
		t.Error("done stored a next time past 9999")
	}
	if got := mutStr(t, db, `select count(*) from task`); got != "1" {
		t.Errorf("%s tasks after the refused done, want 1", got)
	}
}
