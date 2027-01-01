package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Task 271 (SPEC A11a): a prompt's parts share a budget; a slow part leaves the time and the finished parts, and no
// reminder stays marked for a session that was not shown it.

// store271 is a store with n tasks due, each text long words, and its path.
func store271(t *testing.T, n int, words int) (*sql.DB, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "trace.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for i := 1; i <= n; i++ {
		mustExec(t, db, `insert into task(text, due, created_at) values (?, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			strings.TrimSpace(strings.Repeat("palabra ", words)))
	}
	return db, p
}

// budget271 shortens the prompt's time for one test and clears what a cut leaves behind.
func budget271(t *testing.T, d time.Duration) {
	old, oldAll := promptBudget, hookBudget
	promptBudget, hookBudget = d, 5*time.Second
	t.Cleanup(func() {
		promptBudget, hookBudget = old, oldAll
		hookStepsMu.Lock()
		hookCut, hookSteps = "", map[string]float64{}
		hookStepsMu.Unlock()
	})
}

func prompt271(session string) hookInput {
	return hookInput{Event: "UserPromptSubmit", SessionID: session, Cwd: os.TempDir(), Prompt: "hola"}
}

// firstWrite is a writer that notes when it was first written to.
type firstWrite struct {
	bytes.Buffer
	at time.Time
}

func (w *firstWrite) Write(p []byte) (int, error) {
	if w.at.IsZero() {
		w.at = time.Now()
	}
	return w.Buffer.Write(p)
}

// Criterion 2: the net stalls after the tasks part ended; the prompt still gets the time and the reminder within the
// budget, the reminder stays named (it was shown), and the timing line names the net.
func TestPromptTimeRunsOutInTheNet(t *testing.T) {
	budget271(t, 2*time.Second) // room for the tasks part on a busy machine; the net never ends before the cleanup
	db, p := store271(t, 1, 3)
	release := make(chan struct{})
	old := beforeNet
	beforeNet = func() { <-release }
	t.Cleanup(func() { close(release); beforeNet = old })
	home := t.TempDir()
	in := prompt271("s1")
	var w firstWrite
	start := time.Now()
	err := ruleHook(in, "r", "claude-code", p, false, &w)
	if err != nil || !strings.Contains(w.String(), "Now: ") || !strings.Contains(w.String(), "Reminder for") {
		t.Fatalf("the prompt lost its time or its reminder: %v %q", err, w.String())
	}
	if took := w.at.Sub(start); took > 3*time.Second {
		t.Errorf("the output left after %v with 2 s for the parts", took)
	}
	logHookTime(home, in, "claude-code", "", start, w.String(), false)
	if b, _ := os.ReadFile(filepath.Join(healthDir(home), "hooktimes.jsonl")); !strings.Contains(string(b), `"cut":"net"`) {
		t.Errorf("the timing line does not name the part cut: %s", b)
	}
	if n := mutStr(t, db, `select count(*) from task_named where task_id = 1 and session_id = 's1'`); n != "1" {
		t.Errorf("a reminder shown is not named: %s", n)
	}
}

// Criterion 3: the tasks part itself is cut after its claim committed and before naming; once the hook returns, the
// task is neither claimed nor named, and the next prompt of the same session says it.
func TestPromptCutInTheTasksGivesBackTheClaim(t *testing.T) {
	budget271(t, 200*time.Millisecond)
	db, p := store271(t, 1, 3)
	old := beforeNaming
	beforeNaming = func(*sql.DB) { time.Sleep(700 * time.Millisecond) }
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	beforeNaming = old
	if strings.Contains(w.String(), "Reminder for") {
		t.Fatalf("a part cut was printed: %q", w.String())
	}
	if got := mutStr(t, db, `select (announced_at is null) || ' ' || (select count(*) from task_named) from task where id = 1`); got != "1 0" {
		t.Errorf("after the cut the task is %q (unclaimed, namings), want \"1 0\"", got)
	}
	hookStepsMu.Lock()
	hookCut = ""
	hookStepsMu.Unlock()
	w.Reset()
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil || !strings.Contains(w.String(), "Reminder for") {
		t.Errorf("the next prompt of the session did not say it: %v %q", err, w.String())
	}
}

// Criterion 3: reminders past the 9500-character clip are given back and come at the next prompts; every reminder is
// said whole once, and none is named without having been shown whole.
func TestPromptClipGivesBackTheRest(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 40, 60)
	said := map[string]int{}
	for i := 0; i < 10 && len(said) < 40; i++ {
		var w bytes.Buffer
		if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
			t.Fatal(err)
		}
		var out struct {
			H struct {
				C string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal(w.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		text := withoutNow(t, "UserPromptSubmit", out.H.C)
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "Reminder for") && strings.Contains(l, "run ") && !strings.HasSuffix(l, "…") {
				said[strings.SplitN(l, ":", 3)[1]]++
			}
		}
		named := mutStr(t, db, `select count(*) from task_named where session_id = 's1'`)
		if named != strconv.Itoa(len(said)) {
			t.Fatalf("prompt %d: %s tasks named, %d said whole", i+1, named, len(said))
		}
	}
	if len(said) != 40 {
		t.Errorf("%d of 40 reminders were said", len(said))
	}
	for k, n := range said {
		if n != 1 {
			t.Errorf("%s was said %d times", k, n)
		}
	}
}

// failWrite is a writer that writes nothing and fails, after running then (if set).
type failWrite struct{ then func() }

func (w failWrite) Write(p []byte) (int, error) {
	if w.then != nil {
		w.then()
	}
	return 0, errors.New("the pipe is closed")
}

// Criterion 3: output that never left gives back the naming and the claim; the next prompt says the reminder.
func TestPromptFailedWriteGivesBack(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 1, 3)
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, failWrite{}); err == nil {
		t.Fatal("a failed write was no error")
	}
	if got := mutStr(t, db, `select (announced_at is null) || ' ' || (select count(*) from task_named) from task where id = 1`); got != "1 0" {
		t.Errorf("after a failed write the task is %q (unclaimed, namings), want \"1 0\"", got)
	}
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil || !strings.Contains(w.String(), "Reminder for") {
		t.Errorf("the next prompt did not say it: %v %q", err, w.String())
	}
}

// Codex, advise trace-271d: while the output fails, a task at clears the delivery and a prompt of the same session
// names the new one; giving back the old naming and claim leaves the new ones.
func TestGiveBackLeavesANewerDelivery(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 1, 3)
	again := func() {
		mustExec(t, db, `update task set announced_at = null, told_at = null, fire_state = null, fire_session = null, fire_reason = null,
			holds = 0, marker = null where id = 1`)
		mustExec(t, db, `delete from task_named where task_id = 1`)
		if lines, err := nameUntold(db, "s1"); err != nil || len(lines) != 1 {
			t.Errorf("the new delivery was not named: %v %q", err, lines)
		}
	}
	ruleHook(prompt271("s1"), "r", "claude-code", p, false, failWrite{then: again})
	if got := mutStr(t, db, `select (announced_at is not null) || ' ' || (select count(*) from task_named where session_id = 's1') from task where id = 1`); got != "1 1" {
		t.Errorf("the newer delivery is %q (claimed, named), want \"1 1\"", got)
	}
}

// Once per session holds for two prompts of it at once: the reminder is said once.
func TestTwoPromptsAtOnceSayAReminderOnce(t *testing.T) {
	budget271(t, 5*time.Second)
	_, p := store271(t, 1, 3)
	var wg sync.WaitGroup
	outs := make([]bytes.Buffer, 2)
	for i := range outs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ruleHook(prompt271("s1"), "r", "claude-code", p, false, &outs[i])
		}()
	}
	wg.Wait()
	if n := strings.Count(outs[0].String()+outs[1].String(), "Reminder for"); n != 1 {
		t.Errorf("the reminder was said %d times", n)
	}
}

// clipAt keeps whole characters and says how many bytes it kept.
func TestClipAtKeepsWholeCharacters(t *testing.T) {
	s, n := clipAt("añb", 2) // ñ is bytes 1-2
	if s != "a…" || n != 1 {
		t.Errorf("clipAt = %q, %d", s, n)
	}
	if s, n := clipAt("abc", 5); s != "abc" || n != 3 {
		t.Errorf("clipAt of a short text = %q, %d", s, n)
	}
}

// A short write with no error is still an error for the hook's output.
type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestStdoutTeeShortWrite(t *testing.T) {
	out := stdoutTee{w: shortWriter{}}
	if _, err := out.Write([]byte("abcd")); !errors.Is(err, io.ErrShortWrite) || out.printed.String() != "ab" || out.err == nil {
		t.Errorf("a short write: err %v, printed %q", err, out.printed.String())
	}
}

// Codex review ccfa9d8052c11c63: a reminder longer than the whole output keeps its task and its command and fits,
// so it is said and named at once, and the one after it at the next prompt, not clipped and given back on every prompt.
func TestLongReminderDoesNotHoldBackTheRest(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 2, 3)
	mustExec(t, db, `update task set text = ? where id = 1`, strings.Repeat("larga ", 2500))
	for i, want := range []string{"task told 1 trace-alarm:1:", "task told 2 trace-alarm:2:"} {
		var w bytes.Buffer
		if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.String(), want) {
			t.Errorf("prompt %d lacks %q: %q", i+1, want, w.String()[:min(200, w.Len())])
		}
		if n := mutStr(t, db, `select count(*) from task_named where session_id = 's1'`); n != strconv.Itoa(i+1) {
			t.Errorf("%s reminders named after prompt %d", n, i+1)
		}
	}
}

// Codex review ccfa9d8052c11c63: a part that panics after the tasks were named prints nothing, so they give back
// their marks before the panic goes on to failOpen.
func TestPanicAfterTheTasksGivesBack(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 1, 3)
	old := beforeNet
	beforeNet = func() { panic("boom") }
	t.Cleanup(func() { beforeNet = old })
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		ruleHook(prompt271("s1"), "r", "claude-code", p, false, &bytes.Buffer{})
	}()
	if got := mutStr(t, db, `select (announced_at is null) || ' ' || (select count(*) from task_named) from task where id = 1`); got != "1 0" {
		t.Errorf("after the panic the task is %q (unclaimed, namings), want \"1 0\"", got)
	}
}

// advise trace-271e: a reminder that fits the output by itself is never shortened, its note included.
func TestReminderThatFitsStaysWhole(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 1, 3)
	mustExec(t, db, `update task set text = ? where id = 1`, strings.Repeat("media ", 700)+"fin del texto")
	mustExec(t, db, `insert into task_note(task_id, text, added_at) values (1, ?, '2026-01-01T00:00:00Z')`, strings.Repeat("nota ", 100)+"fin de la nota")
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	if s := w.String(); !strings.Contains(s, "fin del texto") || !strings.Contains(s, "fin de la nota") || strings.Contains(s, "…") {
		t.Errorf("a reminder of about 5,000 bytes was shortened: %q", tail271(s, 300))
	}
}

// fitReminder keeps the command and, when it has to cut, as much of the note as half its room.
func TestFitReminderKeepsTheCommand(t *testing.T) {
	told := "; once Ana is told, run trace task told 1 trace-alarm:1:0123456789abcdef"
	line := "Reminder for Ana: task 1: " + strings.Repeat("x", 12000) + told + "; " + strings.Repeat("n", 12000)
	got := fitReminder(line, told, 9000)
	if len(got) > 9000 || !strings.Contains(got, told) || !strings.HasPrefix(got, "Reminder for Ana: task 1: ") {
		t.Errorf("fitReminder: %d bytes, command kept %v", len(got), strings.Contains(got, told))
	}
	if short := "Reminder for Ana: task 1: x" + told + "; a note"; fitReminder(short, told, 9000) != short {
		t.Error("a short reminder was changed")
	}
}

// Codex review 5039c3aa57140d28: a reminder of 9,100 bytes fits the output after the time, so it stays whole.
func TestReminderUpToTheRoomLeftStaysWhole(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 1, 3)
	mustExec(t, db, `update task set text = ? where id = 1`, strings.Repeat("y", 8900)+" fin del texto")
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	if s := w.String(); !strings.Contains(s, "fin del texto") || strings.Contains(s, "…") {
		t.Errorf("a reminder that fits was shortened: %q", tail271(s, 200))
	}
}

// Codex review 5039c3aa57140d28: session A claims a reminder, session B names it, A's output fails; A's next prompt
// says it (its delivery no longer counts as made into A).
func TestFailedWriteAfterAnotherSessionNamedIt(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 1, 3)
	other := func() {
		if lines, err := nameUntold(db, "s2"); err != nil || len(lines) != 1 {
			t.Errorf("session s2 did not name it: %v %q", err, lines)
		}
	}
	ruleHook(prompt271("s1"), "r", "claude-code", p, false, failWrite{then: other})
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil || !strings.Contains(w.String(), "Reminder for") {
		t.Errorf("s1's next prompt did not say it: %v %q", err, w.String())
	}
}

// Codex review 37caaa62f1a66ef6: A claims, B names, both writes fail, A gives back first (the claim is withdrawn from
// A, B's naming stays), then B gives back its naming. No session has it delivered or named, so the next prompt of
// either session names it: it is not lost.
func TestBothWritesFailTheReminderStillComes(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 1, 3)
	var b reminders
	other := func() {
		var err error
		if b, err = nameReminders(context.Background(), db, "s2", time.Time{}, 0); err != nil || len(b.lines) != 1 {
			t.Errorf("session s2 did not name it: %v %q", err, b.lines)
		}
	}
	ruleHook(prompt271("s1"), "r", "claude-code", p, false, failWrite{then: other}) // A gives back first
	if err := b.takeBack(context.Background(), db, false); err != nil {          // then B
		t.Fatal(err)
	}
	// nobody received it: the claim is free again, so the alarm can fire it with no prompt (Codex review a8edfd814524b560)
	if got := mutStr(t, db, `select (announced_at is null) || ' ' || coalesce(fire_state, 'none') from task where id = 1`); got != "1 none" {
		t.Errorf("after both gave back the task is %q (unclaimed, state), want \"1 none\"", got)
	}
	for _, s := range []string{"s1", "s2"} {
		var w bytes.Buffer
		if err := ruleHook(prompt271(s), "r", "claude-code", p, false, &w); err != nil || !strings.Contains(w.String(), "Reminder for") {
			t.Errorf("%s's next prompt did not say it: %v %q", s, err, w.String())
		}
	}
}

// Codex review 53fc5ca337e4cd36, advise trace-271h: after a cut, the tasks part reads no further task's waiting and
// note, so it gives its claims back in time; only the task being read then ends first.
func TestCutStopsReadingTasks(t *testing.T) {
	budget271(t, 200*time.Millisecond)
	db, p := store271(t, 3, 3)
	var mu sync.Mutex
	read := 0
	old := beforeEnrich
	beforeEnrich = func(int64) {
		mu.Lock()
		read++
		first := read == 1
		mu.Unlock()
		if first {
			time.Sleep(500 * time.Millisecond)
		}
	}
	t.Cleanup(func() { beforeEnrich = old })
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	n := read
	mu.Unlock()
	if n != 1 {
		t.Errorf("%d tasks read after the cut, want only the one being read", n)
	}
	if got := mutStr(t, db, `select count(*) from task where announced_at is not null`); got != "0" {
		t.Errorf("%s claims left after the cut", got)
	}
}

// Codex review 17d1864c6a80c828, advise trace-271k: giving back, opening the store included, stays within the hook's
// 8 s, after a failed write and before a part's panic goes on; a store that stalls then does not make the host drop
// what was written. giveBackBy and promptHook read openGiveBack and
// beforeNet before any worker starts, so restoring them (in Cleanup, even after a failure) races with no worker left
// running (Codex publish review trace-ef21178b35b0-2d09354c870d, advise trace-271ze to 271zg).
func TestGiveBackStaysWithinTheHooksTime(t *testing.T) {
	for _, panics := range []bool{false, true} {
		budget271(t, 5*time.Second)
		hookBudget = 700 * time.Millisecond
		_, p := store271(t, 1, 3)
		release := make(chan struct{})
		old, oldNet := openGiveBack, beforeNet
		t.Cleanup(func() { close(release); openGiveBack, beforeNet = old, oldNet })
		openGiveBack = func(string) (*sql.DB, error) { <-release; return nil, errors.New("stalled") }
		if panics {
			beforeNet = func() { panic("boom") }
		}
		// run here, not in a goroutine of the test's: nothing of the test is left running when Cleanup restores the
		// seams; a hook that hangs is ended by go test's own timeout (advise trace-271zh)
		start := time.Now()
		r := func() (r any) {
			defer func() { r = recover() }()
			ruleHook(prompt271("s1"), "r", "claude-code", p, false, failWrite{})
			return nil
		}()
		if took := time.Since(start); took > 2*time.Second || panics != (r != nil) {
			t.Errorf("panics %v: the hook took %v with 0.7 s for all its work, raised %v", panics, took, r)
		}
	}
}

// advise trace-271n: reminders slow to complete still get through, the first ones at each prompt, instead of the whole
// tasks part being cut on every prompt: near the end of the parts' time no further one is completed, those done are
// said, and the rest are given back for the next prompt.
func TestSlowRemindersStillGetThrough(t *testing.T) {
	// 700 ms: the first already ends past the soft end (600 ms); 500 ms: a second would start before it and end past
	// the 800 ms cut (advise trace-271o)
	for _, each := range []time.Duration{700 * time.Millisecond, 500 * time.Millisecond} {
		budget271(t, 800*time.Millisecond) // the tasks part stops completing reminders 600 ms in
		db, p := store271(t, 3, 3)
		old := beforeEnrich
		beforeEnrich = func(int64) { time.Sleep(each) }
		for i := 1; i <= 3; i++ {
			var w bytes.Buffer
			if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(w.String(), "Reminder for"); n != 1 {
				t.Errorf("%v each: prompt %d said %d reminders, want 1", each, i, n)
			}
			if got := mutStr(t, db, `select count(*) from task_named where session_id = 's1'`); got != strconv.Itoa(i) {
				t.Errorf("%v each: after prompt %d, %s reminders named", each, i, got)
			}
			hookStepsMu.Lock()
			hookCut = ""
			hookStepsMu.Unlock()
		}
		beforeEnrich = old
	}
}

// Codex review df8498001fe8776a: the only reminder completed is closed meanwhile, so the tasks part says nothing; the
// claims it deferred are still given back, and the next prompt of the session says the next reminder.
func TestDeferredClaimsGivenBackWhenNothingIsSaid(t *testing.T) {
	budget271(t, 2*time.Second) // soft end at 1.5 s; the hard cut at 2 s leaves the part room to end on its own
	db, p := store271(t, 2, 3)
	old := beforeEnrich
	beforeEnrich = func(id int64) {
		if id == 1 {
			mustExec(t, db, `update task set closed_at = '2026-01-01T00:00:00Z' where id = 1`)
			time.Sleep(1600 * time.Millisecond) // past the soft end: task 2 is deferred
		}
	}
	t.Cleanup(func() { beforeEnrich = old })
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil || strings.Contains(w.String(), "Reminder for") {
		t.Fatalf("a reminder was said: %v %q", err, w.String())
	}
	if wasCut() { // the give-back must come from the part's own result, not from a cut (advise trace-271q)
		t.Fatal("the tasks part was cut; the test did not reach the case")
	}
	if got := mutStr(t, db, `select announced_at is null from task where id = 2`); got != "1" {
		t.Errorf("the deferred claim of task 2 was kept with nothing said")
	}
	beforeEnrich = old
	w.Reset()
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil || !strings.Contains(w.String(), "task told 2 ") {
		t.Errorf("the next prompt did not say task 2: %v %q", err, w.String())
	}
}

// Codex publish review trace-ef21178b35b0-99273c002b1d: the tasks part itself panics after its claim committed; its
// claims are given back before the panic goes on, so the next prompt of the session says the reminder.
func TestPanicInTheTasksGivesBack(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 1, 3)
	old := beforeEnrich
	beforeEnrich = func(int64) { panic("boom") }
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not reach the caller")
			}
		}()
		ruleHook(prompt271("s1"), "r", "claude-code", p, false, &bytes.Buffer{})
	}()
	beforeEnrich = old
	if got := mutStr(t, db, `select (announced_at is null) || ' ' || (select count(*) from task_named) from task where id = 1`); got != "1 0" {
		t.Errorf("after the panic the task is %q (unclaimed, namings), want \"1 0\"", got)
	}
}

// advise trace-271s, Codex publish review trace-ef21178b35b0-3126292a73c5: a first reminder exactly as long as the room
// after the time, with a long note, and another reminder after it, is said whole, note included, and named at the
// first prompt; the second, which no longer fits, is not printed at all (no "…" anywhere) and is said at the next.
func TestReminderFillingTheRoomIsSaid(t *testing.T) {
	budget271(t, 5*time.Second)
	note := strings.Repeat("nota ", 400) + "fin de la nota"
	probe, _ := store271(t, 1, 3)
	mustExec(t, probe, `update task set text = 'x' where id = 1`)
	mustExec(t, probe, `insert into task_note(task_id, text, added_at) values (1, ?, '2026-01-01T00:00:00Z')`, note)
	r, err := nameReminders(context.Background(), probe, "probe", time.Time{}, 0)
	if err != nil || len(r.lines) != 1 {
		t.Fatal(err, r.lines)
	}
	overhead := len(r.lines[0]) - 1
	room := outMax - len(promptNow(prompt271("s1"))) - len("\n\n")
	db, p := store271(t, 2, 3)
	mustExec(t, db, `update task set text = ? where id = 1`, strings.Repeat("x", room-overhead))
	mustExec(t, db, `insert into task_note(task_id, text, added_at) values (1, ?, '2026-01-01T00:00:00Z')`, note)
	for i, want := range []string{"task told 1 trace-alarm:1:", "task told 2 trace-alarm:2:"} {
		var w bytes.Buffer
		if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.String(), want) {
			t.Errorf("prompt %d lacks %q", i+1, want)
		}
		if i == 0 && (!strings.Contains(w.String(), `fin de la nota\"`) || strings.Contains(w.String(), "…")) {
			t.Errorf("the first reminder was not said whole, or something was clipped: %q", tail271(w.String(), 120))
		}
		if got := mutStr(t, db, `select count(*) from task_named where session_id = 's1'`); got != strconv.Itoa(i+1) {
			t.Errorf("after prompt %d, %s reminders named", i+1, got)
		}
	}
}

// Codex publish review trace-ef21178b35b0-81431531de54: a single reminder exactly as long as the room, with nothing
// after it, fits whole.
func TestLastReminderKeepsTheWholeRoom(t *testing.T) {
	budget271(t, 5*time.Second)
	probe, _ := store271(t, 1, 3)
	mustExec(t, probe, `update task set text = 'x' where id = 1`)
	r, err := nameReminders(context.Background(), probe, "probe", time.Time{}, 0)
	if err != nil || len(r.lines) != 1 {
		t.Fatal(err, r.lines)
	}
	room := outMax - len(promptNow(prompt271("s1"))) - len("\n\n")
	db, p := store271(t, 1, 3)
	mustExec(t, db, `update task set text = ? where id = 1`, strings.Repeat("x", room-(len(r.lines[0])-1))) // exactly room
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.String(), "…") || mutStr(t, db, `select count(*) from task_named`) != "1" {
		t.Errorf("a reminder that fits the room was shortened or not named: %q", tail271(w.String(), 150))
	}
}

// tail271 is the last n bytes of s, or all of it when shorter, for a failure message.
func tail271(s string, n int) string { return s[max(0, len(s)-n):] }

// Codex publish review trace-ef21178b35b0-56932f7499d8: when the prompt's time is already out before a part starts
// (the run spent it before the parts), the part is not started at all: no claim, the time is printed, the timing
// line names the part; the timing shows it never ran.
func TestNoPartStartsOnceTheTimeIsOut(t *testing.T) {
	budget271(t, 300*time.Millisecond)
	db, p := store271(t, 1, 3)
	var mu sync.Mutex
	started := 0
	old := beforeEnrich
	beforeEnrich = func(int64) { mu.Lock(); started++; mu.Unlock() }
	hookStart = time.Now().Add(-time.Second) // the run began a second ago
	hookStepsMu.Lock()
	hookSteps = map[string]float64{}
	hookStepsMu.Unlock()
	t.Cleanup(func() { beforeEnrich, hookStart = old, time.Time{} })
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil || !strings.Contains(w.String(), "Now: ") {
		t.Fatalf("the prompt lost its time: %v %q", err, w.String())
	}
	time.Sleep(300 * time.Millisecond) // a part started anyway would have ended, and been timed, by now
	mu.Lock()
	n := started
	mu.Unlock()
	hookStepsMu.Lock()
	where := hookCut
	_, ran := hookSteps["tasks"] // a part started is timed even when it does nothing (advise trace-271w)
	hookStepsMu.Unlock()
	if ran || n != 0 || where != "tasks" || mutStr(t, db, `select count(*) from task where announced_at is not null`) != "0" {
		t.Errorf("a part started with the time out: timed %v, %d tasks read, cut at %q", ran, n, where)
	}
}

// Codex review ece0de63766f2d50: a prompt whose run used all its time still gives its heartbeat and timing line half a
// second; otherwise what is left of the 8 s.
func TestHealthWaitHasAFloor(t *testing.T) {
	budget271(t, 5*time.Second)
	if d := healthWait(time.Now().Add(-time.Minute)); d != healthFloor {
		t.Errorf("with the time used up the health writes get %v, want %v", d, healthFloor)
	}
	if d := healthWait(time.Now()); d < 4*time.Second {
		t.Errorf("at the start of a run the health writes get %v, want what is left of the 5 s", d)
	}
}

// Codex publish review trace-ef21178b35b0-4108bf3480fb: a clip inside the second reminder's note, after its told
// command, leaves the whole reminder out: its command is never printed while its marks are given back.
func TestClipInsideAReminderLeavesItOut(t *testing.T) {
	budget271(t, 5*time.Second)
	note := strings.Repeat("nota ", 400)
	probe, _ := store271(t, 2, 3)
	mustExec(t, probe, `update task set text = 'x' where id = 1`)
	mustExec(t, probe, `insert into task_note(task_id, text, added_at) values (2, ?, '2026-01-01T00:00:00Z')`, note)
	r, err := nameReminders(context.Background(), probe, "probe", time.Time{}, 0)
	if err != nil || len(r.lines) != 2 {
		t.Fatal(err, r.lines)
	}
	room := outMax - len(promptNow(prompt271("s1"))) - len("\n\n")
	first := room - 1 - (len(r.lines[1]) - 1000) // the clip lands 1,000 bytes before the second's end, in its note
	db, p := store271(t, 2, 3)
	mustExec(t, db, `update task set text = ? where id = 1`, strings.Repeat("x", first-(len(r.lines[0])-1)))
	mustExec(t, db, `insert into task_note(task_id, text, added_at) values (2, ?, '2026-01-01T00:00:00Z')`, note)
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	s := w.String()
	if !strings.Contains(s, "task told 1 trace-alarm:1:") || strings.Contains(s, "task told 2") || strings.Contains(s, "nota nota") {
		t.Errorf("the clipped reminder was printed in part: %q", tail271(s, 200))
	}
	if got := mutStr(t, db, `select count(*) from task_named where session_id = 's1'`); got != "1" {
		t.Errorf("%s reminders named, want 1", got)
	}
}

// advise trace-271za (Codex publish review trace-ef21178b35b0-7cc695bb3384): a configured name longer than the whole
// output never keeps the reminders from being said (Codex review e9ee15bfe8c088ba): with the name clipped in the
// reminder, both come in the first prompt, each with its task and its command, and both are named.
func TestHugeUserNameDoesNotHoldBackReminders(t *testing.T) {
	budget271(t, 5*time.Second)
	was := cfg.User
	cfg.User = strings.Repeat("N", 12000)
	t.Cleanup(func() { cfg.User = was })
	db, p := store271(t, 2, 3)
	mustExec(t, db, `update task set text = 'tarea ' || id`)
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		task, told := fmt.Sprintf("tarea %d", i), fmt.Sprintf("task told %d trace-alarm:%d:", i, i)
		if !strings.Contains(w.String(), task) || !strings.Contains(w.String(), told) {
			t.Errorf("the prompt lacks %q or %q", task, told)
		}
	}
	if got := mutStr(t, db, `select count(*) from task_named where session_id = 's1'`); got != "2" {
		t.Errorf("%s reminders named, want 2", got)
	}
	// Codex publish review trace-ef21178b35b0-87f9f90f049f: an unreadable task's reminder uses the clipped name too
	mustExec(t, db, `insert into task(text, due, created_at) values ('x', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`)
	mustExec(t, db, `update task set self = 'not-a-bool' where id = 3`) // its row cannot be scanned
	w.Reset()
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.String(), "task 3 is due, but a stored value of it cannot be read") {
		t.Errorf("the unreadable task's reminder was left out: %q", tail271(w.String(), 200))
	}
}

// Redesign (advise trace-271r1): the tasks part knows its room before it names anything, so it stops reading tasks at
// the first reminder that does not fit, instead of reading them all and clipping afterwards.
func TestTasksStopAtTheFirstThatDoesNotFit(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 40, 80) // about 700 bytes each: 13 or so fit in the room
	var mu sync.Mutex
	read := 0
	old := beforeEnrich
	beforeEnrich = func(int64) { mu.Lock(); read++; mu.Unlock() }
	t.Cleanup(func() { beforeEnrich = old })
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	said := strings.Count(w.String(), "task told ")
	named := mutStr(t, db, `select count(*) from task_named where session_id = 's1'`)
	if said == 0 || said >= 40 || named != strconv.Itoa(said) || read > said+1 {
		t.Errorf("%d said, %s named, %d read: want every one read but the first that does not fit said and named", said, named, read)
	}
}

// fitLine fits a reminder to the whole room only when it is longer than it, keeping its told command, and says whether
// it fits then; one whose command alone is longer than the room does not fit at all.
func TestFitLine(t *testing.T) {
	told := "; run told-1"
	if l, ok := fitLine("short"+told, told, 100); !ok || l != "short"+told {
		t.Errorf("a short line changed: %q %v", l, ok)
	}
	long := strings.Repeat("w", 200) + told + strings.Repeat("n", 50)
	if l, ok := fitLine(long, told, 100); !ok || len(l) > 100 || !strings.Contains(l, told) {
		t.Errorf("a long line was not fitted with its command: %q %v", l, ok)
	}
	if _, ok := fitLine(strings.Repeat("w", 20)+told, told, 10); ok {
		t.Error("a line whose command alone is longer than the room fits")
	}
}

// advise trace-271r1: the unreadable tasks' lines take room too, and when naming fails the reminders said unnamed are
// only those that fit: either way nothing of the tasks is clipped.
func TestRoomHoldsForUnreadableAndFailedNaming(t *testing.T) {
	probe, _ := store271(t, 1, 3)
	mustExec(t, probe, `update task set text = 'x'`)
	r, err := nameReminders(context.Background(), probe, "probe", time.Time{}, 0)
	if err != nil || len(r.lines) != 1 {
		t.Fatal(err, r.lines)
	}
	room := outMax - len(promptNow(prompt271("s1"))) - len("\n\n")
	for _, failNaming := range []bool{false, true} {
		budget271(t, 5*time.Second)
		db, p := store271(t, 2, 3)
		// the first leaves 20 bytes of room: the unreadable second's line (about 90) does not fit after it
		mustExec(t, db, `update task set text = ? where id = 1`, strings.Repeat("x", room-20-(len(r.lines[0])-1)))
		mustExec(t, db, `update task set self = 'not-a-bool' where id = 2`)
		if failNaming {
			old := beforeNaming
			beforeNaming = func(d *sql.DB) { d.Exec(`drop table task_named`) }
			t.Cleanup(func() { beforeNaming = old })
		}
		var w bytes.Buffer
		if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
			t.Fatal(err)
		}
		if s := w.String(); strings.Contains(s, "…") || !strings.Contains(s, "task told ") {
			t.Errorf("naming fails %v: the tasks were clipped or none said: %q", failNaming, tail271(s, 200))
		}
	}
}

// Mutation run of 2027-01-01 (log271): the room counts a newline between lines, a limit of 0 is none, and a line
// exactly as long as what is left fits.
func TestRoomTake(t *testing.T) {
	r := room{max: 7}
	if !r.take("abc") || !r.take("abc") || r.take("") {
		t.Errorf("abc, newline, abc fill 7; nothing more fits: used %d", r.used)
	}
	if r := (room{max: 1}); r.take("ab") || !r.take("a") {
		t.Error("a limit of 1 takes a, not ab")
	}
	if r := (room{}); !r.take(strings.Repeat("x", 20000)) {
		t.Error("no limit refused a line")
	}
	if _, ok := fitLine("abcdef", "", 1); ok {
		t.Error("a line with no command to keep fits a room of 1")
	}
}

// Mutation run: nothing owed is nothing to give back, and giving back with no store open is a no-op, not a panic.
func TestNothingOwedNoStore(t *testing.T) {
	if (reminders{}).owesBack(true) || (reminders{}).owesBack(false) {
		t.Error("an empty naming owes something back")
	}
	if err := (reminders{claimed: map[int64]string{1: "m"}}).takeBack(context.Background(), nil, false); err != nil {
		t.Error(err)
	}
}

// Mutation run: two reminders whose bytes fit the room only without the newline between them: only the first is said
// and named, the second waits, and nothing is clipped.
func TestTheNewlineBetweenRemindersCounts(t *testing.T) {
	budget271(t, 5*time.Second)
	probe, _ := store271(t, 2, 3)
	mustExec(t, probe, `update task set text = 'x'`)
	r, err := nameReminders(context.Background(), probe, "probe", time.Time{}, 0)
	if err != nil || len(r.lines) != 2 {
		t.Fatal(err, r.lines)
	}
	room := outMax - len(promptNow(prompt271("s1"))) - len("\n\n")
	db, p := store271(t, 2, 3)
	// the second as probed; the first fills the rest but one byte, so together with the newline they pass it by one
	mustExec(t, db, `update task set text = 'x' where id = 2`)
	mustExec(t, db, `update task set text = ? where id = 1`, strings.Repeat("x", room-len(r.lines[1])-(len(r.lines[0])-1)))
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	s := w.String()
	if !strings.Contains(s, "task told 1 ") || strings.Contains(s, "task told 2 ") || strings.Contains(s, "…") ||
		mutStr(t, db, `select count(*) from task_named where session_id = 's1'`) != "1" {
		t.Errorf("want the first said and named, the second waiting, nothing clipped: %q", tail271(s, 150))
	}
}

// Mutation run: every unreadable task this call claimed is marked failed (the doctor shows it), and one closed between
// the read and the saying is not said.
func TestUnreadableMarkedAndClosedNotSaid(t *testing.T) {
	budget271(t, 5*time.Second)
	db, p := store271(t, 3, 3)
	mustExec(t, db, `update task set self = 'not-a-bool' where id in (2, 3)`)
	old := beforeNaming
	beforeNaming = func(d *sql.DB) { d.Exec(`update task set closed_at = '2026-01-01T00:00:00Z' where id = 3`) }
	t.Cleanup(func() { beforeNaming = old })
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	if got := mutStr(t, db, `select count(*) from task where id in (2, 3) and fire_state = 'failed'`); got != "2" {
		t.Errorf("%s of the 2 unreadable tasks marked failed", got)
	}
	if s := w.String(); !strings.Contains(s, "task 2 is due, but") || strings.Contains(s, "task 3 is due, but") {
		t.Errorf("want task 2's unreadable line, not task 3's (closed meanwhile): %q", tail271(s, 300))
	}
}

// Mutation run: the first reminder is read even when the soft end is already past as the tasks part starts.
func TestFirstReminderReadPastTheSoftEnd(t *testing.T) {
	budget271(t, 40*time.Second)
	hookBudget = time.Minute // the hook's own time far from over: its store is closed before it returns
	db, p := store271(t, 2, 3)
	// the soft end (30 s) is past, the parts' time (40 s) is not: 9 s left even on a slow runner (CI run 53174932213:
	// with the hook's time already out, the store's close outlived the test and its temp folder)
	hookStart = time.Now().Add(-31 * time.Second)
	t.Cleanup(func() { hookStart = time.Time{} })
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.String(), "task told 1 ") || mutStr(t, db, `select count(*) from task_named where session_id = 's1'`) != "1" {
		t.Errorf("the first reminder was not read past the soft end: %q", tail271(w.String(), 150))
	}
}

// Mutation run of checks.go: joinParts finds the reminders and where their block ends even with a part after them, and
// a tasks part with claims but nothing to say still hands over its claims; the time alone ends no block.
func TestJoinParts(t *testing.T) {
	rem := reminders{lines: []string{"r1"}, ids: []int64{1}}
	full, tasks, end := joinParts([]promptPart{{text: "Now"}, {text: "r1", tasks: rem}, {text: "card"}})
	if full != "Now\n\nr1\n\ncard" || len(tasks.lines) != 1 || end != len("Now\n\nr1") {
		t.Errorf("got %q, %v, %d", full, tasks.lines, end)
	}
	claims := reminders{claimed: map[int64]string{1: "m"}}
	if _, tasks, end := joinParts([]promptPart{{text: "Now"}, {tasks: claims}}); len(tasks.claimed) != 1 || end != 0 {
		t.Errorf("a tasks part with one claim and nothing to say: %v, %d", tasks.claimed, end)
	}
}

// Mutation run of checks.go: a clip right after a line's end puts the "…" on a line of its own; inside a line it is
// glued; an output that fits is whole.
func TestClipOutput(t *testing.T) {
	line := strings.Repeat("a", outMax)
	if text, kept := clipOutput(line + "\nb"); text != line+"\n…" || kept != outMax {
		t.Errorf("at a line's end: %q, %d", tail271(text, 5), kept)
	}
	if text, kept := clipOutput(line + "bb"); text != line+"…" || kept != outMax {
		t.Errorf("inside a line: %q, %d", tail271(text, 5), kept)
	}
	if text, kept := clipOutput("short"); text != "short" || kept != 5 {
		t.Errorf("a short output: %q, %d", text, kept)
	}
}

// Mutation run of checks.go: the soft end is at three quarters of the parts' time, so quick reminders that together take
// half of it are all said in one prompt.
func TestSoftEndAtThreeQuarters(t *testing.T) {
	budget271(t, 800*time.Millisecond) // soft end at 600 ms
	db, p := store271(t, 4, 3)
	old := beforeEnrich
	beforeEnrich = func(int64) { time.Sleep(100 * time.Millisecond) } // 4 of them: about 400 ms
	t.Cleanup(func() { beforeEnrich = old })
	var w bytes.Buffer
	if err := ruleHook(prompt271("s1"), "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	if got := mutStr(t, db, `select count(*) from task_named where session_id = 's1'`); got != "4" {
		t.Errorf("%s of 4 quick reminders said before the soft end", got)
	}
}
