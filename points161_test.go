package main

import (
	"strings"
	"testing"
)

// Points stored as text (a hand edit) are replaced by task points, not refused as "not an open task" (task 161 item 4).
func TestTextPointsCanBeReplaced(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "the story", "-level", "story")
	db := tkStore(t, root)
	mustExec(t, db, `update task set points = 'lots' where id = 1`)
	if _, _, code := rdRun(t, root, "task", "points", "1", "3"); code != 0 {
		t.Fatal("points stored as text could not be replaced")
	}
	if got := mutStr(t, db, `select points from task where id = 1`); got != "3" {
		t.Errorf("points are %q, want 3", got)
	}
}

// task sizes lists only stories really closed, with times it can read: none closed_at NULL, none of ~292 years
// (task 161 items 7, 8).
func TestSizesSkipsMalformedRows(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	for _, x := range []string{"good one", "never closed", "bad start"} {
		tkTrace(t, root, "task", "add", "-text", x, "-level", "story")
	}
	db := tkStore(t, root)
	mustExec(t, db, `update task set points = 3, closed_how = 'done', started_at = '2026-12-01T10:00:00Z', closed_at = '2026-12-02T10:00:00Z'`)
	mustExec(t, db, `update task set closed_at = null where id = 2`)
	mustExec(t, db, `update task set started_at = 'not a time' where id = 3`)
	out, _, code := rdRun(t, root, "task", "sizes")
	if code != 0 || !strings.Contains(out, "good one") || strings.Contains(out, "never closed") || strings.Contains(out, "bad start") {
		t.Errorf("task sizes:\n%s", out)
	}
}

// Malformed rows do not use up task sizes' 20: a good story behind 20 bad ones is still listed (Codex review ffce4a9e6).
func TestSizesLooksPastMalformedRows(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "the good old one", "-level", "story")
	for i := 0; i < 20; i++ {
		tkTrace(t, root, "task", "add", "-text", "bad", "-level", "story")
	}
	db := tkStore(t, root)
	mustExec(t, db, `update task set points = 3, closed_how = 'done', started_at = 'not a time', closed_at = '2026-12-03T10:00:00Z'`)
	mustExec(t, db, `update task set started_at = '2026-12-01T10:00:00Z', closed_at = '2026-12-02T10:00:00Z' where id = 1`)
	if out, _, code := rdRun(t, root, "task", "sizes"); code != 0 || !strings.Contains(out, "the good old one") {
		t.Errorf("task sizes, exit %d:\n%s", code, out)
	}
}

// A start centuries back saturates the duration: that row is skipped, not shown as ~292 years (Codex review 6a783f7bb).
func TestSizesSkipsSaturatedTimes(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "ancient", "-level", "story")
	db := tkStore(t, root)
	mustExec(t, db, `update task set points = 3, closed_how = 'done', started_at = '1700-01-01T10:00:00Z', closed_at = '2026-12-02T10:00:00Z'`)
	if out, _, code := rdRun(t, root, "task", "sizes"); code != 0 || strings.Contains(out, "ancient") || !strings.Contains(out, "No story closed") {
		t.Errorf("task sizes, exit %d:\n%s", code, out)
	}
}

// A close time stored as a blob sorts by its time, not above every text one (Codex review 5d7735eb5).
func TestSizesOrdersBlobTimesByTime(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "the old blob one", "-level", "story")
	for i := 0; i < 20; i++ {
		tkTrace(t, root, "task", "add", "-text", "newer", "-level", "story")
	}
	db := tkStore(t, root)
	mustExec(t, db, `update task set points = 3, closed_how = 'done', started_at = '2026-12-01T10:00:00Z', closed_at = '2026-12-03T10:00:00Z'`)
	mustExec(t, db, `update task set closed_at = cast('2026-12-02T10:00:00Z' as blob) where id = 1`)
	if out, _, code := rdRun(t, root, "task", "sizes"); code != 0 || strings.Contains(out, "the old blob one") {
		t.Errorf("task sizes, exit %d:\n%s", code, out)
	}
}
