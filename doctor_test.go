package main

import (
	"errors"
	"strings"
	"testing"
)

// SPEC T35: trace doctor names each stored time TRACE did not write and each negative task id, by task, column and row,
// never the value, and exits 3; a sound store exits 0, legitimate NULLs are not findings (task 204, Codex 22/12).
func TestDoctorNamesWhatTraceDidNotWrite(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	for _, x := range []string{"one", "two", "three", "four", "five", "six"} {
		tkTrace(t, root, "task", "add", "-text", x)
	}
	tkTrace(t, root, "task", "then", "2", "it works")
	tkTrace(t, root, "task", "note", "3", "a note")
	tkTrace(t, root, "task", "link", "4", "5")
	tkTrace(t, root, "task", "link", "4", "5", "blocks") // a second row for the same pair
	if out, errOut, code := rdRun(t, root, "doctor"); code != 0 || !strings.Contains(out, "no findings") {
		t.Fatalf("a sound store: exit %d, %q %q", code, out, errOut) // task six has no due, closed_at...: NULLs are fine
	}
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-12-22T10:00:00-03:00' where id = 1`)
	mustExec(t, db, `update task set closed_at = '' where id = 2`)
	mustExec(t, db, `update task_condition set met_at = x'32303236' where task_id = 2`)
	mustExec(t, db, `update task_note set added_at = '2026-02-31T10:00:00Z'`)
	mustExec(t, db, `update task_link set created_at = '2026'`)
	mustExec(t, db, `update task set id = -6 where id = 6`)
	out, errOut, code := rdRun(t, root, "doctor")
	if code != 3 {
		t.Errorf("exit %d, %q", code, errOut)
	}
	if strings.Count(out, "link 4-5 (row ") != 2 || strings.Count(out, "link 4-5 (row 1)") != 1 {
		t.Errorf("the two link rows are not told apart:\n%s", out)
	}
	for _, want := range []string{"task 1: due", "task 2: closed_at", "task 2, condition 1: met_at", "task 3, note ", "task -6: its id is negative", "7 findings"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, value := range []string{"-03:00", "02-31", "2026\n", "32303236"} {
		if strings.Contains(out, value) {
			t.Errorf("a stored value %q is shown:\n%s", value, out)
		}
	}
}

// doctor stops on a write that fails, so no exit 3 stands for findings the user never got (Codex review).
func TestDoctorStopsOnAFailedWrite(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026'`)
	if _, err := doctor(db, failingWriter{}); err == nil {
		t.Error("a report that could not be written ended without error")
	}
}

// Two conditions of one task whose numbers are no integer (a hand edit) are told apart by their row (Codex review).
func TestDoctorTellsUnreadableConditionsApart(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	tkTrace(t, root, "task", "then", "1", "first")
	tkTrace(t, root, "task", "then", "1", "second")
	db := tkStore(t, root)
	mustExec(t, db, `update task_condition set n = case n when 1 then 'a' else 'b' end, met_at = ''`)
	var out strings.Builder
	if _, err := doctor(db, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || lines[0] == lines[1] || !strings.Contains(lines[0], "condition ? (row ") {
		t.Errorf("doctor:\n%s", out.String())
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

// -at refuses a time whose UTC instant passes the year 9999, which TRACE would store as a time no reader parses and
// doctor would then report (Codex release review of 204).
func TestAtPastYear9999InUTCIsRefused(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "near") // a store, for doctor to read
	for _, at := range []string{"9999-12-31T23:30:00-01:00", "0000-01-01T00:30:00+01:00"} {
		if _, errOut, code := rdRun(t, root, "task", "add", "-text", "far", "-at", at); code == 0 || !strings.Contains(errOut, "nothing stored") {
			t.Errorf("-at %s: exit %d, %q", at, code, errOut)
		}
	}
	if out, _, code := rdRun(t, root, "doctor"); code != 0 {
		t.Errorf("doctor after the refusal: exit %d\n%s", code, out)
	}
	// Go's zero time would be stored as no time: task at must not clear a task's time with it (Codex)
	tkTrace(t, root, "task", "at", "1", "2026-12-25T10:00:00Z")
	for _, zero := range []string{"0001-01-01T00:00:00Z", "0001-01-01T00:00:00.5Z"} { // a fraction is dropped when stored
		if _, errOut, code := rdRun(t, root, "task", "at", "1", zero); code == 0 || !strings.Contains(errOut, "is the zero time") {
			t.Errorf("task at %s: exit %d, %q", zero, code, errOut)
		}
	}
	if got := mutStr(t, tkStore(t, root), `select coalesce(due, 'none') from task where id = 1`); got != "2026-12-25T10:00:00Z" {
		t.Errorf("the time is now %s", got)
	}
}
