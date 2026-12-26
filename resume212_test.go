package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Task 212: with no roles configured, sibling folders under one whose name holds a secret can share a role (on Unix
// the redaction takes the rest of the path). Of two live sessions in them, the one left out of the resume block is
// the asker's, told by its folder, never its sibling, whichever wrote last; a role with no redaction is as before.
func TestResumeLeavesOutTheAskerNotItsSibling(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	parent := filepath.Join(t.TempDir(), "password="+strings.Repeat("h", 20))
	alpha, beta := filepath.Join(parent, "alpha"), filepath.Join(parent, "beta")
	const merged = "project:-home-u--redacted-assigned-secret-"
	at := func(ago time.Duration) string { return time.Now().UTC().Add(-ago).Format(time.RFC3339) }
	add := func(id, role, cwd string, ago time.Duration) {
		mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values (?, 'claude-code', ?, ?, ?, ?)`, id, role, cwd, at(ago), at(ago))
		mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text) values (?, 1, ?, 'assistant', 'reply', 'working')`, id, at(ago))
	}
	add("A", merged, alpha, 30*time.Second)
	add("B", merged, beta, 10*time.Second)
	if got := liveSession(db, "claude-code", merged, alpha); got != "A" {
		t.Errorf("alpha asks: left out %q, want A", got)
	}
	if got := liveSession(db, "claude-code", merged, beta); got != "B" {
		t.Errorf("beta asks: left out %q, want B", got)
	}
	// from a folder inside alpha, alpha's session is still the asker's
	if got := liveSession(db, "claude-code", merged, filepath.Join(alpha, "sub")); got != "A" {
		t.Errorf("alpha's subfolder asks: left out %q, want A", got)
	}
	// a role with no redaction: the newest live session, as before, wherever it is
	add("C", "project:plain", alpha, 30*time.Second)
	add("D", "project:plain", beta, 10*time.Second)
	if got := liveSession(db, "claude-code", "project:plain", alpha); got != "D" {
		t.Errorf("a plain role: left out %q, want the newest D", got)
	}
}
