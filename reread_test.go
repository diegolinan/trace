package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// rrPre runs PreToolUse for a Read of input and returns its decision and reason, or its context.
func rrPre(t *testing.T, in hookInput, input map[string]any) (decision, text string) {
	t.Helper()
	in.Event, in.ToolName = "PreToolUse", "Read"
	in.ToolInput, _ = json.Marshal(input)
	var w bytes.Buffer
	if err := preToolHook(in, "r", filepath.Join(t.TempDir(), "none", "x.db"), true, &w); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Hook struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
			Context  string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if w.Len() > 0 && json.Unmarshal(w.Bytes(), &out) != nil {
		t.Fatalf("PreToolUse output %q", w.String())
	}
	return out.Hook.Decision, out.Hook.Reason + out.Hook.Context
}

// rrDone runs PostToolUse of a successful Read of input.
func rrDone(t *testing.T, in hookInput, input map[string]any) {
	t.Helper()
	in.Event, in.ToolName = "PostToolUse", "Read"
	in.ToolInput, _ = json.Marshal(input)
	var w bytes.Buffer
	if err := contextHook(in, "r", "claude-code", filepath.Join(t.TempDir(), "x.db"), true, &w); err != nil {
		t.Fatal(err)
	}
}

// SPEC W11: a whole Read of a file this main session read whole and that has not changed is denied once; the
// insisted Read goes through. Failed, subagent and part reads record nothing; a same-size edit and PreCompact clear it.
func TestRereadHint(t *testing.T) {
	smKeepCfg(t)
	oldHome, oldSpawn := activeHome, spawnImport
	t.Cleanup(func() { activeHome, spawnImport = oldHome, oldSpawn })
	spawnImport = func([]string, string) error { return nil }
	dir := t.TempDir()
	activeHome = filepath.Join(dir, "home")
	on := true
	cfg.User, cfg.Reinject, cfg.Checks, cfg.NudgeAfter, cfg.ReadHintKB, cfg.RereadHint = "Ana", nil, nil, nil, nil, &on
	file := func(name, text string) string {
		p := filepath.Join(dir, name)
		mmWrite(t, p, text)
		return p
	}
	a := file("a.txt", strings.Repeat("a", 10000))
	main := hookInput{SessionID: "s1", Cwd: dir}
	whole := map[string]any{"file_path": a}

	if d, text := rrPre(t, main, whole); d != "" || text != "" {
		t.Fatalf("a first read: %q %q", d, text)
	}
	rrDone(t, main, whole)
	d, reason := rrPre(t, main, map[string]any{"file_path": "a.txt"})
	re := regexp.MustCompile(`^trace: a\.txt was read whole at \d\d:\d\d and has not changed since; its text is still in your context\. ` +
		`Use it, or read only the part you need \(offset and limit\)\. If its text is no longer in your context, read it again: this is refused once\.$`)
	if d != "deny" || !re.MatchString(reason) {
		t.Fatalf("an unchanged re-read (relative path): %q %q", d, reason)
	}
	if d, _ := rrPre(t, main, whole); d != "" {
		t.Fatalf("the insisted re-read was denied: %q", d)
	}
	rrDone(t, main, whole)
	if d, _ := rrPre(t, main, whole); d != "deny" {
		t.Fatalf("a re-read after the insisted one was recorded: %q", d)
	}
	for _, part := range []map[string]any{{"file_path": a, "offset": 1}, {"file_path": a, "limit": 5}, {"file_path": a, "pages": "1"}} {
		if d, _ := rrPre(t, main, part); d != "" {
			t.Errorf("a part read %v: %q", part, d)
		}
	}
	if d, _ := rrPre(t, hookInput{SessionID: "s1", AgentID: "x", Cwd: dir}, whole); d != "" {
		t.Errorf("a subagent's read was denied: %q", d)
	}
	if d, _ := rrPre(t, hookInput{SessionID: "s2", Cwd: dir}, whole); d != "" {
		t.Errorf("another session's read was denied: %q", d)
	}

	// a failed read (no PostToolUse), a subagent's and a part read record nothing
	b := file("b.txt", "bee")
	rrPre(t, main, map[string]any{"file_path": b})
	rrDone(t, hookInput{SessionID: "s1", AgentID: "x", Cwd: dir}, map[string]any{"file_path": b})
	rrDone(t, main, map[string]any{"file_path": b, "offset": 1})
	if d, _ := rrPre(t, main, map[string]any{"file_path": b}); d != "" {
		t.Errorf("a read never recorded whole was denied: %q", d)
	}

	// a PostToolUse of an Edit records no read
	rrDone(t, main, whole)
	rrPre(t, main, whole)
	var w bytes.Buffer
	edit, _ := json.Marshal(whole)
	contextHook(hookInput{Event: "PostToolUse", ToolName: "Edit", SessionID: "s1", Cwd: dir, ToolInput: edit}, "r", "claude-code", filepath.Join(dir, "x.db"), true, &w)
	if d, _ := rrPre(t, main, whole); d != "" {
		t.Errorf("an Edit was recorded as a read: %q", d)
	}

	// an edit that keeps size and time is read again when it falls in the first or last 4 KB, which are hashed; one in
	// between is not seen; a file grown or touched is read again
	c := file("c.txt", strings.Repeat("c", 20000))
	fi, _ := os.Stat(c)
	for at, seen := range map[int]bool{3000: true, 6000: false, 14000: false, 17000: true} {
		mmWrite(t, c, strings.Repeat("c", 20000))
		os.Chtimes(c, fi.ModTime(), fi.ModTime())
		rrDone(t, main, map[string]any{"file_path": c})
		mmWrite(t, c, strings.Repeat("c", at)+"C"+strings.Repeat("c", 19999-at))
		os.Chtimes(c, fi.ModTime(), fi.ModTime())
		if d, _ := rrPre(t, main, map[string]any{"file_path": c}); (d == "") != seen {
			t.Errorf("a same-size edit at byte %d: %q", at, d)
		}
		os.Remove(rereadRecord(activeHome, "s1", c))
	}
	rrDone(t, main, map[string]any{"file_path": c})
	os.Chtimes(c, fi.ModTime().Add(time.Second), fi.ModTime().Add(time.Second))
	if d, _ := rrPre(t, main, map[string]any{"file_path": c}); d != "" {
		t.Errorf("a touched file: %q", d)
	}
	rrDone(t, main, map[string]any{"file_path": c})
	mmWrite(t, c, strings.Repeat("c", 20000)+"!")
	os.Chtimes(c, fi.ModTime().Add(time.Second), fi.ModTime().Add(time.Second))
	if d, _ := rrPre(t, main, map[string]any{"file_path": c}); d != "" {
		t.Errorf("a grown file: %q", d)
	}

	// a compaction of the main session clears its records; a subagent's PreCompact does not
	rrDone(t, main, whole)
	detachedHook(hookInput{Event: "PreCompact", SessionID: "s1", AgentID: "x"}, nil, filepath.Join(dir, "x.db"), "r", "claude-code", true, &w)
	if d, _ := rrPre(t, main, whole); d != "deny" {
		t.Fatalf("a subagent's PreCompact cleared the records: %q", d)
	}
	rrDone(t, main, whole)
	rrDone(t, hookInput{SessionID: "s2", Cwd: dir}, whole)
	detachedHook(hookInput{Event: "PreCompact", SessionID: "s1"}, nil, filepath.Join(dir, "x.db"), "r", "claude-code", true, &w)
	if d, _ := rrPre(t, main, whole); d != "" {
		t.Fatalf("a re-read after a compaction: %q", d)
	}
	if d, _ := rrPre(t, hookInput{SessionID: "s2", Cwd: dir}, whole); d != "deny" {
		t.Fatalf("a compaction of s1 cleared s2's records: %q", d)
	}

	// off: nothing recorded, nothing denied
	cfg.RereadHint = nil
	rrDone(t, hookInput{SessionID: "s3", Cwd: dir}, whole)
	cfg.RereadHint = &on
	if d, _ := rrPre(t, hookInput{SessionID: "s3", Cwd: dir}, whole); d != "" {
		t.Fatalf("a read recorded with rereads off: %q", d)
	}
	rrDone(t, hookInput{SessionID: "s3", Cwd: dir}, whole)
	cfg.RereadHint = nil
	if d, _ := rrPre(t, hookInput{SessionID: "s3", Cwd: dir}, whole); d != "" {
		t.Fatalf("a re-read denied with rereads off: %q", d)
	}

	// with no home, nothing is recorded, denied or deleted (the folder nudge here is the working folder's)
	t.Chdir(dir)
	mmWrite(t, filepath.Join(dir, "nudge", "s4-reread-x"), "kept")
	activeHome = ""
	rrDone(t, hookInput{SessionID: "s4", Cwd: dir}, whole)
	if d, _ := rrPre(t, hookInput{SessionID: "s4", Cwd: dir}, whole); d != "" {
		t.Errorf("no home: %q", d)
	}
	detachedHook(hookInput{Event: "PreCompact", SessionID: "s4"}, nil, filepath.Join(dir, "x.db"), "r", "claude-code", true, &w)
	if !exists(filepath.Join(dir, "nudge", "s4-reread-x")) {
		t.Error("a PreCompact with no home deleted files in the working folder")
	}

	// Read joins PreToolUse and PostToolUse in Claude Code's hooks only, PostToolUse from none
	for _, c := range []struct {
		c         config
		pre, post string
	}{
		{config{wAnswers: wAnswers{RereadHint: &on}}, actionTools + "|Read", "Read"},
		{config{wAnswers: wAnswers{RereadHint: &on}, Reinject: &reinjectCfg{}}, actionTools + "|Read", "*"},
		{config{wAnswers: wAnswers{RereadHint: &on}, Checks: []check{{On: "Bash"}}}, actionTools + "|Read", "Bash|Read"},
		{config{}, actionTools, ""},
	} {
		m := claudeHooks(c.c)
		if m["PreToolUse"] != c.pre || m["PostToolUse"] != c.post {
			t.Errorf("%+v: PreToolUse %q PostToolUse %q, want %q %q", c.c.wAnswers, m["PreToolUse"], m["PostToolUse"], c.pre, c.post)
		}
		if _, ok := optionalHooks(c.c)["PostToolUse"]; ok != (c.c.Reinject != nil || len(c.c.Checks) > 0) {
			t.Errorf("optionalHooks, which Codex reads, gained PostToolUse for rereads")
		}
	}
	if got := withTool("", "Read"); got != "Read" {
		t.Errorf("withTool with no matcher: %q", got)
	}
}

// SPEC W11, task 270: a script's Read (Claude Code's REPL, tool_use_id repl_…) gives its text to the script, so it is
// neither recorded nor refused, and it leaves the session's own record in place.
func TestRereadScriptRead(t *testing.T) {
	smKeepCfg(t)
	oldHome, oldSpawn := activeHome, spawnImport
	t.Cleanup(func() { activeHome, spawnImport = oldHome, oldSpawn })
	spawnImport = func([]string, string) error { return nil }
	dir := t.TempDir()
	activeHome = filepath.Join(dir, "home")
	on := true
	cfg.User, cfg.Reinject, cfg.Checks, cfg.NudgeAfter, cfg.ReadHintKB, cfg.RereadHint = "Ana", nil, nil, nil, nil, &on
	a := filepath.Join(dir, "a.json")
	mmWrite(t, a, strings.Repeat("a", 10000))
	whole := map[string]any{"file_path": a}
	main := hookInput{SessionID: "s1", Cwd: dir, ToolUseID: "toolu_01A"}
	script := hookInput{SessionID: "s1", Cwd: dir, ToolUseID: "repl_01384af3-0329-4105-8c5f-83085c63e9ba"}

	rrDone(t, script, whole)
	if d, text := rrPre(t, script, whole); d != "" || text != "" {
		t.Fatalf("a script's Read after a script's Read: %q %q", d, text)
	}
	if d, _ := rrPre(t, main, whole); d != "" {
		t.Fatalf("a script's Read was recorded as read into the context: %q", d)
	}
	rrDone(t, main, whole)
	if d, text := rrPre(t, script, whole); d != "" || text != "" {
		t.Fatalf("a script's Read of a file the session read whole was denied: %q %q", d, text)
	}
	if d, _ := rrPre(t, main, whole); d != "deny" {
		t.Fatalf("a script's Read took the session's record away: %q", d)
	}
}
