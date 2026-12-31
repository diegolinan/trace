package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Task 196 (SPEC Y2e): a hook run that panics still leaves its line, with error true; every line carries out_chars
// and error, a silent run's as 0 and false.
func TestHookTimeLineForAPanicAndASilentRun(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldBackup, oldIn, oldHome := hookBackup, os.Stdin, activeHome // parseArgs sets activeHome: later tests read it
	t.Cleanup(func() { hookBackup, os.Stdin, activeHome = oldBackup, oldIn, oldHome })
	hookBackup = func(hookInput, string, []string) { panic("boom") }
	in := filepath.Join(t.TempDir(), "in.json")
	mmWrite(t, in, `{"hook_event_name":"Stop","session_id":"s","cwd":"`+filepath.ToSlash(home)+`"}`)
	f, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	os.Stdin = f
	o, err := parseArgs("hook", []string{"-home", home})
	if err != nil {
		t.Fatal(err)
	}
	runHook(o)
	times := filepath.Join(healthDir(home), "hooktimes.jsonl")
	b, err := os.ReadFile(times)
	if err != nil || !strings.Contains(string(b), `"event":"Stop"`) || !strings.Contains(string(b), `"error":true`) {
		t.Fatalf("a panicking run's line: %q (%v)", b, err)
	}
	if !strings.Contains(string(b), `"out_chars":0`) {
		t.Errorf("a panic before any output: %q", b)
	}
	os.Remove(times)
	logHookTime(home, hookInput{Event: "Stop", Cwd: home}, "claude-code", "", time.Now(), "", false)
	if b, _ := os.ReadFile(times); !strings.Contains(string(b), `"out_chars":0`) || !strings.Contains(string(b), `"error":false`) {
		t.Errorf("a silent run's line: %q", b)
	}
}
