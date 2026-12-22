package main

import (
	"testing"
	"time"
)

// A parent cycle (a hand edit) does not hang the board; a closed task whose close state TRACE never writes is closed
// on the board, and an open task is open whatever its label (task 161 items 5, 6).
func TestBoardSurvivesMalformedLinks(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	for _, x := range []string{"a", "b", "closed oddly", "open, labelled done"} {
		tkTrace(t, root, "task", "add", "-text", x)
	}
	db := tkStore(t, root)
	mustExec(t, db, `update task set parent_id = 2 where id = 1`)
	mustExec(t, db, `update task set parent_id = 1 where id = 2`)
	mustExec(t, db, `update task set closed_at = ?, closed_how = 'bogus' where id = 3`, clockNow().UTC().Format(time.RFC3339))
	mustExec(t, db, `update task set closed_how = 'done' where id = 4`)
	read := make(chan boardData, 1)
	go func() { d, _ := boardRead(db); read <- d }()
	var d boardData
	select {
	case d = <-read:
	case <-time.After(10 * time.Second):
		t.Fatal("the board walks a parent cycle without end")
	}
	state := map[int64]string{}
	for _, c := range d.Details {
		state[c.ID] = c.State
	}
	if state[3] != "closed" || state[4] == "closed" || state[4] == "" {
		t.Errorf("states %v: want 3 closed, 4 open", state)
	}
}

// An open story with a stale drop label (a hand edit) shows open, and the epic's tally leaves it out, as the sprint
// tally does (task 154; Codex review 6a783f7bb, kept after discussion).
func TestOpenChildWithDropLabelIsOpenButUntallied(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "the epic", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "a story", "-under", "1", "-level", "story")
	db := tkStore(t, root)
	mustExec(t, db, `update task set points = 3, closed_how = 'drop' where id = 2`)
	d, err := boardRead(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Details) != 2 {
		t.Fatalf("%d cards, want the epic and the story", len(d.Details))
	}
	for _, c := range d.Details {
		if c.ID == 1 && c.Points != 0 {
			t.Errorf("the epic has %d points, want 0", c.Points)
		}
		if c.ID == 2 && c.State == "closed" {
			t.Error("the open story shows closed")
		}
	}
}

// A close time stored as a blob (a hand edit) is judged by its time: a task closed in 2020 is not among the board's
// last 14 days (Codex, trace-161).
func TestBoardBlobCloseTimeIsOld(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "closed long ago")
	tkTrace(t, root, "task", "add", "-text", "still open")
	db := tkStore(t, root)
	mustExec(t, db, `update task set closed_at = cast('2020-01-01T00:00:00Z' as blob), closed_how = 'done' where id = 1`)
	d, err := boardRead(db)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Details) != 1 || d.Details[0].ID != 2 {
		t.Errorf("cards: %d, want only the open one", len(d.Details))
	}
}
