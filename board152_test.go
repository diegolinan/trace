package main

import (
	"database/sql"
	"io"
	"strings"
	"testing"
	"time"
)

// SPEC T9, T12, T18: a close whose check cannot read the store is refused, not taken as nothing open (Codex, task 152).
func TestCloseRefusedWhenItsCheckCannotRead(t *testing.T) {
	// The column is renamed on the open store and the close called in process: opening the store again adds it back.
	cases := map[string]struct {
		setup  []string
		break_ string
		close  func(db *sql.DB) error
		open   string
	}{
		"task done, criteria": {[]string{"task then 4 x"}, `alter table task_condition rename column done_when to gone`,
			func(db *sql.DB) error { return taskClose(db, []string{"done", "4"}, false, io.Discard) }, `select closed_at is null from task where id = 4`},
		"task drop, children": {[]string{"task add -text y -under 4"}, `alter table task rename column parent_id to gone`,
			func(db *sql.DB) error { return taskClose(db, []string{"drop", "4"}, false, io.Discard) }, `select closed_at is null from task where id = 4`},
		"sprint close, stories": {[]string{"task sprint -at 2026-12-04T18:00:00Z -text goal 1"}, `alter table task rename column sprint_id to gone`,
			func(db *sql.DB) error { return sprintClose(db, io.Discard) }, `select count(*) from sprint where closed_at is null`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := spRoot(t)
			for _, s := range c.setup {
				tkTrace(t, root, strings.Fields(s)...)
			}
			db := tkStore(t, root)
			rzExec(t, db, c.break_)
			if err := c.close(db); err == nil || !strings.Contains(err.Error(), "nothing changed") {
				t.Errorf("closed though its check could not read the store: %v", err)
			}
			if got := mutStr(t, db, c.open); got != "1" {
				t.Errorf("a refused close changed the store: %q", got)
			}
		})
	}
}

// SPEC T9, T18: a read a close does not need does not hold it: task drop reads no criteria, and sprint close reads
// nothing of a review already closed (Codex review of task 152).
func TestCloseReadsOnlyWhatItChecks(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	tkTrace(t, root, "task", "drop", "5")
	db := tkStore(t, root)
	rzExec(t, db, `alter table task_condition rename column done_when to gone`)
	if err := taskClose(db, []string{"drop", "4"}, false, io.Discard); err != nil {
		t.Errorf("task drop read the criteria: %v", err)
	}
	if err := sprintClose(db, io.Discard); err != nil {
		t.Errorf("sprint close read the dropped review: %v", err)
	}
}

// SPEC A5, A8: a close names the user's message that closed it only when exactly one program says which session runs
// it; with neither or both it guesses no session (Codex, task 152).
func TestCloseTiedToNoGuessedSession(t *testing.T) {
	now := time.Now().UTC()
	at := func(s int) string { return now.Add(time.Duration(s) * time.Second).Format("2006-01-02T15:04:05.000Z") }
	root := tkRoot(t, mutLines(mutUser("u1", 0, "cerrá la 4", "timestamp", at(-30))))
	call := mutAssistant("a2", 0, "m", mutObj{"type": "tool_use", "id": "t2", "name": "Bash", "input": mutObj{"command": "trace task add -text z"}})
	call["timestamp"] = at(-10)
	tkWrite(t, root, "s2.jsonl", mutLines(mutUser("u2", 0, "otra cosa", "timestamp", at(-20)), call))
	tkWrite(t, root, ".jsonl", mutLines(mutUser("u3", 0, "sin nombre", "timestamp", at(-5)))) // a session with an empty id
	for _, s := range []string{"task add -text a", "task add -text b", "task add -text c", "task add -text d"} {
		tkTrace(t, root, strings.Fields(s)...)
	}
	db := tkStore(t, root)
	for name, env := range map[string]map[string]string{
		"neither": {"CLAUDE_CODE_SESSION_ID": "", "CODEX_THREAD_ID": ""},
		"both":    {"CLAUDE_CODE_SESSION_ID": "s1", "CODEX_THREAD_ID": "s2"},
	} {
		rzExec(t, db, `update task set closed_at = null, closed_how = null, closed_event = null where id = 4`)
		if _, errOut, code := runTrace(t, root, "", env, "task", "done", "4"); code != 0 {
			t.Fatalf("%s: task done exit %d %q", name, code, errOut)
		}
		if got := mutStr(t, db, `select closed_event from task where id = 4`); got != "<null>" {
			t.Errorf("%s: the close is tied to a guessed session's message %q", name, got)
		}
	}
	rzExec(t, db, `update task set closed_at = null, closed_how = null, closed_event = null where id = 4`)
	tkTrace(t, root, "task", "done", "4")
	if got := mutStr(t, db, `select e.session_id from task t join event e on e.id = t.closed_event where t.id = 4`); got != "s1" {
		t.Errorf("with one session given, the close is tied to %q", got)
	}
}

// SPEC T18: the start block says when a sprint's stories cannot be read, instead of none done and none left (Codex).
func TestSprintSectionSaysWhenItCannotRead(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	db := tkStore(t, root)
	rzExec(t, db, `alter table task rename column sprint_id to gone`)
	var b strings.Builder
	sprintSection(db, &b)
	if !strings.Contains(b.String(), "cannot be read") || strings.Contains(b.String(), "0 of 0") {
		t.Errorf("start block: %q", b.String())
	}
}

// SPEC T9: task start says when the criteria cannot be read, instead of showing none (Codex review of task 152).
func TestTaskStartSaysWhenCriteriaCannotBeRead(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "then", "4", "x")
	db := tkStore(t, root)
	// Only the criteria read fails: what the task waits on reads no criterion, so the start goes ahead (SPEC T7).
	rzExec(t, db, `update task_condition set n = 'x' where task_id = 4`)
	var b strings.Builder
	taskStart(db, []string{"start", "4"}, &b)
	if !strings.Contains(b.String(), "done when: cannot be read") {
		t.Errorf("task start: %q", b.String())
	}
}
