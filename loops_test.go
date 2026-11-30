package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// lgHook answers one hook call of session sid as Claude Code's main session (agent "" ) and returns the context it
// added, checking the answer names the event received.
func lgHook(t *testing.T, in hookInput) string {
	t.Helper()
	var w bytes.Buffer
	if err := contextHook(in, "r", "claude-code", filepath.Join(t.TempDir(), "x.db"), true, &w); err != nil {
		t.Fatal(err)
	}
	if w.Len() == 0 {
		return ""
	}
	var out struct {
		Hook struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(w.Bytes(), &out); err != nil || out.Hook.Event != in.Event {
		t.Fatalf("%s answer %q: %v", in.Event, w.String(), err)
	}
	return out.Hook.Context
}

func lgFail(t *testing.T, sid, errText string) string {
	t.Helper()
	return lgHook(t, hookInput{Event: "PostToolUseFailure", SessionID: sid, ToolName: "Bash", Error: errText})
}

func lgTurn(t *testing.T, sid string) {
	t.Helper()
	lgHook(t, hookInput{Event: "UserPromptSubmit", SessionID: sid})
}

// SPEC W10: the same normalised failure 3 times among the turn's last 8 failures gives one line, once per turn.
func TestLoopGuard(t *testing.T) {
	smKeepCfg(t)
	oldHome, oldSpawn := activeHome, spawnImport
	t.Cleanup(func() { activeHome, spawnImport = oldHome, oldSpawn })
	spawned := 0
	spawnImport = func([]string, string) error { spawned++; return nil }
	activeHome = filepath.Join(t.TempDir(), "home")
	on := true
	cfg.User, cfg.Reinject, cfg.Checks, cfg.NudgeAfter, cfg.LoopGuard = "Ana", nil, nil, nil, &on

	compile := func(line int) string {
		return fmt.Sprintf("Exit code 1\n# trace\n./loops.go:%d:5: undefined: foo\n", line)
	}
	want := "trace: the same failure came back 3 times this turn: ./loops.go:12:5: undefined: foo. Try a materially different approach, or ask Ana."
	lgTurn(t, "s1")
	for i, line := range []int{12, 40, 41} {
		got := lgFail(t, "s1", compile(line))
		if i < 2 && got != "" {
			t.Fatalf("failure %d: %q", i+1, got)
		}
		if i == 2 && got != strings.Replace(want, "12:5", "41:5", 1) {
			t.Fatalf("the third, line numbers differing:\n got %q\nwant %q", got, strings.Replace(want, "12:5", "41:5", 1))
		}
	}
	if got := lgFail(t, "s1", compile(12)); got != "" {
		t.Fatalf("a fourth in the same turn: %q", got)
	}
	lgTurn(t, "s1")
	lgFail(t, "s1", compile(12))
	if got := lgFail(t, "s1", compile(12)); got != "" {
		t.Fatalf("a new turn did not reset the count: %q", got)
	}
	if got := lgFail(t, "s1", compile(12)); got != want {
		t.Fatalf("three in the new turn: %q", got)
	}
	if spawned != 0 {
		t.Errorf("a PostToolUseFailure started %d imports", spawned)
	}

	// only the last 8 failures of the turn count
	lgTurn(t, "s2")
	lgFail(t, "s2", compile(1))
	for i := range 6 {
		lgFail(t, "s2", fmt.Sprintf("Exit code 1\nother.go:%d:1: syntax error %c\n", i, 'a'+i))
	}
	lgFail(t, "s2", compile(2))
	if got := lgFail(t, "s2", compile(3)); got != "" {
		t.Fatalf("a third, the first of them 9 failures back: %q", got)
	}
	if got := lgFail(t, "s2", compile(4)); got == "" {
		t.Fatal("three among the last 8 gave nothing")
	}

	// none from a subagent or an interrupted call; none with the part off
	lgTurn(t, "s3")
	for range 3 {
		if lgHook(t, hookInput{Event: "PostToolUseFailure", SessionID: "s3", AgentID: "a1", ToolName: "Bash", Error: compile(1)}) != "" ||
			lgHook(t, hookInput{Event: "PostToolUseFailure", SessionID: "s3", ToolName: "Bash", Error: compile(1), IsInterrupt: true}) != "" {
			t.Fatal("a subagent's or an interrupted failure counted")
		}
	}
	if got := lgFail(t, "s3", compile(1)); got != "" {
		t.Fatalf("after subagent and interrupted failures, the session's first: %q", got)
	}
	cfg.LoopGuard = nil
	lgTurn(t, "s4")
	for range 3 {
		if got := lgFail(t, "s4", compile(1)); got != "" {
			t.Fatalf("with loops off: %q", got)
		}
	}
	cfg.LoopGuard = &on

	// false positives: the same test failing while the other errors change; a red run twice, then a pass; other digits
	lgTurn(t, "s5")
	for i := range 3 {
		red := fmt.Sprintf("Exit code 1\n--- FAIL: TestX (0.00s)\n    x_test.go:20: got %d, want 9\nFAIL\nFAIL\ttrace\t0.512s\n", i)
		if got := lgFail(t, "s5", red); got != "" {
			t.Fatalf("the same test, its error changing, run %d: %q", i+1, got)
		}
	}
	lgTurn(t, "s6")
	for i := range 3 {
		if got := lgFail(t, "s6", fmt.Sprintf("Exit code 1\nValueError: expected %d items\n", i)); got != "" {
			t.Fatalf("messages differing in other digits: %q", got)
		}
	}
	lgTurn(t, "s7")
	red := "Exit code 1\n--- FAIL: TestY (0.00s)\n    y_test.go:9: not yet\n"
	if lgFail(t, "s7", red) != "" || lgFail(t, "s7", red) != "" {
		t.Fatal("a deliberate red run")
	}

	// an output with no error line is not counted; parallel failures lose none
	lgTurn(t, "s8")
	for range 3 {
		if lgFail(t, "s8", "Exit code 2\nnothing to see\n") != "" {
			t.Fatal("an output with no error line counted")
		}
	}
	if exists(filepath.Join(activeHome, "nudge", "s8-loops")) {
		t.Error("an output with no error line was recorded")
	}
	lgTurn(t, "s9")
	var wg sync.WaitGroup
	var mu sync.Mutex
	lines := 0
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if lgFail(t, "s9", compile(i)) != "" {
				mu.Lock()
				lines++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if lines != 1 {
		t.Fatalf("parallel failures gave %d lines, want 1", lines)
	}
	b, _ := os.ReadFile(filepath.Join(activeHome, "nudge", "s9-loops"))
	if n := strings.Count(string(b), "\n"); n != 6 || strings.Contains(string(b), "undefined") {
		t.Fatalf("parallel failures recorded %d lines, want 6, and no error text:\n%s", n, b)
	}

	// before any turn key, in a new home, failures count under an empty one; the line is cut to 120 characters
	activeHome = filepath.Join(t.TempDir(), "fresh")
	long := "Exit code 1\nValueError: " + strings.Repeat("x", 200) + "\n"
	lgFail(t, "s10", long)
	lgFail(t, "s10", long)
	if got := lgFail(t, "s10", long); got != "trace: the same failure came back 3 times this turn: ValueError: "+strings.Repeat("x", 108)+"…. Try a materially different approach, or ask Ana." {
		t.Fatalf("no turn key, a long line: %q", got)
	}
	activeHome = ""
	for range 3 {
		if got := lgFail(t, "s11", compile(1)); got != "" {
			t.Fatalf("no home: %q", got)
		}
	}
}

// SPEC W10: the signature is the first error line, preferring one that names an error over a test summary, with the
// digits of a line:col and hexadecimal numbers removed, nothing else.
func TestLoopSignature(t *testing.T) {
	for _, c := range []struct{ out, line, sig string }{
		{"Exit code 1\n# trace\n./a.go:12:5: undefined: x\n", "./a.go:12:5: undefined: x", "./a.go:: undefined: x"},
		{"Exit code 1\n--- FAIL: TestX (0.00s)\n    x_test.go:20: got 1\nFAIL\n", "    x_test.go:20: got 1", "x_test.go:: got 1"},
		{"Exit code 1\n--- FAIL: TestX (0.00s)\nFAIL\n", "--- FAIL: TestX (0.00s)", "--- FAIL: TestX (0.00s)"},
		{"Exit code 1\nok\nTraceback (most recent call last):\n", "Traceback (most recent call last):", "Traceback (most recent call last):"},
		{"Exit code 1\nGet-Item : Cannot find path 'C:\\nope' because it does not exist.\nAt line:1 char:1\n",
			"Get-Item : Cannot find path 'C:\\nope' because it does not exist.", "Get-Item : Cannot find path 'C:\\nope' because it does not exist."},
		{"Exit code 1\nGet-Item: Cannot find path\n", "Get-Item: Cannot find path", "Get-Item: Cannot find path"},
		{"Exit code 1\npanic: runtime error at 0xc000123456 in deadbeef1\n", "panic: runtime error at 0xc000123456 in deadbeef1", "panic: runtime error at  in"},
		{"Exit code 1\nnot ok 3 - adds\n", "not ok 3 - adds", "not ok 3 - adds"},
		{"Exit code 1\nall fine\n", "", ""},
		// captured 2026-11-30 on this machine: go 1.27.0 windows/amd64 build, vet and test, Windows PowerShell 5.1.26100.9818
		{"Exit code 1\n# fx\n.\\a.go:3:23: undefined: undefinedThing\n", ".\\a.go:3:23: undefined: undefinedThing", ".\\a.go:: undefined: undefinedThing"},
		{"Exit code 1\n# fx\nvet.exe: .\\a.go:4:6: A redeclared in this block\n", "vet.exe: .\\a.go:4:6: A redeclared in this block", "vet.exe: .\\a.go:: A redeclared in this block"},
		{"Exit code 1\n--- FAIL: TestA (0.00s)\n    a_test.go:7: A() = 1, want 2\nFAIL\nFAIL\tfx\t0.609s\nFAIL\n", "    a_test.go:7: A() = 1, want 2", "a_test.go:: A() = 1, want 2"},
		{"Exit code 1\nGet-Item : Cannot find path 'C:\\nope-trace-fixture' because it does not exist.\nAt line:1 char:1\n+ Get-Item C:\\nope-trace-fixture\n" +
			"+ ~~~~~~~~~~~~~~~~~~~~~~~~~~~~~~\n    + CategoryInfo          : ObjectNotFound: (C:\\nope-trace-fixture:String) [Get-Item], ItemNotFoundException\n",
			"Get-Item : Cannot find path 'C:\\nope-trace-fixture' because it does not exist.", "Get-Item : Cannot find path 'C:\\nope-trace-fixture' because it does not exist."},
		{"Exit code 1\r\n./b.go:3:1: syntax error\r\n", "./b.go:3:1: syntax error", "./b.go:: syntax error"},
	} {
		line := failureLine(c.out)
		if line != c.line || failureSig(line) != c.sig {
			t.Errorf("%q: line %q sig %q, want %q %q", c.out, line, failureSig(line), c.line, c.sig)
		}
	}
}
