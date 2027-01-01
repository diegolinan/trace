package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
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
	if r.Type != "user" || len(r.ToolUseResult) > 0 || r.TurnOrigin == "scheduled" {
		return false
	}
	for _, e := range parseRow(r, false).events {
		// filed as the import files it (the alarm's, A9), and a person's: a program's prompt is not typed (task 159)
		if e = alarmOr(e); e.speaker == "user" && (e.kind == "prompt" || e.kind == "suggestion") {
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
	sweepOld(dir, 7*24*time.Hour)
	return true
}

// readHintLine is what a Claude Code main session hears before reading a large file whole (SPEC W7).
const readHintLine = "trace: %s is %d KB, and what is read stays in context for every later request until a compaction. " +
	"If you need a conclusion from it rather than its text, give the reading to a helper agent; otherwise read only the part you need (offset and limit)."

// notText are the extensions Read does not take in as text, so their size on disk does not say what enters context.
var notText = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".pdf": true, ".ipynb": true}

// readHint is readHintLine for a main-session Read of a whole text file over config.json's read_hint_kb, the first time
// this session reads that file; else "".
func readHint(in hookInput, home string) string {
	if !positive(cfg.ReadHintKB) || in.AgentID != "" || home == "" {
		return ""
	}
	p, size := wholeRead(in)
	if size <= int64(*cfg.ReadHintKB)<<10 || !firstNudge(filepath.Join(home, "nudge"), in.SessionID, "read-"+pathKey(p)) {
		return ""
	}
	return fmt.Sprintf(readHintLine, filepath.Base(p), (size+1023)>>10)
}

// wholeRead is the file a Read takes in whole, joined to the call's cwd when relative, and its size; the size is 0 for
// a part (offset, limit, pages), a file whose size does not say what enters context, and one that cannot be stat'ed.
func wholeRead(in hookInput) (string, int64) {
	var m map[string]any
	json.Unmarshal(in.ToolInput, &m)
	p, _ := m["file_path"].(string)
	if m["offset"] != nil || m["limit"] != nil || m["pages"] != nil || notText[strings.ToLower(filepath.Ext(p))] {
		return "", 0
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(in.Cwd, p)
	}
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return "", 0
	}
	return p, fi.Size()
}

// pathKey names one file however its path is written: a hash of the cleaned path, without case on Windows.
func pathKey(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return sha(p)
}

// statusline prints, for Claude Code's status line JSON on r, the model requests since the last typed message of its
// transcript; nothing outside this memory or with no typed message. It writes no file (SPEC W3).
func statusline(r io.Reader, w io.Writer, projects string) error {
	in := readHookInput(r)
	if ok, _ := admitted(in, "claude-code", projects); !ok {
		return nil
	}
	if b := sessionBadge(activeHome, in.SessionID, time.Now()); b != "" { // SPEC Y3
		fmt.Fprintf(w, "\x1b[31m%s\x1b[0m\n", b)
	}
	if n, uuid := requestsSinceTyped(in.Transcript); uuid != "" {
		fmt.Fprintf(w, "TRACE %d requests this reply\n", n)
	}
	return nil
}
