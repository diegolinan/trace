//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Task 281: -db <link>/../trace.db names the store in the folder above the link's target; the board goes there, not
// to the folder the path cleans to.
func TestBoardGoesToTheStoresRealFolder(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "first words")))
	real := filepath.Join(root, "real", "s")
	tkTrace(t, root, "import", "-db", filepath.Join(real, "trace.db"), "-archive", "")
	os.MkdirAll(filepath.Join(real, "sub"), 0o755)
	if err := os.Symlink(filepath.Join(real, "sub"), filepath.Join(root, "ln")); err != nil {
		t.Fatal(err)
	}
	dbPath := root + "/ln/../trace.db" // not filepath.Join: it would clean the case away
	if _, errOut, code := runTrace(t, root, "", nil, "task", "board", "-db", dbPath); code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	if !exists(filepath.Join(real, "board.html")) {
		t.Error("no board in the store's real folder")
	}
	if exists(filepath.Join(root, "board.html")) {
		t.Error("the board went to the folder the path cleans to")
	}
	// its own board, readable by all, is made private when written again (review aadd8ab8c9dc9e36)
	own := filepath.Join(real, "board.html")
	os.Chmod(own, 0o644)
	if _, errOut, code := runTrace(t, root, "", nil, "task", "board", "-db", filepath.Join(real, "trace.db")); code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	fi, err := os.Stat(own)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("the board written again is %v, want 0600", fi.Mode().Perm())
	}
}
