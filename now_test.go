package main

import (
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
	if got := prompt("what is a <task-notification>?"); !strings.Contains(got, back) {
		t.Errorf("a typed prompt that names a tag reads as the host's: %q", got)
	}
	// A scheduled prompt (cron, /loop): the host writes its row, turnOrigin "scheduled", before the hook runs.
	tr := filepath.Join(t.TempDir(), "s1.jsonl")
	os.WriteFile(tr, []byte(`{"type":"user","isMeta":true,"turnOrigin":"scheduled","message":{"role":"user","content":"revisá el correo"}}`+"\n"+
		`{"type":"queue-operation"}`+"\n"), 0o644)
	sched := func(text string) string {
		return smHook(t, hookInput{Event: "UserPromptSubmit", SessionID: "s1", Cwd: filepath.Dir(dbPath), Transcript: tr, Prompt: text}, dbPath, false)
	}
	if got := sched("revisá el correo"); strings.Contains(got, back) {
		t.Errorf("a scheduled prompt says the user is back: %q", got)
	}
	if got := sched("ya volví"); !strings.Contains(got, back) {
		t.Errorf("a typed prompt after a scheduled one does not say the user is back: %q", got)
	}
	rzEvent(t, db, "s1", 3, "2026-11-21T11:40:00Z", "user", "steering", "sigue")
	if got := prompt("otra"); strings.Contains(got, back) {
		t.Errorf("a prompt 20 minutes after the last one says the user is back: %q", got)
	}
}
