//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Review eb4dfb77173e3059: a FIFO named like a set-aside prompt log is read neither as a prompt log nor as a
// transcript, so a restore with the empty scope does not block on it.
func TestRestoreSkipsAFifoNamedLikeASetAsideLog(t *testing.T) {
	dir := t.TempDir()
	logs := filepath.Join(dir, "raw", ".claude")
	os.MkdirAll(logs, 0o755)
	if err := syscall.Mkfifo(filepath.Join(logs, "history.jsonl.replaced-20261201T000000.gz"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	done := make(chan error, 1)
	go func() {
		done <- runImport(db, filepath.Join(dir, "raw"), filepath.Join(logs, "history.jsonl.gz"), "", "", "", "restore")
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("restore blocked on the FIFO")
	}
}

// Review 7a427e67e28d9b57: a prompt log spelled data/link/../h.jsonl, which the kernel opens as raw/p/h.jsonl inside
// the walked folder, is told from the transcripts by the file itself, not by its cleaned spelling (data/h.jsonl).
func TestLogSpelledWithDotDotIsNoTranscript(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "raw", "p", "sub"), 0o755)
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	if err := os.Symlink(filepath.Join(dir, "raw", "p", "sub"), filepath.Join(dir, "data", "link")); err != nil {
		t.Fatal(err)
	}
	line := `{"display":"hola","timestamp":1762768800000,"project":"/w/acme","sessionId":"h"}` + "\n"
	os.WriteFile(filepath.Join(dir, "raw", "p", "h.jsonl"), []byte(line), 0o644)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	history := filepath.Join(dir, "data", "link") + "/../h.jsonl"
	if err := runImport(db, filepath.Join(dir, "raw"), history, "", "", "", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where host = 'claude-code'"); n != 0 {
		t.Errorf("the prompt log was read as a transcript too (%d rows)", n)
	}
}

// Review b3d260e994789d62: a FIFO where the prompt log goes is refused, not opened (which would block).
func TestPromptLogFifoRefused(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "history.jsonl")
	if err := syscall.Mkfifo(log, 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	done := make(chan error, 1)
	go func() { done <- runImport(db, "", log, "", "", "", "test") }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO as the prompt log was accepted")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the import blocked on the FIFO")
	}
}

// Review 9297eead7914ac79: a FIFO the walk finds is refused before it is opened, whatever its name.
func TestTranscriptFifoRefused(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "acme")
	os.MkdirAll(proj, 0o755)
	if err := syscall.Mkfifo(filepath.Join(proj, "s1.jsonl"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	done := make(chan error, 1)
	go func() { done <- runImport(db, filepath.Join(dir, "projects"), "", "", "", "", "test") }()
	select {
	case err := <-done: // refused with an error for that file, not skipped in silence (review trace-189c48083f8f-ffc35a5c412b)
		if err == nil || !strings.Contains(err.Error(), "not a plain file") {
			t.Errorf("the FIFO was not refused with an error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the import blocked on the FIFO")
	}
}

// Review trace-189c48083f8f-d84c75ffaf0a, advise trace-258-j: when the prompt log's identity cannot be looked up
// (here a link to a transcript inside a folder that cannot be searched), no transcript is read, so none can be the
// log under another name copied unfiltered.
func TestUnknownLogIdentityReadsNoTranscript(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "acme")
	os.MkdirAll(proj, 0o755)
	session := filepath.Join(proj, "s1.jsonl")
	os.WriteFile(session, []byte(`{"display":"ajeno","timestamp":1762768800000,"project":"/work/other","sessionId":"x"}`+"\n"), 0o644)
	locked := filepath.Join(dir, "locked")
	os.MkdirAll(locked, 0o755)
	log := filepath.Join(locked, "history.jsonl")
	if err := os.Symlink(session, log); err != nil {
		t.Fatal(err)
	}
	os.Chmod(locked, 0)
	defer os.Chmod(locked, 0o755)
	if _, err := os.Stat(log); err == nil || os.IsNotExist(err) {
		t.Skipf("the locked folder can still be searched here (%v)", err)
	}
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	err = runImport(db, filepath.Join(dir, "projects"), log, "", filepath.Join(dir, "raw"), "acme", "import")
	if err == nil || !strings.Contains(err.Error(), "no transcript read") {
		t.Errorf("want the import to fail with no transcript read, got %v", err)
	}
	if n := count(t, db, "select count(*) from source_file"); n != 0 {
		t.Errorf("%d files read with the prompt log's identity unknown", n)
	}
}
