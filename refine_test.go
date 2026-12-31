package main

import (
	"strings"
	"testing"
)

// SPEC T15a (Diego, 2026-12-19, #134, #135): task add answers with the task's refinement: the open tasks most like
// it, and for a story what it lacks (a criterion of done, points), or splitting at 13. A story lacking either is
// not refined: task list says so, task list -ready leaves it out, and task start refuses it with exit 3 until it has
// both. A task, a spike with criteria and a reminder are never held.
func TestStoryIsRefinedBeforeItStarts(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá todo esto")))
	tkTrace(t, root, "task", "add", "-text", "Board", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "rewrite the board page cards", "-level", "story", "-under", "1")
	// "board" is in the epic too, so on this 2-task board it says nothing (task 198); "rewrite" and "cards" do
	out := tkTrace(t, root, "task", "add", "-text", "rewrite the cards header", "-level", "story", "-under", "1")
	for _, want := range []string{"task 3 added", "refine", `task 2 (story, in epic 1): "rewrite the board page cards"`, "criterion", "task then 3", "task points 3", "task sizes"} {
		if !strings.Contains(out, want) {
			t.Errorf("task add lacks %q:\n%s", want, out)
		}
	}
	if list := tkTrace(t, root, "task", "list"); !strings.Contains(list, "not refined") {
		t.Errorf("task list does not mark the story:\n%s", list)
	}
	if ready := tkTrace(t, root, "task", "list", "-ready"); strings.Contains(ready, "task 3 ") {
		t.Errorf("-ready lists a story not refined:\n%s", ready)
	}
	if out, _, code := rdRun(t, root, "task", "start", "3"); code != 3 || !strings.Contains(out, "not refined") {
		t.Errorf("start of a story not refined: %d %q", code, out)
	}
	tkTrace(t, root, "task", "then", "3", "Given the board When it opens Then the header shows the sprint")
	if _, _, code := rdRun(t, root, "task", "start", "3"); code != 3 {
		t.Errorf("a story with criteria but no points started")
	}
	tkTrace(t, root, "task", "points", "3", "3")
	if out := tkTrace(t, root, "task", "start", "3"); !strings.Contains(out, "now in progress") {
		t.Errorf("a refined story did not start: %q", out)
	}
	tkTrace(t, root, "task", "add", "-text", "write the CSS", "-under", "3")
	if out := tkTrace(t, root, "task", "start", "4"); !strings.Contains(out, "now in progress") {
		t.Errorf("a task is held: %q", out)
	}
	tkTrace(t, root, "task", "stop", "3") // one story in progress at a time (T16)
	tkTrace(t, root, "task", "add", "-text", "try two layouts", "-level", "story", "-kind", "spike", "-under", "1", "-then", "Given two layouts Then one is picked")
	if out := tkTrace(t, root, "task", "start", "5"); !strings.Contains(out, "now in progress") {
		t.Errorf("a spike with criteria is held for points it cannot have: %q", out)
	}
	if out := tkTrace(t, root, "task", "add", "-text", "the whole new board", "-level", "story", "-under", "1", "-points", "13"); !strings.Contains(out, "split") {
		t.Errorf("13 points do not ask to split: %q", out)
	}
}

// T15a (Codex review ecd4a84e): a story in progress stays refined: a spike started with its criterion cannot become a
// bug, which needs points, and a started story's points cannot be cleared.
func TestStoryInProgressStaysRefined(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "Board", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "try layouts", "-level", "story", "-kind", "spike", "-under", "1", "-then", "one is picked")
	tkTrace(t, root, "task", "start", "2")
	if _, errOut, code := rdRun(t, root, "task", "kind", "2", "bug"); code == 0 || !strings.Contains(errOut, "not refined") {
		t.Errorf("a spike in progress became a bug with no points: %d %q", code, errOut)
	}
	tkTrace(t, root, "task", "stop", "2")
	tkTrace(t, root, "task", "kind", "2", "bug") // not in progress: fine, it is held at start
	tkTrace(t, root, "task", "points", "2", "3")
	tkTrace(t, root, "task", "start", "2")
	if _, errOut, code := rdRun(t, root, "task", "points", "2", "none"); code == 0 {
		t.Errorf("a bug in progress lost its points: %q", errOut)
	}
}

// T15a (Codex publish review 3c028d94): a story with a time is a reminder, never held for refinement; numbers alone
// make no task alike.
func TestReminderStoryAndNumbersNotAlike(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "Invoice 12345 67890")
	out := tkTrace(t, root, "task", "add", "-text", "Shipment 12345 67890")
	if strings.Contains(out, `"Invoice 12345 67890"`) {
		t.Errorf("numbers made two tasks alike:\n%s", out)
	}
	tkTrace(t, root, "task", "add", "-text", "Call the bank", "-level", "story", "-at", "2027-01-05 10:00")
	if ready := tkTrace(t, root, "task", "list", "-ready"); !strings.Contains(ready, "Call the bank") {
		t.Errorf("-ready leaves out a reminder story:\n%s", ready)
	}
	if out := tkTrace(t, root, "task", "start", "3"); !strings.Contains(out, "now in progress") {
		t.Errorf("a reminder story is held: %q", out)
	}
}

// T15a (Codex review 385d0712): a started reminder story cannot lose its time while not refined: it would be a
// story in progress, not refined.
func TestStartedReminderStoryKeepsItsTime(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "Call the bank", "-level", "story", "-at", "2027-01-05 10:00")
	tkTrace(t, root, "task", "start", "1")
	if _, errOut, code := rdRun(t, root, "task", "at", "1", ""); code == 0 || !strings.Contains(errOut, "stop it first") {
		t.Errorf("a started reminder story lost its time: %d %q", code, errOut)
	}
	if due := mutStr(t, tkStore(t, root), "select coalesce(due, '') from task where id = 1"); due == "" {
		t.Errorf("the refused change was kept")
	}
}
