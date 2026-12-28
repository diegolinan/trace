package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Review 8aa57f6e: a raw copy's place that is a hard link to another file is refused before anything is cut, so the
// other file keeps its bytes.
func TestCopyRefusesAHardLink(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other.txt")
	os.WriteFile(other, []byte("someone else's bytes"), 0o644)
	dst := filepath.Join(dir, "s.jsonl.gz")
	if err := os.Link(other, dst); err != nil {
		t.Skip("no hard links here:", err)
	}
	raw, rel := rawAt(t, dst)
	f, err := openLeaf(raw, rel, os.O_WRONLY|os.O_CREATE)
	if err == nil {
		f.Close()
	}
	if !errors.Is(err, errLink) {
		t.Errorf("openLeaf on a hard link: %v", err)
	}
	if b, _ := os.ReadFile(other); string(b) != "someone else's bytes" {
		t.Errorf("the other file became %q", b)
	}
}

// Review 7bf21e67: a hard link in the raw folder is not sent by backup: what it names may be a file never meant to
// leave. The backup fails naming it, and nothing lands at the destination.
func TestBackupRefusesAHardLinkInRaw(t *testing.T) {
	dir := t.TempDir()
	private := filepath.Join(dir, "private.txt")
	os.WriteFile(private, []byte("never sent"), 0o600)
	local := filepath.Join(dir, "raw", "s.jsonl.gz")
	os.MkdirAll(filepath.Dir(local), 0o755)
	if err := os.Link(private, local); err != nil {
		t.Skip("no hard links here:", err)
	}
	to := filepath.Join(dir, "backup")
	os.MkdirAll(to, 0o755)
	if _, err := sendFile(folderDest{dir: to}, "raw/s.jsonl.gz", local); !errors.Is(err, errLink) {
		t.Errorf("%v, want the hard link refused", err)
	}
	if _, err := os.Stat(filepath.Join(to, "raw", "s.jsonl.gz")); !os.IsNotExist(err) {
		t.Errorf("sent: %v", err)
	}
}
