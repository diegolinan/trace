//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Review 53833841c41cc4ce: board.html beside a store that is a link (to its -wal, or any file) is refused, never
// written through.
func TestBoardRefusesALink(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "first words")))
	other := filepath.Join(root, "other", "trace.db")
	tkTrace(t, root, "import", "-db", other, "-archive", "")
	kept := filepath.Join(root, "other", "kept")
	os.WriteFile(kept, []byte("uncheckpointed"), 0o644)
	if err := os.Symlink(kept, filepath.Join(root, "other", "board.html")); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runTrace(t, root, "", nil, "task", "board", "-db", other); code == 0 {
		t.Error("task board wrote through a link")
	}
	if b, _ := os.ReadFile(kept); string(b) != "uncheckpointed" {
		t.Errorf("the linked file became %q", b)
	}
}
