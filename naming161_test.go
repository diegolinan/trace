package main

import (
	"database/sql"
	"strings"
	"testing"
)

// A task at in another process between the hook's read and its naming clears the delivery for the new time; the hook
// does not name the task in its session then, so the new time is still said there (task 161 item 10, as T31 for the
// alarm).
func TestNamingSkipsATaskMovedMeanwhile(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z'`)
	old := beforeNaming
	beforeNaming = func(d *sql.DB) {
		mustExec(t, d, `update task set due = '2099-01-01T00:00:00Z', announced_at = null, told_at = null, fire_state = null,
			fire_session = null, marker = null where id = 1`)
	}
	t.Cleanup(func() { beforeNaming = old })
	lines, err := nameUntold(db, "s9")
	if err != nil {
		t.Fatal(err)
	}
	if got := mutStr(t, db, `select count(*) from task_named where task_id = 1`); got != "0" {
		t.Errorf("the old delivery named the moved task in the session")
	}
	if len(lines) != 0 { // a task told on it would take the new delivery (Codex review 12bba1e71)
		t.Errorf("the old reminder was still said: %q", lines)
	}
}

// The hook claims, reads and marks an unreadable claim failed in one transaction: a refused mark is said and undoes
// the claim, so the next prompt claims and marks it again, never leaving it delivered with no word (task 161 item 9).
func TestRefusedFailureMarkUndoesTheClaim(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z', self = 2`) // self = 2 cannot be read as a bool
	mustExec(t, db, "create trigger refuse before update of fire_reason on task begin select raise(abort, 'refused'); end")
	if _, err := nameUntold(db, "s9"); err == nil {
		t.Error("a refused failure mark said nothing")
	}
	if got := mutStr(t, db, `select coalesce(fire_state, 'none') || ' ' || (announced_at is null) from task where id = 1`); got != "none 1" {
		t.Errorf("after a refused mark the task is %q, want unclaimed", got)
	}
	mustExec(t, db, "drop trigger refuse")
	if _, err := nameUntold(db, "s9"); err != nil {
		t.Fatal(err)
	}
	if got := mutStr(t, db, `select fire_state from task where id = 1`); got != "failed" {
		t.Errorf("the next prompt left it %q, want failed", got)
	}
}

// task at clears a delivery and its namings in one transaction (writeTx's begin immediate): a hook between the two
// would claim the new time and skip it as named. A refused step changes nothing, the time included (it passed before
// this test: it pins that, Codex review b88a42bb7).
func TestTaskAtIsOneWrite(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one", "-at", "2026-01-01 10:00")
	db := tkStore(t, root)
	due := mutStr(t, db, `select due from task where id = 1`)
	mustExec(t, db, "create trigger refuse before delete on task_named begin select raise(abort, 'refused'); end")
	mustExec(t, db, `insert into task_named(task_id, session_id) values (1, 's9')`)
	if _, _, code := rdRun(t, root, "task", "at", "1", "2026-02-01 10:00"); code == 0 {
		t.Error("a refused naming delete said nothing")
	}
	if got := mutStr(t, db, `select due from task where id = 1`); got != due {
		t.Errorf("the refused task at still moved the time to %s", got)
	}
}

// An unreadable claim whose failure mark lands on no row (a trigger that ignores it) is not committed as delivered.
func TestIgnoredFailureMarkUndoesTheClaim(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z', self = 2`)
	mustExec(t, db, "create trigger ignore before update of fire_reason on task begin select raise(ignore); end")
	if _, err := nameUntold(db, "s9"); err == nil {
		t.Error("an ignored failure mark said nothing")
	}
	if got := mutStr(t, db, `select coalesce(fire_state, 'none') from task where id = 1`); got != "none" {
		t.Errorf("after an ignored mark the task is %q, want unclaimed", got)
	}
}

// Between the hook's read and its naming, another process closes one task, acknowledges another (task told) and moves
// a malformed one: none of them is said (Codex review 24cb3f679).
func TestHookSaysNothingChangedMeanwhile(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	for _, x := range []string{"closed", "told", "malformed"} {
		tkTrace(t, root, "task", "add", "-text", x)
	}
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z'`)
	mustExec(t, db, `update task set self = 2 where id = 3`)
	old := beforeNaming
	beforeNaming = func(d *sql.DB) {
		mustExec(t, d, `update task set closed_at = '2026-01-01T00:00:00Z', closed_how = 'done' where id = 1`)
		mustExec(t, d, `update task set told_at = '2026-01-01T00:00:00Z' where id = 2`)
		mustExec(t, d, `update task set due = '2099-01-01T00:00:00Z', announced_at = null, fire_state = null, marker = null where id = 3`)
	}
	t.Cleanup(func() { beforeNaming = old })
	lines, err := nameUntold(db, "s9")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 0 {
		t.Errorf("said what changed meanwhile: %q", lines)
	}
}

// A refused naming still says every readable reminder it read: unnamed, they come again on the next prompt, never lost
// (as before task 161; Codex review 24cb3f679).
func TestRefusedNamingStillSays(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	tkTrace(t, root, "task", "add", "-text", "two")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z'`)
	mustExec(t, db, "create trigger refuse before insert on task_named begin select raise(abort, 'refused'); end")
	lines, err := nameUntold(db, "s9")
	if err == nil || len(lines) != 2 {
		t.Errorf("a refused naming gave %q, %v; want both reminders and the error", lines, err)
	}
}

// A store error on the unreadable notice's recheck is returned, with the notice said, never dropped in silence
// (Codex review 59fdfad39).
func TestRecheckErrorIsSaid(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z', self = 2`)
	old := beforeNaming
	beforeNaming = func(d *sql.DB) { mustExec(t, d, `alter table task rename to task_gone`) }
	t.Cleanup(func() { beforeNaming = old })
	lines, err := nameUntold(db, "s9")
	if err == nil || len(lines) != 1 {
		t.Errorf("a failed recheck gave %q, %v; want the notice and the error", lines, err)
	}
}

// A delivery whose announced_at or marker is stored as a blob (a hand edit) is still said and named: the guard
// compares them as text, or the reminder would be skipped on every prompt (Codex publish review).
func TestBlobDeliveryIsStillSaid(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "blob delivery")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z', announced_at = cast('2026-01-01T00:00:00Z' as blob),
		fire_state = 'delivered', marker = cast('m1' as blob)`)
	lines, err := nameUntold(db, "s9")
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "blob delivery") {
		t.Errorf("the blob delivery: %q %v", lines, err)
	}
}

// task at whose clearing of old namings a trigger ignores fails and changes nothing, rather than keep a naming that
// would hide the new time (Codex publish review).
func TestTaskAtIgnoredNamingDeleteChangesNothing(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one", "-at", "2026-01-01 10:00")
	db := tkStore(t, root)
	due := mutStr(t, db, `select due from task where id = 1`)
	mustExec(t, db, "create trigger keep before delete on task_named begin select raise(ignore); end")
	mustExec(t, db, `insert into task_named(task_id, session_id) values (1, 's9')`)
	if _, _, code := rdRun(t, root, "task", "at", "1", "2026-02-01 10:00"); code == 0 {
		t.Error("an ignored naming delete said nothing")
	}
	if got := mutStr(t, db, `select due from task where id = 1`); got != due {
		t.Errorf("the time moved to %s", got)
	}
}
