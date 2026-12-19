package main

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// SPEC T34: an open task with no movement for 14 days (added, moved, started or stopped, noted, a condition met,
// linked) is marked stale in task list, the start block and the board page, with its own filter; an epic or a task
// with a time is never stale, and nothing closes on its own.
func TestStaleTaskIsMarked(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "Board", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "quiet story", "-under", "1")
	tkTrace(t, root, "task", "add", "-text", "noted story", "-under", "1")
	tkTrace(t, root, "task", "add", "-text", "call the bank", "-at", "2027-01-05 10:00")
	db := tkStore(t, root)
	// 14 days or more before both clocks: TestMain's (2026-11-12) for the board, the real one for the commands (Codex
	// review ecd4a84e: relative to one clock, the other could see it fresh)
	old := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	db.Exec("update task set created_at = ?", old)
	tkTrace(t, root, "task", "note", "3", "asked the bank; waiting")
	list := tkTrace(t, root, "task", "list")
	// the command runs on the real clock and this test on TestMain's, so the count of days differs
	if !regexp.MustCompile(`quiet story \(asked: "anotá"\) stale: no movement for \d+ days`).MatchString(list) {
		t.Errorf("the quiet story is not marked:\n%s", list)
	}
	if strings.Count(list, "stale:") != 1 {
		t.Errorf("only the quiet story is stale:\n%s", list)
	}
	page := bdPage(t, root)
	if !strings.Contains(page, `data-filter="stale" data-n="1"`) {
		t.Errorf("the board does not count one stale card")
	}
	if !strings.Contains(page, "Stale, 14+ days</span>") { // the card shows it, not only the filter (3c028d94)
		t.Errorf("no stale tag on the card")
	}
	tkTrace(t, root, "task", "link", "2", "3", "blocks") // a blocks link is movement for both (Codex review d5f50f0d)
	if list := tkTrace(t, root, "task", "list"); strings.Contains(list, "stale:") {
		t.Errorf("a task just linked is still stale:\n%s", list)
	}
	if n := mutStr(t, tkStore(t, root), "select count(*) from task where closed_at is null"); n != "4" {
		t.Errorf("%s open tasks, want 4: nothing closes on its own", n)
	}
}
