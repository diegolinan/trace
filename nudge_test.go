package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ndRows writes a Claude Code transcript of these rows, one JSON object per line.
func ndRows(t *testing.T, path string, rows ...map[string]any) {
	t.Helper()
	var b strings.Builder
	for _, r := range rows {
		line, _ := json.Marshal(r)
		b.Write(line)
		b.WriteByte('\n')
	}
	mmWrite(t, path, b.String())
}

// ndTyped is a message the person typed; ndAsked one model request's row (a request writes one row per block).
func ndTyped(uuid, text string) map[string]any {
	return map[string]any{"type": "user", "uuid": uuid, "message": map[string]any{"role": "user", "content": text}}
}

func ndAsked(id string) map[string]any {
	return map[string]any{"type": "assistant", "uuid": "a-" + id, "message": map[string]any{"id": id, "role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": "step"}}}}
}

// ndNotTyped are user rows that are not a typed message: a tool result, meta, a compaction summary, a sidechain,
// an interrupt, a slash command and a task notification.
func ndNotTyped() []map[string]any {
	tool := map[string]any{"type": "user", "uuid": "nt1", "toolUseResult": map[string]any{"stdout": "x"},
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "x"}}}}
	meta, summary, side := ndTyped("nt2", "meta words"), ndTyped("nt3", "the summary"), ndTyped("nt4", "a helper's prompt")
	meta["isMeta"], summary["isCompactSummary"], side["isSidechain"] = true, true, true
	return []map[string]any{tool, meta, summary, side, ndTyped("nt5", "[Request interrupted by user]"),
		ndTyped("nt6", "<command-name>/clear</command-name>"), ndTyped("nt7", "<task-notification>done</task-notification>")}
}

// ndPre runs PreToolUse for session sid on a transcript and returns the context it added, "" for none.
func ndPre(t *testing.T, in hookInput, dbPath string) string {
	t.Helper()
	var w bytes.Buffer
	if err := preToolHook(in, "r", dbPath, true, &w); err != nil {
		t.Fatal(err)
	}
	if w.Len() == 0 {
		return ""
	}
	var out struct {
		Hook struct {
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(w.Bytes(), &out); err != nil { // two objects would not decode as one
		t.Fatalf("PreToolUse output %q: %v", w.String(), err)
	}
	return out.Hook.Context
}

// SPEC W2: past nudge_after model requests since the last typed message, PreToolUse adds one line, once per typed
// message, merged into the one answer it gives; parallel calls give one line; subagents, a count at the limit, no
// setting and no typed message in the transcript's last 512 KB give none; old once-files are swept.
func TestNudgeRequests(t *testing.T) {
	smKeepCfg(t)
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	dir := t.TempDir()
	activeHome = filepath.Join(dir, "home")
	dbPath := filepath.Join(dir, "n.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	cfg.User, cfg.Reinject = "Ana", nil
	six := 2
	cfg.NudgeAfter = &six
	tr := filepath.Join(dir, "s.jsonl")
	rows := append([]map[string]any{ndTyped("old", "first"), ndAsked("m0"), ndAsked("m00"), ndAsked("m000"), ndTyped("u/1", "go on")}, ndNotTyped()...)
	side := ndAsked("m9")
	side["isSidechain"] = true
	ndRows(t, tr, append(rows, ndAsked("m1"), ndAsked("m1"), ndAsked("m2"), side)...)
	in := hookInput{Event: "PreToolUse", SessionID: "s:1/x", Transcript: tr, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"ls"}`)}
	if got := ndPre(t, in, dbPath); got != "" {
		t.Fatalf("2 requests, nudge_after 2: %q", got)
	}
	ndRows(t, tr, append(rows, ndAsked("m1"), ndAsked("m1"), ndAsked("m2"), side, ndAsked("m3"))...)
	want := "trace: 3 model requests since Ana's last message, and each re-reads the whole context. Put the remaining independent steps in one turn: parallel tool calls, one command for steps with nothing to look at in between."
	if got := ndPre(t, in, dbPath); got != want {
		t.Fatalf("3 requests:\n got %q\nwant %q", got, want)
	}
	if !exists(filepath.Join(activeHome, "nudge", "s1x-u1")) {
		t.Fatal("no once-file named by the session and message, reduced to letters, digits, - and _")
	}
	if got := ndPre(t, in, dbPath); got != "" {
		t.Fatalf("a second call for the same message: %q", got)
	}
	sub := in
	sub.AgentID, sub.SessionID = "ag1", "s2"
	if got := ndPre(t, sub, dbPath); got != "" {
		t.Fatalf("a subagent: %q", got)
	}
	cfg.NudgeAfter = nil
	if got := ndPre(t, hookInput{Event: "PreToolUse", SessionID: "s3", Transcript: tr}, dbPath); got != "" {
		t.Fatalf("no nudge_after: %q", got)
	}
	cfg.NudgeAfter = &six

	// a typed message that fell out of the last 512 KB is no typed message
	big := filepath.Join(dir, "big.jsonl")
	pad := map[string]any{"type": "progress", "data": strings.Repeat("x", 600<<10)}
	ndRows(t, big, ndTyped("u-big", "go"), pad, ndAsked("b1"), ndAsked("b2"), ndAsked("b3"))
	if got := ndPre(t, hookInput{Event: "PreToolUse", SessionID: "s4", Transcript: big}, dbPath); got != "" {
		t.Fatalf("typed message beyond the tail: %q", got)
	}

	// parallel calls race on the once-file; one wins
	old, recent := filepath.Join(activeHome, "nudge", "old"), filepath.Join(activeHome, "nudge", "recent")
	mmWrite(t, old, "")
	mmWrite(t, recent, "")
	os.Chtimes(old, time.Now().Add(-8*24*time.Hour), time.Now().Add(-8*24*time.Hour))
	os.Chtimes(recent, time.Now().Add(-6*24*time.Hour), time.Now().Add(-6*24*time.Hour))
	ndRows(t, tr, append(rows, ndTyped("u2", "next"), ndAsked("p1"), ndAsked("p2"), ndAsked("p3"), ndAsked("p4"))...)
	var wg sync.WaitGroup
	var mu sync.Mutex
	lines := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if strings.Contains(ndPre(t, in, dbPath), "trace: 4 model requests") {
				mu.Lock()
				lines++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if lines != 1 {
		t.Fatalf("parallel calls gave %d lines, want 1", lines)
	}
	if exists(old) || !exists(recent) {
		t.Fatalf("sweep: 8-day-old kept %v, 6-day-old kept %v", exists(old), exists(recent))
	}
}

// SPEC W3: trace statusline prints the W2 count for the status line's transcript, and nothing with no transcript, no
// typed message, or outside this memory; it writes nothing.
func TestStatusline(t *testing.T) {
	smKeepCfg(t)
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	projects := filepath.Join(root, "claude", "projects")
	tr := filepath.Join(projects, notAlnum.ReplaceAllString(proj, "-"), "s1.jsonl")
	ndRows(t, tr, ndTyped("u1", "go"), ndAsked("a1"), ndAsked("a1"), ndAsked("a2"))
	line := func(m map[string]any) string {
		b, _ := json.Marshal(m)
		var w bytes.Buffer
		if err := statusline(bytes.NewReader(b), &w, projects); err != nil {
			t.Fatal(err)
		}
		return w.String()
	}
	in := map[string]any{"session_id": "s1", "transcript_path": tr, "cwd": proj, "model": map[string]any{"id": "x"}}
	if got := line(in); got != "TRACE 2 requests this reply\n" {
		t.Fatalf("status line %q", got)
	}
	cfg.Scope = scopeList(filepath.Join(root, "elsewhere"))
	if got := line(in); got != "" {
		t.Fatalf("outside this memory's scope: %q", got)
	}
	cfg.Scope = ""
	ndRows(t, tr, ndAsked("a1"))
	if got := line(in); got != "" {
		t.Fatalf("no typed message: %q", got)
	}
	if got := line(map[string]any{"session_id": "s1", "cwd": proj}); got != "" {
		t.Fatalf("no transcript: %q", got)
	}
	out, errOut, code := runTrace(t, root, `{"session_id":"s1","cwd":"`+filepath.ToSlash(proj)+`"}`, nil, "statusline")
	if code != 0 || out != "" || exists(filepath.Join(root, "trace")) {
		t.Fatalf("command: exit %d %q %q; home written: %v", code, out, errOut, exists(filepath.Join(root, "trace")))
	}
}
