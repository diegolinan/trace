package main

import (
	"database/sql"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// SPEC T7: task start whose wait cannot be read refuses and starts nothing, instead of taking it as ready (Codex, task 155).
func TestTaskStartRefusedWhenItsWaitCannotBeRead(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "add", "-text", "y", "-needs", "the ok")
	db := tkStore(t, root)
	rzExec(t, db, `alter table task_condition rename column needs to gone`)
	err := taskStart(db, []string{"start", "5"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "nothing changed") {
		t.Errorf("started though what it waits on could not be read: %v", err)
	}
	if got := mutStr(t, db, `select started_at is null from task where id = 5`); got != "1" {
		t.Errorf("a refused start set started_at: %q", got)
	}
}

// SPEC T7, T31: the alarm, the board and the watcher's look for more say when what a task waits on, or whether any task
// waits, cannot be read, instead of none (Codex, task 155).
func TestReadinessReadersSayWhenTheyCannotRead(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "add", "-text", "y", "-at", "2026-11-12T09:00:00Z")
	db := tkStore(t, root)
	rzExec(t, db, `alter table task_condition rename column needs to gone`)
	// One task's unreadable wait neither drops the other due tasks nor stops the alarm: its reminder says so (Codex).
	if due, err := toFire(db, "2026-11-12T10:00:00Z"); err != nil || len(due) != 1 || !strings.Contains(due[0].waiting, "cannot be read") {
		t.Errorf("the alarm read a due task's wait as none, or dropped it: %+v %v", due, err)
	}
	if _, err := boardRead(db); err == nil {
		t.Errorf("the board read a task's wait as none")
	}
	// A malformed due row drops none of the healthy ones, and is itself a failed delivery the doctor shows (task 157).
	tkTrace(t, root, "task", "add", "-text", "z", "-at", "2026-11-12T09:30:00Z")
	rzExec(t, db, `update task set self = 2 where id = 6`)
	if due, err := toFire(db, "2026-11-12T10:00:00Z"); err != nil || len(due) != 1 || due[0].id != 5 {
		t.Errorf("a malformed due row dropped tasks: %+v %v", due, err)
	}
	if got := mutStr(t, db, `select fire_state from task where id = 6`); got != "failed" {
		t.Errorf("the malformed due row is %q, not a failed delivery", got)
	}
	rzExec(t, db, `alter table task rename column announced_at to gone`)
	if yes, err := waiting(db); err == nil {
		t.Errorf("the watcher read an unreadable store as %v, nothing waiting", yes)
	}
}

// SPEC T11, T18, T31: a lookup that fails is a read error that changes nothing, never "no sprint open", "not an open
// story", "no parent, no child" or "does not repeat" (Codex, task 155).
func TestLookupsRefuseWhenTheyCannotRead(t *testing.T) {
	cases := map[string]struct {
		sprint bool
		break_ string
		run    func(db *sql.DB) error
		same   string
	}{
		"sprint close": {true, `alter table sprint rename column review_task to gone`,
			func(db *sql.DB) error { return sprintClose(db, io.Discard) }, `select count(*) from sprint where closed_at is null`},
		"sprint open": {true, `alter table sprint rename column goal to gone`,
			func(db *sql.DB) error { return sprintOpen(db, []string{"2"}, newTask{text: "g", due: time.Now()}, io.Discard) }, `select count(*) from task`},
		"sprint stories": {false, `alter table task rename column level to gone`,
			func(db *sql.DB) error { return sprintNeeds(db, []string{"1"}, newTask{text: "g", due: time.Now()}) }, `select count(*) from sprint`},
		"task level": {false, `alter table task rename column parent_id to gone`,
			func(db *sql.DB) error { return setLevel(db, []string{"level", "4", "story"}, io.Discard) }, `select coalesce(level, '-') from task where id = 4`},
		"task at": {false, `alter table task rename column every to gone`,
			func(db *sql.DB) error { return taskAt(db, []string{"at", "4", ""}, newTask{}, io.Discard) }, `select coalesce(due, '-') from task where id = 4`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := spRoot(t)
			tkTrace(t, root, "task", "at", "4", "2026-12-20T09:00:00Z")
			if c.sprint {
				tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
			}
			db := tkStore(t, root)
			before := mutStr(t, db, c.same)
			rzExec(t, db, c.break_)
			if err := c.run(db); err == nil || !strings.Contains(err.Error(), "cannot be read") {
				t.Errorf("a failed lookup was read as an answer: %v", err)
			}
			if got := mutStr(t, db, c.same); got != before {
				t.Errorf("a refused command changed the store: %q, was %q", got, before)
			}
		})
	}
}

// SPEC T18: the start block says when the open sprint cannot be read, instead of leaving the sprint out (Codex).
func TestSprintSectionSaysWhenTheSprintCannotBeRead(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	db := tkStore(t, root)
	rzExec(t, db, `alter table sprint rename column review_task to gone`)
	var b strings.Builder
	sprintSection(db, &b)
	if !strings.Contains(b.String(), "cannot be read") {
		t.Errorf("start block: %q", b.String())
	}
	if _, err := boardRead(db); err == nil {
		t.Errorf("the board read an unreadable sprint as none")
	}
}

// SPEC T7: a blocked task is told so without the write lock, so a writer holding it does not turn "not ready" into a
// store error (Codex review of task 155).
func TestTaskStartBlockedNeedsNoWriteLock(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "add", "-text", "y", "-needs", "the ok")
	db, other := tkStore(t, root), tkStore(t, root)
	if _, err := other.Exec("begin immediate"); err != nil {
		t.Fatal(err)
	}
	defer other.Exec("rollback")
	var code exitCodeError
	if err := taskStart(db, []string{"start", "5"}, io.Discard); !errors.As(err, &code) || code.code != 3 {
		t.Errorf("a blocked start under another writer: %v", err)
	}
}
