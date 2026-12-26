package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Review 9a371270: a file that happens to hold the temporary name is not the copy's to delete.
func TestWriteWholeKeepsAnUnrelatedTmp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "result.txt")
	os.WriteFile(path+".tmp", []byte("someone else's"), 0o644)
	if err := writeWhole(path, []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path + ".tmp"); string(b) != "someone else's" {
		t.Errorf("the unrelated file became %q", b)
	}
	if b, _ := os.ReadFile(path); string(b) != "new" {
		t.Errorf("written %q", b)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "result.txt.*.tmp")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
