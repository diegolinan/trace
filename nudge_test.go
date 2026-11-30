package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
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
			Context  string `json:"additionalContext"`
			Decision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(w.Bytes(), &out); err != nil || out.Hook.Decision != "" { // two objects would not decode as one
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

// SPEC W7: a main-session Read with no offset and no limit of a text file over read_hint_kb gets one line, once per
// file per session (one file however its path is written; parallel calls give one line); a file at the limit, a part,
// an image, PDF or notebook, a subagent and a file that cannot be stat'ed get none; a Read gets no check, rule, lesson
// or nudge and opens no store; the PreToolUse matcher has Read only while this is on.
func TestReadHint(t *testing.T) {
	smKeepCfg(t)
	ago := lsClock(t)
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	dir := t.TempDir()
	activeHome = filepath.Join(dir, "home")
	cfg.User, cfg.Reinject, cfg.Roles, cfg.NudgeAfter, cfg.Checks = "Ana", nil, nil, nil, nil
	one := 1
	cfg.ReadHintKB = &one
	file := func(name string, size int) string {
		p := filepath.Join(dir, name)
		mmWrite(t, p, strings.Repeat("x", size))
		return p
	}
	at, big := file("at.txt", 1024), file("Big.txt", 1025)
	noStore := filepath.Join(dir, "none", "x.db")
	read := func(in hookInput, input map[string]any, dbPath string) string {
		in.Event, in.ToolName, in.Cwd = "PreToolUse", "Read", dir
		in.ToolInput, _ = json.Marshal(input)
		return ndPre(t, in, dbPath)
	}
	want := "trace: Big.txt is 2 KB, and what is read stays in context for every later request until a compaction. If you need a conclusion from it rather than its text, " +
		"give the reading to a helper agent; otherwise read only the part you need (offset and limit)."
	none := []map[string]any{{"file_path": at}, {"file_path": big, "offset": 0}, {"file_path": big, "limit": 10}, {"file_path": big, "pages": "1-2"},
		{"file_path": filepath.Join(dir, "missing.txt")}, {"file_path": file("i.PNG", 5000)}, {"file_path": file("d.pdf", 5000)}, {"file_path": file("n.ipynb", 5000)}}
	for _, input := range none {
		if got := read(hookInput{SessionID: "s1"}, input, noStore); got != "" {
			t.Errorf("%v: %q", input, got)
		}
	}
	if got := read(hookInput{SessionID: "s1", AgentID: "a1"}, map[string]any{"file_path": big}, noStore); got != "" {
		t.Errorf("a subagent: %q", got)
	}
	if got := read(hookInput{SessionID: "s1"}, map[string]any{"file_path": "Big.txt"}, noStore); got != want {
		t.Fatalf("a relative path:\n got %q\nwant %q", got, want)
	}
	spellings := []string{big, filepath.Join(dir, "sub", "..", "Big.txt")}
	if runtime.GOOS == "windows" {
		spellings = append(spellings, strings.ToUpper(filepath.ToSlash(big)))
	}
	for _, p := range spellings {
		if got := read(hookInput{SessionID: "s1"}, map[string]any{"file_path": p}, noStore); got != "" {
			t.Errorf("the same file again as %s: %q", p, got)
		}
	}
	if exists(filepath.Dir(noStore)) {
		t.Error("a Read opened the store")
	}

	// the rule, the lesson and the nudge about this file reach an Edit of it, not a Read
	dbPath, db := ruleNetStore(t, 1)
	rzExec(t, db, `insert into rule(event_id, quote, session_id, added_at, about) values (1, 'mensaje numero 1', 's1', ?, 'big\.txt')`, ago(1))
	lessonRow(t, db, "a lesson about it", false, dir, "r", `big\.txt`, ago(1), "")
	two := 2
	cfg.NudgeAfter = &two
	tr := filepath.Join(dir, "s.jsonl")
	ndRows(t, tr, ndTyped("u1", "go"), ndAsked("m1"), ndAsked("m2"), ndAsked("m3"))
	in := hookInput{SessionID: "s2", Transcript: tr}
	if got := read(in, map[string]any{"file_path": big}, dbPath); got != want {
		t.Fatalf("a Read with a rule, a lesson and a nudge:\n got %q\nwant %q", got, want)
	}
	in.Event, in.ToolName, in.Cwd = "PreToolUse", "Edit", dir
	in.ToolInput, _ = json.Marshal(map[string]string{"file_path": big})
	if got := ndPre(t, in, dbPath); !strings.Contains(got, "mensaje numero 1") || !strings.Contains(got, "a lesson about it") || !strings.Contains(got, "3 model requests") {
		t.Fatalf("an Edit of the same file: %q", got)
	}
	in.SessionID = "s6"
	ndPre(t, in, dbPath)
	if got := read(hookInput{SessionID: "s6"}, map[string]any{"file_path": big}, dbPath); got != want {
		t.Fatalf("a Read after an Edit of the file: %q", got)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	lines := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if read(hookInput{SessionID: "s3"}, map[string]any{"file_path": big}, noStore) == want {
				mu.Lock()
				lines++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if lines != 1 {
		t.Fatalf("parallel reads gave %d lines, want 1", lines)
	}

	// the person's checks on Read run as before, with W7 on or off; with neither, a Read gets nothing and opens no store
	cfg.Checks = []check{{Name: "no reads", On: "Read", Run: smFailing("DENIED"), Before: true}}
	for _, kb := range []*int{&one, nil} {
		cfg.ReadHintKB = kb
		if got := runPre(t, "Read", `{"file_path":"x.txt"}`, noStore); got.decision != "deny" || !strings.Contains(got.reason, "DENIED") {
			t.Errorf("a check on Read, read_hint_kb %v: %+v", kb, got)
		}
	}
	cfg.Checks = nil
	os.RemoveAll(filepath.Dir(noStore))
	if got := read(hookInput{SessionID: "s5"}, map[string]any{"file_path": big}, noStore); got != "" || exists(filepath.Dir(noStore)) {
		t.Errorf("no check and W7 off: %q, store opened %v", got, exists(filepath.Dir(noStore)))
	}

	forty, zero := 40, 0
	for kb, wantM := range map[*int]string{&forty: actionTools + "|Read", &zero: actionTools, nil: actionTools} {
		if m := optionalHooks(config{wAnswers: wAnswers{ReadHintKB: kb}})["PreToolUse"]; m != wantM {
			t.Errorf("read_hint_kb %v: matcher %q, want %q", kb, m, wantM)
		}
	}
	on := wAnswers{ReadHintKB: &forty}
	if m := optionalHooks(config{wAnswers: on, Checks: []check{{On: "Read", Before: true}}})["PreToolUse"]; m != actionTools+"|Read" {
		t.Errorf("with a check before on Read: %q", m)
	}
	if m := optionalHooks(config{wAnswers: on, Checks: []check{{Before: true}}})["PreToolUse"]; m != "*" {
		t.Errorf("with a check before on every tool: %q", m)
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
