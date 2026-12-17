package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SPEC A11: a new session and a compacted one are told the local time and its zone, with nothing to run.
func TestSessionKnowsTheTime(t *testing.T) {
	smKeepCfg(t)
	cfg.Reinject = nil
	now := time.Date(2026, 12, 3, 7, 41, 0, 0, time.UTC)
	old := clockNow
	clockNow = func() time.Time { return now }
	t.Cleanup(func() { clockNow = old })
	want := "Now: " + showAt(now, time.Local) + ", by this computer's clock"

	db := rzDB(t)
	cwd := t.TempDir()
	// SPEC U9: install tells the person to ask for this line, so a home with no session yet has it too, naming TRACE.
	var first strings.Builder
	if err := hookBlockWith(db, "new", "startup", projectRole(cwd), "claude-code", cwd, "", &first); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first.String(), want) || !strings.Contains(first.String(), "TRACE") {
		t.Errorf("first start block lacks %q naming TRACE:\n%s", want, first.String())
	}
	rzSession(t, db, "s", projectRole(cwd), cwd, "2026-11-10T10:00:00Z", "2026-11-10T11:00:00Z", 60)
	for _, host := range []string{"claude-code", "codex"} {
		var b strings.Builder
		if err := hookBlockWith(db, "new", "startup", projectRole(cwd), host, cwd, "", &b); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) {
			t.Errorf("%s start block lacks %q:\n%s", host, want, b.String())
		}
	}

	dbPath, _ := ruleNetStore(t, 0)
	// A11a: every prompt too, since the host stamps none; a tool call does not.
	if got := promptNow(hookInput{Event: "UserPromptSubmit"}); got != "Now: "+showAt(now, time.Local)+"." {
		t.Errorf("prompt's time: %q", got)
	}
	alarmPrompt(t, dbPath, "s1") // smHook checks that a prompt's output starts with it
	if got := smHook(t, hookInput{Event: "PostToolUse", SessionID: "s1", Cwd: cwd}, dbPath, false); strings.Contains(got, "Now: ") {
		t.Errorf("a tool call got the time: %q", got)
	}
	for _, host := range []string{"claude-code", "codex"} {
		var w strings.Builder
		if err := compactCard(hookInput{Event: "SessionStart", Source: "compact", SessionID: "s1"}, dbPath, "r", host, &w); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.String(), want) {
			t.Errorf("%s card after a compaction lacks %q: %q", host, want, w.String())
		}
	}
}

// SPEC A11b: a prompt the user typed 30 minutes or more after their previous one in this session says the user is
// back, so the agent asks again, whole, a question still unanswered (TRACE #121); a quicker prompt, the session's first,
// and a message from another session or agent do not.
func TestPromptSaysUserIsBack(t *testing.T) {
	smKeepCfg(t)
	cfg.Checks, cfg.Reinject, cfg.User = nil, nil, "Ana"
	old := clockNow
	clockNow = func() time.Time { return time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { clockNow = old })
	dbPath, db := ruleNetStore(t, 0)
	prompt := func(text string) string {
		return smHook(t, hookInput{Event: "UserPromptSubmit", SessionID: "s1", Cwd: filepath.Dir(dbPath), Prompt: text}, dbPath, false)
	}
	const back = "Ana writes again"
	if got := prompt("hola"); strings.Contains(got, back) {
		t.Errorf("the session's first prompt says the user is back: %q", got)
	}
	rzEvent(t, db, "s1", 1, "2026-11-21T10:45:00Z", "user", "prompt", "antes")
	rzEvent(t, db, "s1", 2, "2026-11-21T11:55:00Z", "relay", "relay", `<cross-session-message from="x">hi</cross-session-message>`)
	if got := prompt("ya volví"); !strings.Contains(got, back+", 75m after") || !strings.Contains(got, "ask it again") {
		t.Errorf("a prompt 75 minutes after the last one does not say the user is back: %q", got)
	}
	for _, s := range []string{`<cross-session-message from="x">hi</cross-session-message>`, `<agent-message from="a">done</agent-message>`,
		"<task-notification><task-id>x</task-id></task-notification>", "[[bridge-round:r1]] hacé esto", " "} {
		if got := prompt(s); strings.Contains(got, back) {
			t.Errorf("a message the user did not type says the user is back: %q", got)
		}
	}
	for _, s := range []string{"what is a <task-notification>?", "[1 prior /loop wakeup found nothing actionable; loop is healthy.]\nCambiemos de tema.",
		"[1 prior /loop wakeup found nothing actionable; loop is healthy.]"} { // the notice alone, no fire waiting: pasted
		if got := prompt(s); !strings.Contains(got, back) {
			t.Errorf("a typed prompt that names or quotes the host's reads as the host's: %q", got)
		}
	}
	// A scheduled prompt (cron, /loop): when the hook runs, the host has written the fire row, not the prompt's own row
	// (seen live).
	tr := filepath.Join(t.TempDir(), "s1.jsonl")
	write := func(rows ...string) {
		if err := os.WriteFile(tr, []byte(strings.Join(rows, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sched := func(text string) string {
		return smHook(t, hookInput{Event: "UserPromptSubmit", SessionID: "s1", Cwd: filepath.Dir(dbPath), Transcript: tr, Prompt: text}, dbPath, false)
	}
	typed := `{"type":"user","turnOrigin":"human","message":{"role":"user","content":"antes"}}`
	fireAt := func(at, id, p string) string { // each fire has its own uuid, whatever its words
		return `{"type":"system","subtype":"scheduled_task_fire","uuid":"` + id + `","timestamp":"` + at + `","content":"Running scheduled task (Nov 21 9:00am)","prompt":"` + p + `"}`
	}
	fireOf := func(id, p string) string { return fireAt("2026-11-21T11:59:58.5Z", id, p) } // 1.5 s before the hook
	rowOf := func(id, p string) string {
		return `{"type":"user","turnOrigin":"scheduled","scheduledFireId":"` + id + `","timestamp":"2026-11-21T11:59:59Z","message":{"role":"user","content":"` + p + `"}}`
	}
	queue := `{"type":"queue-operation","operation":"dequeue"}`
	write(typed, `{"type":"assistant"}`, fireOf("f1", "revisá el correo"), `{"type":"queue-operation","operation":"enqueue"}`, queue)
	if got := sched("revisá el correo"); strings.Contains(got, back) {
		t.Errorf("a scheduled prompt says the user is back: %q", got)
	}
	long := strings.Repeat("revisá el correo y contestá ", 12) // the fire row keeps only the first 200 characters
	write(typed, fireOf("f1", string([]rune(long)[:200])), queue)
	if got := sched(long); strings.Contains(got, back) {
		t.Errorf("a long scheduled prompt says the user is back: %q", got)
	}
	// The fire row makes each run of spaces and newlines one space before cutting, as Claude Code writes it (Codex).
	spaced := "    " + strings.Repeat("a", 198) + "\n\nb"
	write(typed, fireOf("f1", " "+strings.Repeat("a", 198)+" "), fireOf("f2", "Pasos: 1) tomá el aviso"), queue) // cut at 200, spaces kept
	for _, s := range []string{spaced, "Pasos:\n1) tomá el aviso"} {
		if got := sched(s); strings.Contains(got, back) {
			t.Errorf("a scheduled prompt with spaces and newlines says the user is back: %q", got)
		}
	}
	// Two crons fire back to back: the second's hook already sees the first's row (Codex).
	write(typed, fireOf("f1", "revisá el correo"), fireOf("f2", "mirá la agenda"), rowOf("f1", "revisá el correo"))
	if got := sched("mirá la agenda"); strings.Contains(got, back) {
		t.Errorf("the second of two crons fired together says the user is back: %q", got)
	}
	// A fire whose turn is done no longer covers the same words typed by the user, even when an earlier fire never got
	// its turn (Codex).
	write(typed, fireOf("f1", "mirá la agenda"), fireOf("f2", "revisá el correo"), queue, rowOf("f2", "revisá el correo"), `{"type":"assistant"}`)
	if got := sched("revisá el correo"); !strings.Contains(got, back) {
		t.Errorf("a typed prompt with a done fire's words does not say the user is back: %q", got)
	}
	// A fire whose turn never came does not cover a prompt the user typed, even one that begins with its words.
	write(typed, fireOf("f1", "revisá el correo"), queue)
	for _, s := range []string{"ya volví", "revisá el correo mañana"} {
		if got := sched(s); !strings.Contains(got, back) {
			t.Errorf("a typed prompt after an unfinished fire does not say the user is back: %q", got)
		}
	}
	// A shorter fire's words plus " b" are not that fire, even where the cut lands on the space (Codex).
	short := strings.Repeat("a", 199)
	write(typed, fireOf("f1", short), queue)
	if got := sched(short + " b"); !strings.Contains(got, back) {
		t.Errorf("a typed prompt longer than a waiting fire reads as that fire: %q", got)
	}
	// Two fires with the same words: the first's row leaves the second still waiting (Codex).
	write(typed, fireOf("f1", "revisá el correo"), fireOf("f2", "revisá el correo"), rowOf("f1", "revisá el correo"), `{"type":"assistant"}`)
	if got := sched("revisá el correo"); strings.Contains(got, back) {
		t.Errorf("the second of two fires with the same words says the user is back: %q", got)
	}
	// A typed turn after a fire means that fire never ran: its words typed later are the user's; a later fire still counts.
	write(typed, fireOf("f1", "revisá el correo"), queue, typed, `{"type":"assistant"}`, fireOf("f2", "mirá la agenda"), queue)
	if got := sched("revisá el correo"); !strings.Contains(got, back) {
		t.Errorf("an abandoned fire's words typed later do not say the user is back: %q", got)
	}
	if got := sched("mirá la agenda"); strings.Contains(got, back) {
		t.Errorf("a fire after a typed turn says the user is back: %q", got)
	}
	// With a /loop's fire waiting, text shaped like its notice, or the notice plus words, is still typed (Codex).
	write(typed, fireOf("f1", "/loop revisá el correo"), queue)
	for _, s := range []string{"[1 prior /loop wakeup found a regression; please rerun the tests.]",
		"[1 prior /loop wakeup found nothing actionable; loop is healthy.]\nCambiemos de tema."} {
		if got := sched(s); !strings.Contains(got, back) {
			t.Errorf("a typed prompt shaped like a /loop notice reads as one: %q", got)
		}
	}
	// The exact notice pasted while an ordinary cron waits is typed: only a /loop's fire makes it the host's (Codex).
	write(typed, fireOf("f1", "revisá el correo"), queue)
	if got := sched("[1 prior /loop wakeup found nothing actionable; loop is healthy.]"); !strings.Contains(got, back) {
		t.Errorf("a pasted /loop notice reads as an ordinary cron's: %q", got)
	}
	// A written scheduled row is this prompt only with this prompt's id: one cancelled before its reply is not (Codex).
	write(typed, fireOf("f1", "revisá el correo"), queue,
		`{"type":"user","turnOrigin":"scheduled","scheduledFireId":"f1","promptId":"p1","timestamp":"2026-11-21T11:59:59Z","message":{"role":"user","content":"revisá el correo"}}`)
	withID := func(id string) string {
		return smHook(t, hookInput{Event: "UserPromptSubmit", SessionID: "s1", Cwd: filepath.Dir(dbPath), Transcript: tr, Prompt: "revisá el correo", PromptID: id}, dbPath, false)
	}
	if got := withID("p1"); strings.Contains(got, back) {
		t.Errorf("a scheduled prompt whose row has its id says the user is back: %q", got)
	}
	if got := withID("p2"); !strings.Contains(got, back) {
		t.Errorf("a typed prompt with a cancelled scheduled row's words reads as it: %q", got)
	}
	// A cancelled scheduled row with no promptId does not take a prompt the hook gives an id (Codex).
	write(typed, `{"type":"user","turnOrigin":"scheduled","timestamp":"2026-11-21T11:59:59Z","message":{"role":"user","content":"revisá el correo"}}`)
	if got := withID("p2"); !strings.Contains(got, back) {
		t.Errorf("a typed prompt with an id reads as a scheduled row without one: %q", got)
	}
	// A fire written after this prompt's own typed row does not take it, even with the same words (Codex).
	write(typed, `{"type":"user","turnOrigin":"human","promptId":"p2","message":{"role":"user","content":"revisá el correo"}}`, fireOf("f1", "revisá el correo"))
	if got := withID("p2"); !strings.Contains(got, back) {
		t.Errorf("a typed prompt whose row is written reads as a later fire: %q", got)
	}
	// The same id holds even when the clock stepped back after the row was written (Codex).
	write(typed, `{"type":"user","turnOrigin":"scheduled","promptId":"p1","timestamp":"2026-11-21T13:00:00Z","message":{"role":"user","content":"revisá el correo"}}`)
	if got := withID("p1"); strings.Contains(got, back) {
		t.Errorf("a scheduled prompt whose row is stamped after now says the user is back: %q", got)
	}
	// The fire's row may be on disk already when the hook runs (Codex).
	write(typed, fireOf("f1", "revisá el correo"), queue, rowOf("f1", "revisá el correo"))
	if got := sched("revisá el correo"); strings.Contains(got, back) {
		t.Errorf("a scheduled prompt whose row is written already says the user is back: %q", got)
	}
	// A fire older than its window never ran: its words typed now are the user's (Codex).
	write(typed, fireAt("2026-11-21T11:00:00Z", "f1", "revisá el correo"), queue)
	if got := sched("revisá el correo"); !strings.Contains(got, back) {
		t.Errorf("an old fire's words typed now do not say the user is back: %q", got)
	}
	// A fire stamped a second after now (the clock stepped back) still counts (Codex).
	write(typed, fireAt("2026-11-21T12:00:01Z", "f1", "revisá el correo"), queue)
	if got := sched("revisá el correo"); strings.Contains(got, back) {
		t.Errorf("a fire a second ahead of the clock says the user is back: %q", got)
	}
	// A fire stamped an hour after now (the clock was set back) does not count (Codex).
	write(typed, fireAt("2026-11-21T13:00:00Z", "f1", "revisá el correo"), queue)
	if got := sched("revisá el correo"); !strings.Contains(got, back) {
		t.Errorf("a fire from the future covers a typed prompt: %q", got)
	}
	// A written scheduled row is matched on its whole words, with or without its fire in the tail (Codex).
	write(typed, rowOf("f9", "revisá el correo"))
	if got := sched("revisá el correo"); strings.Contains(got, back) {
		t.Errorf("a scheduled row with no fire in the tail says the user is back: %q", got)
	}
	if got := sched("revisá el correo y la agenda"); !strings.Contains(got, back) {
		t.Errorf("a typed prompt beginning with a written scheduled row's words reads as it: %q", got)
	}
	// A /loop wakeup notice while its fire waits is the host's.
	write(typed, fireOf("f1", "/loop revisá el correo"), queue)
	if got := sched("[2 prior /loop wakeups found nothing actionable; loop is healthy.]"); strings.Contains(got, back) {
		t.Errorf("a /loop wakeup says the user is back: %q", got)
	}
	// A /loop notice is Claude Code's; pasted into Codex it is typed (Codex).
	var w bytes.Buffer
	if err := ruleHook(hookInput{Event: "UserPromptSubmit", SessionID: "s1", Cwd: filepath.Dir(dbPath), Transcript: tr, // a fire waits
		Prompt: "[1 prior /loop wakeup found nothing actionable; loop is healthy.]"}, "r", "codex", dbPath, false, &w); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.String(), back) {
		t.Errorf("a /loop notice typed in Codex does not say the user is back: %q", w.String())
	}
	rzEvent(t, db, "s1", 3, "2026-11-21T11:40:00Z", "user", "steering", "sigue")
	if got := prompt("otra"); strings.Contains(got, back) {
		t.Errorf("a prompt 20 minutes after the last one says the user is back: %q", got)
	}
}
