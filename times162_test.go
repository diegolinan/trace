package main

import (
	"strings"
	"testing"
	"time"
)

// A stored time TRACE did not write (a hand edit) gives no age, rather than "2562047h47m ago", in the task list and on
// a note; a span a Duration cannot hold is no age either (task 162 (4), Codex 22/12).
func TestBadTimesShowNoAge(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	for _, x := range []string{"garbled", "ancient", "noted oddly"} {
		tkTrace(t, root, "task", "add", "-text", x)
	}
	tkTrace(t, root, "task", "note", "3", "a note")
	db := tkStore(t, root)
	mustExec(t, db, `update task set created_at = 'secret-time' where id = 1`)
	mustExec(t, db, `update task set created_at = '0001-01-01T00:00:00Z' where id = 2`)
	mustExec(t, db, `update task_note set added_at = 'secret-time'`)
	out := tkTrace(t, root, "task", "list")
	if strings.Contains(out, "2562047h") || strings.Contains(out, "secret-time") || !strings.Contains(out, "garbled") || !strings.Contains(out, "ancient") || !strings.Contains(out, "a note") {
		t.Errorf("task list:\n%s", out)
	}
	show := tkTrace(t, root, "task", "show", "3")
	if strings.Contains(show, "0001-01-01") || strings.Contains(show, "secret-time") || !strings.Contains(show, "a note") {
		t.Errorf("task show:\n%s", show)
	}
}

// A task row that cannot be scanned (a hand edit) is one fixed line, never the driver's error or the value, and the
// tasks around it keep their own notes (task 162 (4), Codex 22/12).
func TestUnscannableTaskIsOneFixedLine(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "broken")
	tkTrace(t, root, "task", "add", "-text", "fine")
	tkTrace(t, root, "task", "note", "2", "the fine note")
	db := tkStore(t, root)
	mustExec(t, db, `update task set self = 'secret-self' where id = 1`)
	out := tkTrace(t, root, "task", "list")
	var broken, fine string
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.Contains(l, "task 1"):
			broken = l
		case strings.Contains(l, "fine"):
			fine = l
		}
	}
	if broken != "- task 1: a stored value of it cannot be read" || !strings.Contains(fine, "the fine note") || strings.Contains(out, "secret-self") {
		t.Errorf("task list:\n%s", out)
	}
}

// A task 30 seconds short of staleAfter is not stale: the age is compared before it is rounded (Codex review).
func TestStaleComparesBeforeRounding(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "quiet")
	db := tkStore(t, root)
	mustExec(t, db, `update task set created_at = ?`, clockNow().Add(-staleAfter+30*time.Second).UTC().Format(time.RFC3339))
	if s := staleOf(db, 1); s != "" {
		t.Errorf("stale 30 s early: %q", s)
	}
}

// The stop hook's hold carries a marker only in the form TRACE writes for that very task (trace-alarm:<id>:<16 hex>);
// an edited one is left out and the instruction to tell and mark stays (task 162 (4), Codex 22/12).
func TestStopReasonCarriesOnlyItsOwnMarker(t *testing.T) {
	for _, bad := range []string{"secret-marker", "trace-alarm:2:00112233aabbccdd", "trace-alarm:1:00112233AABBCCDD", "trace-alarm:1:00112233aabbccddee", "trace-alarm:1:00112233aabbccdd\x00secret"} {
		db, dbPath := shStore(t)
		rzExec(t, db, `update task set marker = ?`, bad)
		reason := stopReason(dbPath, "s1")
		if strings.Contains(reason, bad) || !strings.Contains(reason, "task told") || !strings.Contains(reason, "task 1 was delivered") {
			t.Errorf("marker %q: %q", bad, reason)
		}
		// a fresh marker of its own keeps the reason the program's, never the user's words, when it comes back (Codex)
		if e := alarmOr(ev{kind: "prompt", speaker: "user", text: reason}); e.kind != "alarm" {
			t.Errorf("marker %q: the reason reads as %s/%s", bad, e.speaker, e.kind)
		}
		if m := mutStr(t, db, `select marker from task where id = 1`); !ownMarker(1, m) || !strings.Contains(reason, m) {
			t.Errorf("marker %q: stored %q, not repaired or not the one said", bad, m)
		}
	}
}

// An alarm for a time TRACE did not write (a hand edit, which still fires: story 204) says its time cannot be read and
// no lateness, rather than nothing and "2562047h47m late" (task 162 (4), Codex 22/12).
func TestAlarmWithAnUnreadableTime(t *testing.T) {
	now := "2026-12-22T10:00:00Z"
	for _, due := range []string{"2026", "0001-01-01T00:00:00Z"} {
		msg := alarmMessage(dueTask{id: 1, due: due, text: "call Bob"}, "trace-alarm:1:00112233aabbccdd", lateBy(due, now))
		if strings.Contains(msg, "2562047h") || strings.Contains(msg, " late") || due == "2026" && !strings.Contains(msg, "its time cannot be read") {
			t.Errorf("due %q: %q", due, msg)
		}
	}
	if got := dueText("", "", ", due "); got != "" {
		t.Errorf("no time shows %q", got)
	}
}

// A note time ahead of the clock gives no negative age (Codex review); the CLI runs on the real clock.
func TestFutureNoteHasNoAge(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "ahead")
	tkTrace(t, root, "task", "note", "1", "a note")
	db := tkStore(t, root)
	mustExec(t, db, `update task_note set added_at = ?`, time.Now().Add(90*time.Minute).UTC().Format(time.RFC3339))
	if out := tkTrace(t, root, "task", "list"); strings.Contains(out, "-1h") || !strings.Contains(out, "its time cannot be read") {
		t.Errorf("task list:\n%s", out)
	}
}

// A task whose id a hand edit made negative still gets a marker the import knows as the alarm's (Codex review).
func TestStopReasonMarkerOfANegativeID(t *testing.T) {
	db, dbPath := shStore(t)
	rzExec(t, db, `update task set id = -1`)
	reason := stopReason(dbPath, "s1")
	if e := alarmOr(ev{kind: "prompt", speaker: "user", text: reason}); e.kind != "alarm" || !strings.Contains(reason, "trace-alarm:-1:") {
		t.Errorf("the reason reads as %s/%s: %q", e.speaker, e.kind, reason)
	}
}
