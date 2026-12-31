//go:build !windows

package main

import (
	"strings"
	"testing"
	"time"
)

// Task 163 (SPEC C2): a check before the call that fails on its own just before the limit, while a child it left in
// the background still holds the output, blocks the call; it was not cut. One the limit really stops still does not
// block (TestCheckBeforeScopeAndLimit).
func TestCheckThatFailedBeforeTheLimitBlocks(t *testing.T) {
	old := checkLimit
	checkLimit = 2 * time.Second
	defer func() { checkLimit = old }()
	// the shell exits 1 at 1 s; its child keeps the pipe open past the limit, so the wait ends after it
	cs := []check{{Name: "late", On: "Bash", Run: "(sleep 4 &); sleep 1; echo refused; exit 1", Before: true}}
	got := runChecks(storeOf(nil), hookInput{SessionID: "s", ToolName: "Bash", ToolInput: []byte(`{"command":"x"}`), Cwd: t.TempDir()}, cs, runShell)
	if !strings.Contains(got, `"late" failed`) || strings.Contains(got, "was not run") {
		t.Errorf("a check that failed before the limit is taken as cut:\n%s", got)
	}
}

// Review 43f36a0f9052a3db: a check that passed while a child it left holds the output past WaitDelay passed.
func TestCheckThatPassedWithAChildLeftPasses(t *testing.T) {
	cs := []check{{Name: "ok", On: "Bash", Run: "(sleep 5 &); exit 0", Before: true}}
	got := runChecks(storeOf(nil), hookInput{SessionID: "s", ToolName: "Bash", ToolInput: []byte(`{"command":"x"}`), Cwd: t.TempDir()}, cs, runShell)
	if got != "" {
		t.Errorf("a check that exited 0 is reported:\n%s", got)
	}
}
