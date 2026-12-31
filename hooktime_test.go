package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SPEC Y2e: every hook run appends one line of numbers to health/hooktimes.jsonl: the event, the whole run, each
// timed step and the characters printed; nothing of what was said, no session, no folder. A file past its cap starts
// over, the old one kept once.
func TestHookTimesAreLogged(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	p := filepath.Join(dir, "trace.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	hookSteps = map[string]float64{}
	t.Cleanup(func() { hookSteps = map[string]float64{} })
	start := time.Now().Add(-50 * time.Millisecond) // a hook can take under a millisecond on Windows (task 282)
	var w bytes.Buffer
	in := hookInput{Event: "UserPromptSubmit", SessionID: "secret-session", Cwd: dir, Prompt: "mi clave es hunter2"}
	if err := ruleHook(in, "r", "claude-code", p, false, &w); err != nil {
		t.Fatal(err)
	}
	logHookTime(home, in, "claude-code", "", start, w.String(), false)
	b, err := os.ReadFile(filepath.Join(healthDir(home), "hooktimes.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var got hookTiming
	if err := json.Unmarshal(bytes.TrimSpace(b), &got); err != nil {
		t.Fatalf("not one JSON line: %q", b)
	}
	if got.Event != "UserPromptSubmit" || got.MS < 50 || got.Out == 0 {
		t.Errorf("line %+v", got)
	}
	for _, step := range []string{"open", "tasks", "card", "back"} {
		if _, ok := got.Steps[step]; !ok {
			t.Errorf("step %q not timed: %v", step, got.Steps)
		}
	}
	for _, never := range []string{"secret-session", "hunter2", dir} {
		if strings.Contains(string(b), never) || strings.Contains(string(b), filepath.ToSlash(dir)) {
			t.Errorf("the line holds %q: %s", never, b)
		}
	}
	big := filepath.Join(healthDir(home), "hooktimes.jsonl")
	if err := os.WriteFile(big, make([]byte, hookTimesMax+1), 0o644); err != nil {
		t.Fatal(err)
	}
	logHookTime(home, hookInput{Event: "PostToolUse", Cwd: dir}, "claude-code", "", time.Now(), "", false)
	if st, err := os.Stat(big); err != nil || st.Size() > 1000 {
		t.Errorf("the file past its cap did not start over: %v %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(healthDir(home), "hooktimes.1.jsonl")); err != nil {
		t.Errorf("the old file was not kept: %v", err)
	}
	// a hook out of scope leaves no line (Codex review de50d7e0)
	os.RemoveAll(healthDir(home))
	cfg.Scope = scopeList(filepath.Join(t.TempDir(), "elsewhere"))
	t.Cleanup(func() { cfg.Scope = "" })
	logHookTime(home, hookInput{Event: "Stop", SessionID: "s1", Cwd: dir}, "claude-code", "", time.Now(), "x", false)
	if _, err := os.Stat(healthDir(home)); err == nil {
		t.Errorf("a hook out of scope wrote its timing")
	}
}

// Y2e (Codex review a34704fe): an event name TRACE does not listen to is written as unknown, never as given.
func TestHookTimeUnknownEvent(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	logHookTime(home, hookInput{Event: "password=hunter2", Cwd: dir}, "claude-code", "", time.Now(), "", false)
	b, _ := os.ReadFile(filepath.Join(healthDir(home), "hooktimes.jsonl"))
	if strings.Contains(string(b), "hunter2") || !strings.Contains(string(b), `"unknown"`) {
		t.Errorf("the line: %s", b)
	}
}
