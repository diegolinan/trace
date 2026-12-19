package main

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// SPEC T29: task note -text "<note>" <id> stores what task note <id> "<note>" stores; -text with a quoted note, an
// empty -text, no id and an unknown task are refused with nothing stored.
func TestTaskNoteTextFlag(t *testing.T) {
	root := tnRoot(t)
	tkTrace(t, root, "task", "add", "-text", "call the bank")
	if out := tkTrace(t, root, "task", "note", "-text", "in CORA, item 42", "1"); !strings.Contains(out, `task 1 noted: "in CORA, item 42"`) {
		t.Errorf("note -text printed %q", out)
	}
	tkTrace(t, root, "task", "note", "1", "quoted")
	count := func() string { return mutStr(t, tkStore(t, root), "select count(*) from task_note") }
	if got := mutStr(t, tkStore(t, root), `select group_concat(text || '|' || session_id, '; ') from (select * from task_note order by id)`); got != "in CORA, item 42|s1; quoted|s1" {
		t.Errorf("notes: %q", got)
	}
	for _, args := range [][]string{
		{"task", "note", "-text", "x", "1", "y"},
		{"task", "note", "-text", "", "1"},
		{"task", "note", "-text", "x"},
		{"task", "note", "-text", "x", "9"},
	} {
		out, errOut, code := runTrace(t, root, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, args...)
		if code == 0 || count() != "2" || !strings.Contains(errOut, "nothing stored") {
			t.Errorf("%q: exit %d, %s notes stored\n%s%s", args, code, count(), out, errOut)
		}
	}
}

// SPEC T30: task show prints a task whole, one field per line, then every note oldest first; its state follows it;
// an unknown id fails.
func TestTaskShow(t *testing.T) {
	root := tnRoot(t)
	long := strings.Repeat("palabra ", 50) + "fin" // over the list's clip
	tkTrace(t, root, "task", "add", "-text", "the epic", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", long, "-at", "2026-11-12T10:00:00Z", "-under", "1", "-kind", "bug")
	tkTrace(t, root, "task", "note", "2", "first")
	tkTrace(t, root, "task", "note", "2", "second")
	out := tkTrace(t, root, "task", "show", "2")
	head := "task 2 (open): " + long + "\n" + dueText("2026-11-12T10:00:00Z", "UTC+00:00", "due ") + "\nlevel story\nkind bug\nunder task 1\n"
	if !strings.HasPrefix(out, head) || !regexp.MustCompile(`\n- \d{4}-\d\d-\d\d \d\d:\d\d first\n- \d{4}-\d\d-\d\d \d\d:\d\d second\n$`).MatchString(out) {
		t.Errorf("task show:\n%s\nwant it to start with:\n%s", out, head)
	}
	tkTrace(t, root, "task", "then", "2", "it works")
	tkTrace(t, root, "task", "points", "2", "3")
	tkTrace(t, root, "task", "start", "2")
	if out := tkTrace(t, root, "task", "show", "2"); !strings.HasPrefix(out, "task 2 (open, in progress): ") {
		t.Errorf("in progress: %q", out)
	}
	tkTrace(t, root, "task", "met", "2", "1")
	tkTrace(t, root, "task", "done", "2")
	tkTrace(t, root, "task", "drop", "1")
	if out := tkTrace(t, root, "task", "show", "2"); !strings.HasPrefix(out, "task 2 (done): ") {
		t.Errorf("done: %q", out)
	}
	if out := tkTrace(t, root, "task", "show", "1"); out != "task 1 (dropped): the epic\nlevel epic\n" {
		t.Errorf("dropped: %q", out)
	}
	if _, errOut, code := runTrace(t, root, "", nil, "task", "show", "9"); code == 0 || !strings.Contains(errOut, "task 9: no such task") {
		t.Errorf("unknown task: exit %d, %q", code, errOut)
	}
}

// SPEC T31: task at changes an open task's time, read as task add reads -at and -zone, and clears its fire so the
// alarm fires it again; "" removes the time; a bad time, a closed task and an unknown one change nothing.
func TestTaskAt(t *testing.T) {
	root := tnRoot(t)
	tkTrace(t, root, "task", "add", "-text", "call the bank", "-at", "2026-11-12T10:00:00Z")
	db := tkStore(t, root)
	rzExec(t, db, `update task set announced_at = '2026-11-12T10:00:00Z', told_at = '2026-11-12T10:05:00Z', fire_state = 'delivered',
		fire_session = 's1', fire_reason = 'x', holds = 2, marker = 'trace-alarm:1:ab'`)
	rzExec(t, db, `insert into task_named(task_id, session_id) values (1, 's9')`)
	if out := tkTrace(t, root, "task", "at", "-zone", "UTC-3", "1", "2026-11-13 08:00"); out != "task 1 at Friday 2026-11-13 08:00 (UTC-03:00)\n" {
		t.Errorf("task at printed %q", out)
	}
	const state = `select due || '|' || zone || '|' || coalesce(announced_at, '') || coalesce(told_at, '') || coalesce(fire_state, '') ||
		coalesce(fire_session, '') || coalesce(fire_reason, '') || coalesce(marker, '') || holds || (select count(*) from task_named) from task where id = 1`
	if got := mutStr(t, db, state); got != "2026-11-13T11:00:00Z|UTC-03:00|00" {
		t.Errorf("after task at: %q", got)
	}
	if due, err := toFire(db, "2026-11-13T11:00:00Z"); err != nil || len(due) != 1 || due[0].id != 1 {
		t.Errorf("the alarm does not fire it again: %v %v", due, err)
	}
	for args, says := range map[string]string{"at 1 tomorrow": `-at "tomorrow"`, "at 9 2026-11-14T10:00:00Z": "task 9", "at 1": "task at needs"} {
		if _, errOut, code := runTrace(t, root, "", nil, append([]string{"task"}, strings.Fields(args)...)...); code == 0 || !strings.Contains(errOut, says) {
			t.Errorf("task %s: exit %d, %q; want %q", args, code, errOut, says)
		}
	}
	if out := tkTrace(t, root, "task", "at", "1", ""); out != "task 1: no time\n" {
		t.Errorf("task at \"\" printed %q", out)
	}
	if got := mutStr(t, db, "select coalesce(due, '') || coalesce(zone, '') from task where id = 1"); got != "" {
		t.Errorf("the time was not removed: %q", got)
	}
	tkTrace(t, root, "task", "done", "1")
	if _, errOut, code := runTrace(t, root, "", nil, "task", "at", "1", "2026-11-14T10:00:00Z"); code == 0 || !strings.Contains(errOut, "nothing changed") ||
		mutStr(t, db, "select coalesce(due, '') from task where id = 1") != "" {
		t.Errorf("a closed task: exit %d, %q", code, errOut)
	}
}

// SPEC T31, T32: task at and a done that adds a repeating task's next time start the alarm, as task add does.
func TestTaskAtAndDoneStartAlarm(t *testing.T) {
	var started int
	old := spawnAlarm
	spawnAlarm = func(string) error { started++; return nil }
	t.Cleanup(func() { spawnAlarm = old })
	t.Setenv("CODEX_SANDBOX", "")
	dbPath := filepath.Join(t.TempDir(), "trace.db")
	for i, o := range []opts{
		{args: []string{"add"}, text: "x", at: "2026-11-20 10:00", every: "day"},
		{args: []string{"at", "1", "2026-11-21 10:00"}},
		{args: []string{"done", "1"}},
	} {
		o.dbPath = dbPath
		if err := cmdTask(o); err != nil {
			t.Fatal(err)
		}
		if started != i+1 {
			t.Fatalf("task %v: %d alarm starts, want %d", o.args, started, i+1)
		}
	}
}

// SPEC A1: the alarm starts before the command's confirmation is printed, so a closed stdout (SIGPIPE on Unix, which
// kills the process at that write) cannot skip it.
func TestAlarmStartsBeforeConfirmation(t *testing.T) {
	out, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	oldSpawn, oldOut := spawnAlarm, os.Stdout
	os.Stdout = out
	t.Cleanup(func() { spawnAlarm, os.Stdout = oldSpawn, oldOut })
	var before, atStart int64
	size := func() int64 { st, _ := out.Stat(); return st.Size() }
	spawnAlarm = func(string) error { atStart = size(); return nil }
	t.Setenv("CODEX_SANDBOX", "")
	dbPath := filepath.Join(t.TempDir(), "trace.db")
	for _, o := range []opts{
		{args: []string{"add"}, text: "x", at: "2026-11-20 10:00", every: "day"},
		{args: []string{"at", "1", "2026-11-21 10:00"}},
		{args: []string{"done", "1"}},
		{args: []string{"add"}, text: "a story", level: "story"},
		{args: []string{"sprint", "3"}, text: "goal", at: "2026-12-04 18:00"},
	} {
		o.dbPath = dbPath
		before, atStart = size(), -1
		if err := cmdTask(o); err != nil {
			t.Fatal(err)
		}
		if atStart != before || size() == before {
			t.Errorf("task %v: %d bytes printed before the alarm started (-1: it did not start), %d after; want 0 before, some after", o.args, atStart-before, size()-before)
		}
	}
}

// SPEC T32: -every needs -at and a known interval; done on a repeating task adds the next one, after now, with the same
// text and ask; drop ends the series.
func TestTaskEvery(t *testing.T) {
	root := tnRoot(t)
	for _, args := range [][]string{
		{"-every", "day"}, {"-at", "2026-11-12T10:00:00Z", "-every", "month"}, {"-at", "2026-11-12T10:00:00Z", "-every", "0d"},
		{"-at", "2026-11-12T10:00:00Z", "-every", "2x"},
	} {
		if _, errOut, code := runTrace(t, root, "", nil, append([]string{"task", "add", "-text", "x"}, args...)...); code == 0 || !strings.Contains(errOut, "nothing stored") {
			t.Errorf("%q: exit %d, %q", args, code, errOut)
		}
	}
	tkTrace(t, root, "task", "add", "-text", "follow the parcels", "-at", "2026-11-12T10:00:00Z", "-every", "day")
	db := tkStore(t, root)
	if n := mutStr(t, db, "select count(*) from task"); n != "1" {
		t.Fatalf("%s tasks after the refusals", n)
	}
	tkWrite(t, root, "s1.jsonl", mutLines(mutWith(mutUser("u1", 0, "anotá lo del banco"), "cwd", lsDir), mutUser("u2", 5, "listo, llegó")))
	out := tkTrace(t, root, "task", "done", "1")
	if !strings.Contains(out, "task 2 added for ") || !strings.Contains(out, "(every day)") {
		t.Errorf("done printed %q", out)
	}
	got := mutStr(t, db, `select n.text || '|' || n.every || '|' || n.zone || '|' || (n.closed_at is null) || '|' || (n.asked_event = o.asked_event)
		from task n, task o where n.id = 2 and o.id = 1`)
	if got != "follow the parcels|day|UTC+00:00|1|1" {
		t.Errorf("the next task: %q", got)
	}
	due, _ := time.Parse(time.RFC3339, mutStr(t, db, "select due from task where id = 2"))
	if !due.After(time.Now()) || due.Sub(time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC))%(24*time.Hour) != 0 || due.After(time.Now().Add(24*time.Hour)) {
		t.Errorf("the next due %s is not the next day after now", due)
	}
	if show := tkTrace(t, root, "task", "show", "2"); !strings.Contains(show, "\nevery day\n") {
		t.Errorf("show lacks the interval:\n%s", show)
	}
	if _, errOut, code := runTrace(t, root, "", nil, "task", "at", "2", ""); code == 0 || !strings.Contains(errOut, "nothing changed") ||
		mutStr(t, db, "select coalesce(due, '') from task where id = 2") != due.UTC().Format(time.RFC3339) {
		t.Errorf("a repeating task lost its time: exit %d, %q", code, errOut)
	}
	tkTrace(t, root, "task", "drop", "2")
	tkTrace(t, root, "task", "add", "-text", "weekly", "-at", "2030-01-01T10:00:00Z", "-every", "week")
	tkTrace(t, root, "task", "done", "3")
	if got := mutStr(t, db, "select group_concat(id || ' ' || coalesce(due, ''), ', ') from task where closed_at is null"); got != "4 2030-01-08T10:00:00Z" {
		t.Errorf("after drop and an early done, open tasks: %q", got)
	}
}

// SPEC T8: a criterion another writer adds while task done waits for the store is seen, so the task stays open: the
// checks run in done's write transaction, not before it.
func TestDoneSeesCriterionAddedWhileWaiting(t *testing.T) {
	root := tnRoot(t)
	tkTrace(t, root, "task", "add", "-text", "ship the parcels")
	holder, closer := tkStore(t, root), tkStore(t, root)
	if _, err := holder.Exec("begin immediate"); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- taskClose(closer, []string{"done", "1"}, false, io.Discard) }()
	time.Sleep(500 * time.Millisecond) // done is now waiting for the lock holder keeps
	if _, err := holder.Exec("insert into task_condition(task_id, n, done_when) values (1, 1, 'the buyer has them')"); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec("commit"); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err == nil || !strings.Contains(err.Error(), "not done") {
		t.Errorf("done with a criterion added meanwhile: %v", err)
	}
	if open := mutStr(t, holder, "select closed_at is null from task where id = 1"); open != "1" {
		t.Error("the task closed with its criterion unmet")
	}
}

// SPEC T32: done -final closes a repeating task as done and ends the series; on a task that does not repeat it is a
// plain done.
func TestTaskDoneFinal(t *testing.T) {
	root := tnRoot(t)
	tkTrace(t, root, "task", "add", "-text", "the mail batch", "-at", "2030-01-01T22:00:00Z", "-every", "day")
	tkTrace(t, root, "task", "add", "-text", "once")
	out := tkTrace(t, root, "task", "done", "-final", "1")
	if strings.Contains(out, "added for") || !strings.Contains(out, "series ended") {
		t.Errorf("done -final printed %q", out)
	}
	tkTrace(t, root, "task", "done", "-final", "2")
	db := tkStore(t, root)
	if got := mutStr(t, db, "select group_concat(id || ' ' || coalesce(closed_how, 'open'), ', ') from task"); got != "1 done, 2 done" {
		t.Errorf("tasks after done -final: %q", got)
	}
}
