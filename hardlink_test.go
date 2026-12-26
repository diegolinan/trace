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
	f, err := openCopy(dst)
	if err == nil {
		f.Close()
	}
	if !errors.Is(err, errLink) {
		t.Errorf("openCopy on a hard link: %v", err)
	}
	if b, _ := os.ReadFile(other); string(b) != "someone else's bytes" {
		t.Errorf("the other file became %q", b)
	}
}
