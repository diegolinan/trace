package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const mark153, old153 = "trace-alarm:1:0123456789abcdef", "trace-alarm:1:fedcba9876543210"

// fired153 makes task 1 fired into session s with state st and the marker mark153.
func fired153(t *testing.T, root, st, s string) {
	t.Helper()
	tkTrace(t, root, "task", "add", "-text", "call the bank")
	mustExec(t, tkStore(t, root), `update task set due = '2026-01-01T00:00:00Z', announced_at = '2026-01-01T00:00:00Z', fire_state = ?,
		fire_session = ?, marker = ? where id = 1`, st, s, mark153)
}

// Task 153 (SPEC A8): task told takes the marker of the delivery it answers; a bare told, or one with an older
// marker (a reminder from before a task at), does not mark the task told at its new time. The alarm's message and the
// Stop hook's hold name the command with the current marker.
func TestToldTakesTheCurrentMarker(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	fired153(t, root, "delivered", "s1")
	db := tkStore(t, root)
	for _, args := range [][]string{{"task", "told", "1"}, {"task", "told", "1", old153}} {
		if _, _, code := rdRun(t, root, args...); code == 0 {
			t.Errorf("%v marked the task told", args)
		}
	}
	if got := mutStr(t, db, `select told_at is null from task where id = 1`); got != "1" {
		t.Fatalf("a told without the current marker marked the task")
	}
	if r := stopReason(filepath153(root), "s1"); !strings.Contains(r, "task told 1 "+mark153) {
		t.Errorf("the Stop hold does not name told with the marker:\n%s", r)
	}
	msg := alarmMessage(dueTask{id: 1, text: "call the bank", due: "2026-01-01T00:00:00Z"}, mark153, 0)
	if !strings.Contains(msg, "task told 1 "+mark153) {
		t.Errorf("the alarm message does not name told with the marker:\n%s", msg)
	}
	tkTrace(t, root, "task", "told", "1", mark153)
	if got := mutStr(t, db, `select told_at is not null from task where id = 1`); got != "1" {
		t.Errorf("told with the current marker did not mark the task")
	}
}

// Task 153 (SPEC A7): the session the alarm is sending a task to, or sent it to without naming it yet, does not get it
// again from its prompt hook; another session still does; a failed delivery comes back in the target.
func TestTargetSessionSeesTheReminderOnce(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	fired153(t, root, "delivering", "s1")
	alarmAt(t, "2026-01-01T00:01:00Z") // a minute after the claim
	db := tkStore(t, root)
	for _, st := range []string{"delivering", "delivered"} {
		mustExec(t, db, `update task set fire_state = ? where id = 1`, st)
		if lines, err := nameUntold(db, "s1"); err != nil || len(lines) != 0 {
			t.Errorf("%s to s1: s1's prompt hook says it again: %q %v", st, lines, err)
		}
	}
	// a claim still delivering after sendWait was left by an alarm that died: the target names it (review 7961b39693205807)
	mustExec(t, db, `update task set fire_state = 'delivering' where id = 1`)
	alarmAt(t, "2026-01-01T00:06:00Z")
	if lines, err := nameUntold(db, "s1"); err != nil || len(lines) != 1 {
		t.Errorf("a claim left delivering for 6 minutes is still hidden from s1: %q %v", lines, err)
	}
	mustExec(t, db, `delete from task_named`)
	mustExec(t, db, `update task set fire_state = 'failed', fire_reason = 'crashed' where id = 1`)
	if lines, err := nameUntold(db, "s1"); err != nil || len(lines) != 1 || !strings.Contains(lines[0], "task told 1 "+mark153) {
		t.Errorf("after a failed delivery s1 does not get it, with the told command its marker makes: %q %v", lines, err)
	}
	mustExec(t, db, `update task set fire_state = 'delivering' where id = 1`)
	if lines, err := nameUntold(db, "s2"); err != nil || len(lines) != 1 {
		t.Errorf("another session does not get it: %q %v", lines, err)
	}
}

// Task 153: a failure on the first due task (its naming refused) does not stop the round, nor the alarm: it is
// reported, the task stays delivered, and the second is still delivered and named (review 7961b39693205807).
func TestFailureOnOneDueTaskDoesNotStopTheNext(t *testing.T) {
	got := map[string][]string{}
	acme := atFolder("acme")
	atPrograms(t, deliverer{name: "fa", live: atLive(atSession("fa", "s1", acme, false, 100, got, nil))})
	alarmAt(t, "2026-11-12T10:00:00Z")
	db, _ := alarmStore(t)
	for _, text := range []string{"first", "second"} {
		rzExec(t, db, `insert into task(text, created_at, due) values (?, '2026-11-11T00:00:00Z', ?)`, text, time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC).Format(time.RFC3339))
	}
	rzExec(t, db, "create trigger refuse before insert on task_named when new.task_id = 1 begin select raise(abort, 'refused'); end")
	if err := fireDue(db); err != nil {
		t.Errorf("a refused naming ends the alarm: %v", err)
	}
	if got := mutStr(t, db, `select fire_state from task where id = 1`); got != "delivered" {
		t.Errorf("the first task is %s, want delivered", got)
	}
	if len(got["s1"]) != 2 {
		t.Errorf("the round stopped after the first task: %d sent", len(got["s1"]))
	}
	if n := mutStr(t, db, `select count(*) from task_named where task_id = 2`); n != "1" {
		t.Errorf("the second task was not named")
	}
}

func filepath153(root string) string { return filepath.Join(root, "trace", "trace.db") }

// Advise trace-153b: a prompt hook that died after committing its claim, before saying it, leaves no naming; that
// session's later prompts skip it, and its Stop hold names it with the marked told command.
func TestDeadPromptClaimIsLeftToTheStopHold(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	fired153(t, root, "delivered", "s1")
	db := tkStore(t, root)
	if lines, err := nameUntold(db, "s1"); err != nil || len(lines) != 0 {
		t.Errorf("a later prompt says it: %q %v", lines, err)
	}
	if r := stopReason(filepath153(root), "s1"); !strings.Contains(r, "call the bank") || !strings.Contains(r, "task told 1 "+mark153) {
		t.Errorf("the Stop hold does not name it:\n%s", r)
	}
}

// Review 94cec4fdb4a052d7: a marker a hand edit spoiled makes the reminder name the bare told, which works.
func TestBareToldForASpoiledMarker(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	fired153(t, root, "failed", "s1")
	db := tkStore(t, root)
	mustExec(t, db, `update task set marker = 'secret-marker' where id = 1`)
	lines, err := nameUntold(db, "s2")
	if err != nil || len(lines) != 1 || !strings.Contains(lines[0], "task told 1`") {
		t.Fatalf("the reminder: %q %v", lines, err)
	}
	tkTrace(t, root, "task", "told", "1")
	if got := mutStr(t, db, `select told_at is not null from task where id = 1`); got != "1" {
		t.Errorf("the bare told the reminder named did not mark the task")
	}
}

// Review abc82adbf0bdab75: a TRACE marker stored as a blob is read as the reminder reads it: the bare told is refused.
func TestBareToldRefusedForABlobMarker(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	fired153(t, root, "delivered", "s1")
	db := tkStore(t, root)
	mustExec(t, db, `update task set marker = cast(? as blob) where id = 1`, mark153)
	if _, _, code := rdRun(t, root, "task", "told", "1"); code == 0 {
		t.Errorf("a bare told marked a task whose reminder names its marker")
	}
	tkTrace(t, root, "task", "told", "1", mark153)
}

// Review ed8c2a25fa7764fb: a task fired into this session with no state recorded (NULL) is still named there.
func TestNullFireStateIsStillNamed(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	fired153(t, root, "delivered", "s1")
	db := tkStore(t, root)
	mustExec(t, db, `update task set fire_state = null where id = 1`)
	if lines, err := nameUntold(db, "s1"); err != nil || len(lines) != 1 {
		t.Errorf("a NULL fire state hid the task from its session: %q %v", lines, err)
	}
}

// Review 6d74d8dd6f59f36a: a Stop hold between a reminder and its told keeps a valid blob marker's value, so the told
// the reminder named still lands.
func TestStopHoldKeepsABlobMarkersValue(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	fired153(t, root, "delivered", "s1")
	db := tkStore(t, root)
	mustExec(t, db, `update task set marker = cast(? as blob) where id = 1`, mark153)
	if r := stopReason(filepath153(root), "s1"); !strings.Contains(r, mark153) {
		t.Fatalf("the hold:\n%s", r)
	}
	tkTrace(t, root, "task", "told", "1", mark153)
}
