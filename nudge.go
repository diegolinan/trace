package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// nudgeLine is what a Claude Code main session hears once per typed message after too many model requests (SPEC W2).
const nudgeLine = "trace: %d model requests since %s's last message, and each re-reads the whole context. " +
	"Put the remaining independent steps in one turn: parallel tool calls, one command for steps with nothing to look at in between."

// nudge is nudgeLine when config.json's nudge_after is passed and this typed message has not had it yet, else "". A
// subagent gets none. A Codex rollout holds no Claude Code typed message, so it gets none either.
func nudge(in hookInput, home string) string {
	if cfg.NudgeAfter == nil || *cfg.NudgeAfter <= 0 || in.AgentID != "" || home == "" {
		return ""
	}
	n, uuid := requestsSinceTyped(in.Transcript)
	if uuid == "" || n <= *cfg.NudgeAfter || !firstNudge(filepath.Join(home, "nudge"), in.SessionID, uuid) {
		return ""
	}
	return fmt.Sprintf(nudgeLine, n, userName())
}

// requestsSinceTyped counts the model requests (distinct assistant message ids) after the last typed message in the
// transcript's last 512 KB, and names that message; uuid is "" when there is none. The first line read is usually cut
// and does not parse, so it is skipped like any other line that does not.
func requestsSinceTyped(transcript string) (n int, uuid string) {
	var ids map[string]bool
	for _, line := range fileTail(transcript) {
		var r row
		if json.Unmarshal(line, &r) != nil || r.IsSidechain {
			continue
		}
		if typedRow(&r) {
			ids, uuid = map[string]bool{}, r.UUID
		} else if r.Type == "assistant" && r.Message != nil && r.Message.ID != "" && ids != nil {
			ids[r.Message.ID] = true
		}
	}
	return len(ids), uuid
}

// typedRow says whether a user row is a message the person typed: not a tool result, and words parseRow files as a
// prompt (or a suggestion the person sent), so meta rows, compaction summaries and harness text are not.
func typedRow(r *row) bool {
	if r.Type != "user" || len(r.ToolUseResult) > 0 {
		return false
	}
	for _, e := range parseRow(r, false).events {
		if e.kind == "prompt" || e.kind == "suggestion" {
			return true
		}
	}
	return false
}

var notNameChar = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// firstNudge creates dir/<session>-<message> exclusively, so of parallel calls only the one that creates it says
// true; creating one sweeps those older than 7 days.
func firstNudge(dir, session, uuid string) bool {
	os.MkdirAll(dir, 0o755)
	f, err := os.OpenFile(filepath.Join(dir, notNameChar.ReplaceAllString(session, "")+"-"+notNameChar.ReplaceAllString(uuid, "")), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return false
	}
	f.Close()
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > 7*24*time.Hour { // file times are the real clock's
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return true
}

// statusline prints, for Claude Code's status line JSON on r, the model requests since the last typed message of its
// transcript; nothing outside this memory or with no typed message. It writes no file (SPEC W3).
func statusline(r io.Reader, w io.Writer, projects string) error {
	in := readHookInput(r)
	if ok, _ := admitted(in, "claude-code", projects); !ok {
		return nil
	}
	if n, uuid := requestsSinceTyped(in.Transcript); uuid != "" {
		fmt.Fprintf(w, "TRACE %d requests this reply\n", n)
	}
	return nil
}
