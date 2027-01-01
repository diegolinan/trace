package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// rereadLine is the reason a whole re-read of an unchanged file is denied, once (SPEC W11).
const rereadLine = "trace: %s was read whole at %s and has not changed since; its text is still in your context. " +
	"Use it, or read only the part you need (offset and limit). If its text is no longer in your context, read it again: this is refused once."

// noteRead records a main session's whole Read that went through: the file's mark and the time.
func noteRead(in hookInput, home string) {
	p := rereadPath(in, home)
	if p == "" {
		return
	}
	os.MkdirAll(filepath.Join(home, "nudge"), 0o755)
	os.WriteFile(rereadRecord(home, in.SessionID, p), []byte(fileMark(p)+"|"+clockNow().Format("15:04")), 0o644)
}

// rereadDeny is rereadLine for a main session's whole Read of a file recorded with the same mark, else "". The record
// goes with the deny, so the next Read of the file, the agent insisting, goes through; of parallel calls only the one
// that removes it denies.
func rereadDeny(in hookInput, home string) string {
	p := rereadPath(in, home)
	if p == "" {
		return ""
	}
	rec := rereadRecord(home, in.SessionID, p)
	b, _ := os.ReadFile(rec)
	mark, at, _ := strings.Cut(string(b), "|")
	if mark != fileMark(p) || os.Remove(rec) != nil {
		return ""
	}
	return fmt.Sprintf(rereadLine, filepath.Base(p), at)
}

// rereadPath is the file a main session's Read takes in whole while rereads are on, else "". A script's Read (Claude
// Code's REPL, tool_use_id repl_…) gives its text to the script, not to the context, so it is none (task 270).
func rereadPath(in hookInput, home string) string {
	if !isOn(cfg.RereadHint) || in.AgentID != "" || home == "" || in.ToolName != "Read" || strings.HasPrefix(in.ToolUseID, "repl_") {
		return ""
	}
	p, _ := wholeRead(in)
	return p
}

func rereadRecord(home, session, p string) string {
	return nudgeFile(filepath.Join(home, "nudge"), session, "reread-"+pathKey(p))
}

// fileMark is a file's size, modification time and a hash of its first and last 4 KB; "" when it cannot be read.
func fileMark(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	fi, _ := f.Stat()
	h := sha256.New()
	io.CopyN(h, f, 4<<10)
	f.Seek(max(fi.Size()-4<<10, 0), io.SeekStart)
	io.Copy(h, f)
	return fmt.Sprintf("%d %d %s", fi.Size(), fi.ModTime().UnixNano(), hex.EncodeToString(h.Sum(nil)))
}

// forgetReads deletes a main session's records at a compaction: the text read before is gone from context then.
func forgetReads(in hookInput, home string) {
	if in.AgentID != "" || home == "" {
		return
	}
	dir := filepath.Join(home, "nudge")
	prefix := filepath.Base(nudgeFile(dir, in.SessionID, "reread-"))
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
