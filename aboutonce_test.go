package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC D11: a record tied to what a call touches comes once per session or subagent, and once more after the context
// shrank (a compaction or a clear).
func TestAboutOnceBetweenCompactions(t *testing.T) {
	smKeepCfg(t)
	cfg.Checks, cfg.Reinject, cfg.Roles = nil, nil, nil
	root := ruleRoot(t)
	dbPath := filepath.Join(root, "trace", "trace.db")
	tkTrace(t, root, "rule", "add", "-quote", "trabajamos TDD y SDD", "-about", `git push`)
	transcript := filepath.Join(t.TempDir(), "s1.jsonl")
	ctx := func(tokens int) {
		f, _ := os.OpenFile(transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		fmt.Fprintf(f, `{"type":"assistant","message":{"usage":{"input_tokens":%d}}}`+"\n", tokens)
		f.Close()
	}
	shown := func(agent string) bool {
		t.Helper()
		var w bytes.Buffer
		sid := "s1"
		if agent == "none" { // a call with no session id has nothing to count against: it always shows
			sid, agent = "", ""
		}
		in := hookInput{Event: "PreToolUse", SessionID: sid, AgentID: agent, Transcript: transcript, ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"git push"}`)}
		if err := preToolHook(in, "r", dbPath, true, &w); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(w.String(), "TDD y SDD")
	}
	for i, c := range []struct {
		tokens int
		agent  string
		want   bool
	}{
		{1000, "", true},    // first time
		{1000, "", false},   // again, same context
		{2000, "", false},   // the context grew
		{500, "", true},     // it shrank: a compaction
		{600, "", false},    // after that, once only
		{600, "a1", true},   // a subagent has its own context
		{700, "a1", false},  // and hears it once too
		{700, "", false},    // the main session still has it
		{700, "none", true}, // no session id
		{700, "none", true}, // and again
	} {
		ctx(c.tokens)
		if got := shown(c.agent); got != c.want {
			t.Errorf("step %d (%d tokens, agent %q): shown %v, want %v", i, c.tokens, c.agent, got, c.want)
		}
	}
}
