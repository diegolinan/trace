package main

import (
	"strings"
	"testing"
)

// Task 209: a resolved session's tasks are its own, by its whole id: session_123's never take session_1234's, in the
// resume block, the picker, the general list's exclusion, or the task list command the block prints; a start typed by
// hand still lists every session it starts.
func TestSessionTasksByTheWholeId(t *testing.T) {
	rzNoRoles(t)
	db := rzDB(t)
	f := t.TempDir()
	rzSession(t, db, "session_123", projectRole(f), f, "2026-11-01T08:00:00Z", "2026-11-01T09:00:00Z", 60)
	rzSession(t, db, "session_1234", projectRole(f), f, "2026-11-02T08:00:00Z", "2026-11-02T09:00:00Z", 60)
	rzExec(t, db, `insert into task(text, created_at, added_session) values ('mine alone', '2026-11-01T08:30:00Z', 'session_123')`)
	rzExec(t, db, `insert into task(text, created_at, added_session) values ('the longer one''s', '2026-11-02T08:30:00Z', 'session_1234')`)

	var sec strings.Builder
	if err := sessionTaskSection(db, &sec, "session_123", f, 5); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sec.String(), "mine alone") || strings.Contains(sec.String(), "longer one") {
		t.Errorf("the block's section:\n%s", sec.String())
	}
	var list strings.Builder // the command the section prints, run
	if err := taskList(db, &list, []string{"session_123"}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(list.String(), "mine alone") || strings.Contains(list.String(), "longer one") {
		t.Errorf("task list session_123:\n%s", list.String())
	}
	if !strings.Contains(sec.String(), "task list session_123`)") {
		t.Errorf("the section's command does not name the whole id:\n%s", sec.String())
	}
	var all strings.Builder
	if err := fitTasks(db, &all, &all, "Ana", f, "session_123", fitNone); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(all.String(), "mine alone") || !strings.Contains(all.String(), "longer one") {
		t.Errorf("the general list leaves out the wrong tasks:\n%s", all.String())
	}
	var pick strings.Builder
	if err := pickText(db, &pick, "Ana", "new", "claude-code", f); err != nil {
		t.Fatal(err)
	}
	if p := pick.String(); strings.Count(p, "1 open task(s) it touched") != 2 {
		t.Errorf("the picker counts a task under both sessions:\n%s", p)
	}
	var typed strings.Builder // a start typed by hand: every session it starts
	if err := taskList(db, &typed, []string{"session_12"}, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(typed.String(), "mine alone") || !strings.Contains(typed.String(), "longer one") {
		t.Errorf("task list session_12:\n%s", typed.String())
	}

	section := func(max int) string { // the section cut at max tasks: exactly max shows them all, one more is cut
		var b strings.Builder
		if err := sessionTaskSection(db, &b, "session_1234", f, max); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	rzExec(t, db, `insert into task(text, created_at, added_session) values ('its second', '2026-11-02T08:40:00Z', 'session_1234')`)
	if s := section(2); !strings.Contains(s, "(all of them: ") || strings.Contains(s, "more (") {
		t.Errorf("2 tasks at max 2:\n%s", s)
	}
	if s := section(1); !strings.Contains(s, "…and 1 more (") || strings.Contains(s, "(all of them") ||
		strings.Contains(s, "longer one") == strings.Contains(s, "its second") {
		t.Errorf("2 tasks at max 1:\n%s", s)
	}
}
