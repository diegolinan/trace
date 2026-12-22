package main

import "testing"

// An epic whose stories' points overflow a sum still goes out with the rest of the batch.
func TestEpicPointsOverflowKeepsTheBatch(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "the epic", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "one", "-under", "1", "-level", "story")
	tkTrace(t, root, "task", "add", "-text", "two", "-under", "1", "-level", "story")
	db := tkStore(t, root)
	mustExec(t, db, `update task set points = 9000000000000000000 where id in (2, 3)`)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z'`)
	due, err := toFire(db, "2026-01-02T00:00:00Z")
	if err != nil || len(due) != 3 {
		t.Fatalf("due: %+v, %v", due, err)
	}
	if due[0].tag != "epic, points cannot be read" { // only points outside 1-13 overflow, and those are withheld
		t.Errorf("the epic's points: %q", due[0].tag)
	}
}

// A due task whose zone was stored as a blob is claimed like any other, never left due with no word.
func TestBlobZoneIsClaimed(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	db := tkStore(t, root)
	mustExec(t, db, `update task set due = '2026-01-01T00:00:00Z', zone = cast('UTC-3' as blob)`)
	due, err := toFire(db, "2026-01-02T00:00:00Z")
	if err != nil || len(due) != 1 {
		t.Fatalf("due: %+v, %v", due, err)
	}
	if err := fire(db, "2026-01-02T00:00:00Z", due[0], nil, "no session"); err != nil {
		t.Fatal(err)
	}
	if got := mutStr(t, db, `select coalesce(fire_state, 'unclaimed') from task where id = 1`); got != "failed" {
		t.Errorf("the task is %q, not claimed", got)
	}
}

// A story marked drop but never closed is still open: sprint close stops on it, as it did before task 154.
func TestHalfDroppedStoryBlocksClose(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "a story", "-level", "story")
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	mustExec(t, tkStore(t, root), `update task set closed_how = 'drop' where id = 1`)
	if out, _, code := rdRun(t, root, "task", "sprint", "close"); code == 0 {
		t.Errorf("the sprint closed over an open story: %s", out)
	}
}

// A story labelled done but open (a hand edit) is listed open and not counted done in the sprint tally; the drop
// rule of task 154 is kept (Codex, trace-161).
func TestOpenStoryLabelledDoneIsNotCountedDone(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "really done", "-level", "story", "-points", "5")
	tkTrace(t, root, "task", "add", "-text", "labelled done", "-level", "story", "-points", "3")
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1", "2")
	db := tkStore(t, root)
	mustExec(t, db, `update task set closed_how = 'done', closed_at = '2026-12-02T10:00:00Z' where id = 1`)
	mustExec(t, db, `update task set closed_how = 'done' where id = 2`)
	var sprint int64
	if err := db.QueryRow(`select id from sprint`).Scan(&sprint); err != nil {
		t.Fatal(err)
	}
	done, all, donePoints, allPoints, left, err := sprintTally(db, sprint)
	if err != nil || done != 1 || all != 2 || donePoints != 5 || allPoints != 8 || len(left) != 1 {
		t.Errorf("tally %d/%d stories, %d/%d points, left %q, %v; want 1/2, 5/8, task 2 left", done, all, donePoints, allPoints, left, err)
	}
}
