package main

import (
	"strings"
	"testing"
)

// SPEC T11a (Diego, 2026-12-19, #133): once a board has an open epic, every new task goes under an epic, story or
// task; one without -under is refused, naming the open epics to put it under. An epic, a reminder with -at and a
// board with no open epic are as before.
func TestBoardWithEpicsNeedsAParent(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá todo esto")))
	tkTrace(t, root, "task", "add", "-text", "loose before any epic") // 1: no epic yet, as before
	tkTrace(t, root, "task", "add", "-text", "TRACE speed", "-level", "epic")
	_, errOut, code := rdRun(t, root, "task", "add", "-text", "faster hooks")
	if code == 0 || !strings.Contains(errOut, `task 2 (epic): "TRACE speed"`) || !strings.Contains(errOut, "-under") || !strings.Contains(errOut, "nothing stored") {
		t.Errorf("a loose task on a board with an epic: %d %q", code, errOut)
	}
	for _, args := range [][]string{
		{"-text", "faster hooks", "-under", "2"},              // under the epic
		{"-text", "Cora speed", "-level", "epic"},             // a new epic
		{"-text", "call the bank", "-at", "2027-01-05 10:00"}, // a reminder
	} {
		if out := tkTrace(t, root, append([]string{"task", "add"}, args...)...); !strings.Contains(out, "added") {
			t.Errorf("%v: %q", args, out)
		}
	}
	if _, errOut, code := rdRun(t, root, "task", "under", "3", "none"); code == 0 || !strings.Contains(errOut, "nothing changed") {
		t.Errorf("taking a task out to stand loose: %d %q", code, errOut)
	}
	if n := mutStr(t, tkStore(t, root), "select count(*) from task"); n != "5" {
		t.Errorf("%s tasks, want 5 (the refused one not stored)", n)
	}
	// a story moved under another story becomes a task in the same step, never loose on the way; one that cannot
	// (its points, or tasks under it) is refused and stays where it was
	tkTrace(t, root, "task", "add", "-text", "the header", "-level", "story", "-under", "4") // 6
	tkTrace(t, root, "task", "add", "-text", "sized", "-level", "story", "-under", "4", "-points", "3")
	if out := tkTrace(t, root, "task", "under", "6", "3"); !strings.Contains(out, "task 6: under task 3, now a task") {
		t.Errorf("a story moved under a story: %q", out)
	}
	if _, errOut, code := rdRun(t, root, "task", "under", "7", "3"); code == 0 || !strings.Contains(errOut, "nothing changed") {
		t.Errorf("a story with points moved under a story: %d %q", code, errOut)
	}
	tkTrace(t, root, "task", "start", "6") // a task in progress, moved up under an epic, would be an unrefined story in progress
	if _, errOut, code := rdRun(t, root, "task", "under", "6", "4"); code == 0 || !strings.Contains(errOut, "refine it") {
		t.Errorf("a task in progress became a story: %d %q", code, errOut)
	}
	// an epic made a story would stand loose beside the other epics (Codex review 0e3595b3)
	tkTrace(t, root, "task", "add", "-text", "empty epic", "-level", "epic") // 8
	if _, errOut, code := rdRun(t, root, "task", "level", "8", "story"); code == 0 || !strings.Contains(errOut, "nothing changed") || strings.Contains(errOut, "task 8 (epic)") {
		t.Errorf("an epic made a loose story: %d %q", code, errOut)
	}
	if got := mutStr(t, tkStore(t, root), "select group_concat(level || ':' || parent_id, ' ') from task where id in (6, 7)"); got != "task:3 story:4" {
		t.Errorf("tasks 6, 7 are %s, want task:3 story:4", got)
	}
}

// T11a (Codex review 5f8ee085): a loose reminder cannot lose its time on a board with epics: it would stand loose.
func TestLooseReminderKeepsItsTime(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "Board", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "call the bank", "-at", "2027-01-05 10:00")
	if _, errOut, code := rdRun(t, root, "task", "at", "2", ""); code == 0 || !strings.Contains(errOut, "put it under one first") {
		t.Errorf("a loose reminder lost its time: %d %q", code, errOut)
	}
	tkTrace(t, root, "task", "add", "-text", "story", "-under", "1")
	tkTrace(t, root, "task", "under", "2", "3")
	tkTrace(t, root, "task", "at", "2", "") // under a story: fine
}
