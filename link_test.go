package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC T33: task link <a> <b> [related|blocks|duplicates] ties two open tasks. related shows on both, in task list,
// task show and the board page; blocks makes b wait on a (T5), refusing a loop; duplicates notes both and leaves
// closing a to the agent after asking (A8). A closed or unknown task, a task with itself and another kind are
// refused and store nothing.
func TestTaskLink(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "Board", "-level", "epic")
	for _, s := range []string{"links between tasks", "old-task mark", "nightly review", "closed one"} {
		tkTrace(t, root, "task", "add", "-text", s, "-under", "1") // 2..5
	}
	tkTrace(t, root, "task", "drop", "5")
	if out := tkTrace(t, root, "task", "link", "2", "3"); !strings.Contains(out, "task 2 and task 3: related") {
		t.Errorf("link prints %q", out)
	}
	tkTrace(t, root, "task", "link", "3", "2") // the same pair again: kept once
	list := tkTrace(t, root, "task", "list")
	for _, want := range []string{"links between tasks (asked: \"anotá\") related: task 3", "old-task mark (asked: \"anotá\") related: task 2"} {
		if !strings.Contains(list, want) {
			t.Errorf("task list lacks %q:\n%s", want, list)
		}
	}
	if show := tkTrace(t, root, "task", "show", "3"); !strings.Contains(show, "related to task 2") {
		t.Errorf("task show:\n%s", show)
	}
	if out := tkTrace(t, root, "task", "link", "2", "4", "blocks"); !strings.Contains(out, "task 4 now waits on task 2") {
		t.Errorf("blocks prints %q", out)
	}
	if out, _, code := rdRun(t, root, "task", "start", "4"); code != 3 || !strings.Contains(out, "after task 2") {
		t.Errorf("a blocked task started: %d %q", code, out)
	}
	tkTrace(t, root, "task", "link", "2", "4", "blocks") // again: one condition, not two
	if n := mutStr(t, tkStore(t, root), "select count(*) from task_condition where task_id = 4 and after_id = 2"); n != "1" {
		t.Errorf("%s conditions after linking twice, want 1", n)
	}
	if out := tkTrace(t, root, "task", "link", "4", "3", "duplicates"); !strings.Contains(out, "task 4 duplicates task 3") || !strings.Contains(out, "task drop 4") {
		t.Errorf("duplicates prints %q", out)
	}
	if show := tkTrace(t, root, "task", "show", "3"); !strings.Contains(show, "task 4 duplicates it") {
		t.Errorf("the original does not name its duplicate:\n%s", show)
	}
	for _, args := range [][]string{
		{"4", "2", "blocks"},         // 4 already waits on 2: a loop
		{"2", "5"},                   // closed
		{"2", "9"},                   // unknown
		{"2", "2"},                   // itself
		{"2", "3", "parent"},         // no such kind
		{"2", "3", "related blocks"}, // two kinds in one word (Codex review d5f50f0d)
		{"1", "2", "blocks"},         // the epic over it: neither could close (Codex review f21a8812)
		{"2"},
	} {
		if _, errOut, code := rdRun(t, root, append([]string{"task", "link"}, args...)...); code == 0 {
			t.Errorf("link %v not refused: %q", args, errOut)
		}
	}
	if n := mutStr(t, tkStore(t, root), "select count(*) from task_link"); n != "3" {
		t.Errorf("%s links stored, want 3 (related, blocks and duplicates once each)", n)
	}
	page := bdPage(t, root)
	if !strings.Contains(page, `related: <button data-open="d3">#3`) {
		t.Errorf("the board page does not show the relation")
	}
	tkTrace(t, root, "task", "drop", "3") // a related task closed no longer shows on the board either (Codex review d5f50f0d)
	if page := bdPage(t, root); strings.Contains(page, `related: <button data-open="d3">`) {
		t.Errorf("the board still shows a closed task as related")
	}
}

// bdPage writes the board page of root's store and returns it, opening nothing.
func bdPage(t *testing.T, root string) string {
	t.Helper()
	saved := openPage
	openPage = func(string) error { return nil }
	defer func() { openPage = saved }()
	out := filepath.Join(t.TempDir(), "board.html")
	if err := taskBoard(tkStore(t, root), out, "s", io.Discard); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	return string(b)
}

// SPEC T33 (Codex review on 0e3595b3): no wait can close a loop through the tree either, by a link or by a move: a
// task depends on what it waits on and on the open tasks under it.
func TestNoWaitLoopThroughTheTree(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "Board", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "story two", "-under", "1")                  // 2
	tkTrace(t, root, "task", "add", "-text", "task three", "-under", "2")                 // 3
	tkTrace(t, root, "task", "add", "-text", "story four", "-under", "1")                 // 4
	tkTrace(t, root, "task", "add", "-text", "story five", "-under", "1")                 // 5
	tkTrace(t, root, "task", "link", "2", "4", "blocks")                                  // 4 waits on 2
	if _, errOut, code := rdRun(t, root, "task", "link", "4", "3", "blocks"); code == 0 { // 3 on 4, 4 on 2, 2 after 3
		t.Errorf("a loop through a story's task was linked: %q", errOut)
	}
	tkTrace(t, root, "task", "link", "5", "4", "blocks")                         // 4 also waits on 5: fine
	if _, errOut, code := rdRun(t, root, "task", "under", "4", "2"); code == 0 { // 4 waits on 2 and would be under it
		t.Errorf("a move under what it waits on was made: %q", errOut)
	}
	// SQLite reads 2.0 as 2; the refusal must be the id's, not the loop's (Codex reviews 37b4774a, 5f8ee085)
	if _, errOut, code := rdRun(t, root, "task", "under", "4", "2.0"); code == 0 || !strings.Contains(errOut, "whole task ids") {
		t.Errorf("a move with id 2.0 was not refused for its id: %d %q", code, errOut)
	}
	if _, errOut, code := rdRun(t, root, "task", "add", "-text", "waits on its epic", "-under", "1", "-after", "1"); code == 0 {
		t.Errorf("a new task waiting on its own epic was added: %q", errOut)
	}
	if got := mutStr(t, tkStore(t, root), "select parent_id || ':' || level from task where id = 4"); got != "1:story" {
		t.Errorf("task 4 is %s, want 1:story", got)
	}
}

// task show takes a whole id only: SQLite reads 2.0 as task 2, and its links would be left out (Codex review b361bc6a).
func TestTaskShowWholeID(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	if _, _, code := rdRun(t, root, "task", "show", "1.0"); code == 0 {
		t.Errorf("task show 1.0 was answered")
	}
}

// A dropped task in the middle holds no loop: 1 waits on 2, 2 waits on 3, 2 dropped; 3 may block 1 (Codex review 9eaf2b32).
func TestDroppedTaskHoldsNoLoop(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "three")              // 1 (no epic: loose is fine)
	tkTrace(t, root, "task", "add", "-text", "two", "-after", "1") // 2 waits on 1
	tkTrace(t, root, "task", "add", "-text", "one", "-after", "2") // 3 waits on 2
	tkTrace(t, root, "task", "drop", "2")
	if _, errOut, code := rdRun(t, root, "task", "link", "3", "1", "blocks"); code != 0 { // 1 waits on 3: no loop left
		t.Errorf("a loop through a dropped task was seen: %q", errOut)
	}
}

// A task already done is no wait: a new task under 1 may name done task 2 with -after, though 2 once waited on 1
// (Codex review ee738e13).
func TestDoneAfterIsNoLoop(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	tkTrace(t, root, "task", "add", "-text", "two", "-after", "1")
	tkTrace(t, root, "task", "done", "2")
	if _, errOut, code := rdRun(t, root, "task", "add", "-text", "child", "-under", "1", "-after", "2"); code != 0 {
		t.Errorf("a done -after was read as a loop: %q", errOut)
	}
}

// A task in progress cannot be made to wait by a new blocks link: it would hold its slot unready (Codex review
// a34704fe); the same link made before it started is idempotent.
func TestBlocksRefusedOnStartedTask(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	tkTrace(t, root, "task", "add", "-text", "two")
	tkTrace(t, root, "task", "start", "2")
	if _, errOut, code := rdRun(t, root, "task", "link", "1", "2", "blocks"); code == 0 || !strings.Contains(errOut, "stop it first") {
		t.Errorf("a started task was blocked: %d %q", code, errOut)
	}
	tkTrace(t, root, "task", "stop", "2")
	tkTrace(t, root, "task", "link", "1", "2", "blocks")
}
