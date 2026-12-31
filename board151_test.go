package main

import (
	"database/sql"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// alStores is one store opened twice, as the alarm and a task at in another process open it, with task 1 due.
func alStores(t *testing.T) (alarm, other *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.db")
	open := func() *sql.DB {
		db, err := openDB(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	alarm = open()
	rzExec(t, alarm, `insert into task(id, text, created_at, due, zone) values (1, 'call the bank', '2026-12-01', '2026-12-16T10:00:00Z', 'UTC+00:00')`) // alMove keeps this offset, so only the time changes
	return alarm, open()
}

// alMove runs task at 1 on the other connection, to the given time.
func alMove(t *testing.T, db *sql.DB, to time.Time) {
	t.Helper()
	if err := checkedTx(db, io.Discard, func(w io.Writer) error {
		return taskAt(db, []string{"at", "1", to.Format(time.RFC3339)}, newTask{due: to}, w)
	}); err != nil {
		t.Fatal(err)
	}
}

const alNewTime = `select coalesce(due, '-') || ' ' || coalesce(announced_at, '-') || ' ' || coalesce(fire_state, '-') || ' ' ||
	(select count(*) from task_named where task_id = 1) from task where id = 1`

// SPEC A2, T31: a task moved after the alarm read it due and before the alarm claims it is not fired at the old time;
// its new time stays unspent (Codex, task 151).
func TestAlarmSkipsATaskMovedBeforeItsClaim(t *testing.T) {
	alarm, other := alStores(t)
	now := "2026-12-16T10:01:00Z"
	due, err := toFire(alarm, now)
	if err != nil || len(due) != 1 {
		t.Fatalf("due %v %v", due, err)
	}
	alMove(t, other, time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	sent := 0
	to := &liveTarget{via: "fake", id: "s1", send: func(string) error { sent++; return nil }}
	if err := fire(alarm, now, due[0], to, ""); err != nil {
		t.Fatal(err)
	}
	if got := mutStr(t, alarm, alNewTime); sent != 0 || got != "2026-12-17T10:00:00Z - - 0" {
		t.Errorf("sent %d; the moved task is %q", sent, got)
	}
}

// SPEC A2, A7, T31: a delivery that ends after task at moved the task records nothing over the new time: no state and
// no "named in this session" (Codex, task 151).
func TestAlarmDeliveryEndingAfterAMoveLeavesTheNewTime(t *testing.T) {
	alarm, other := alStores(t)
	now := "2026-12-16T10:01:00Z"
	due, err := toFire(alarm, now)
	if err != nil || len(due) != 1 {
		t.Fatalf("due %v %v", due, err)
	}
	to := &liveTarget{via: "fake", id: "s1", send: func(string) error {
		alMove(t, other, time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
		return nil
	}}
	if err := fire(alarm, now, due[0], to, ""); err != nil {
		t.Fatal(err)
	}
	if got := mutStr(t, alarm, alNewTime); got != "2026-12-17T10:00:00Z - - 0" {
		t.Errorf("the moved task is %q", got)
	}
}

// SPEC A2, A7: a delivery whose naming row cannot be written still counts as delivered, as before task 151 (Codex).
func TestAlarmDeliveredStaysWhenNamingFails(t *testing.T) {
	alarm, _ := alStores(t)
	rzExec(t, alarm, `create trigger fail_named before insert on task_named begin select raise(abort, 'locked'); end`)
	now := "2026-12-16T10:01:00Z"
	due, err := toFire(alarm, now)
	if err != nil || len(due) != 1 {
		t.Fatalf("due %v %v", due, err)
	}
	to := &liveTarget{via: "fake", id: "s1", send: func(string) error { return nil }}
	// reported on stderr, not returned: the alarm goes on to its next task (task 153, review 7961b39693205807)
	var ferr error
	if said := smStderr(t, func() { ferr = fire(alarm, now, due[0], to, "") }); ferr != nil || !strings.Contains(said, "locked") {
		t.Fatalf("a failed naming ends the alarm's round (%v) or is not reported: %q", ferr, said)
	}
	if got := mutStr(t, alarm, `select count(*) from task_named`); got != "0" {
		t.Errorf("the refused naming was written")
	}
	if got := mutStr(t, alarm, `select fire_state from task where id = 1`); got != "delivered" {
		t.Errorf("fire_state %q", got)
	}
}
