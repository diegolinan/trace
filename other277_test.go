package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

// SPEC I8b, task 277: search, resume, task and rule on another store with no -archive change not a byte of it and
// leave no lock beside it; a write there is refused; a path that is not there errors and makes nothing; a store that
// lacks part of this TRACE's schema is refused as it is.
func TestOtherStoreIsReadAsItIs(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "first words")))
	other := filepath.Join(root, "other", "trace.db")
	tkTrace(t, root, "import", "-db", other, "-archive", "") // a current store, made on purpose
	os.Remove(other + ".lock")                              // that import's own
	before, err := os.ReadFile(other)
	if err != nil {
		t.Fatal(err)
	}
	same := func(what string) {
		t.Helper()
		if now, err := os.ReadFile(other); err != nil || !bytes.Equal(before, now) {
			t.Errorf("%s changed the other store (%v)", what, err)
		}
		if _, err := os.Stat(other + ".lock"); !os.IsNotExist(err) {
			t.Errorf("%s left a lock beside it: %v", what, err)
		}
	}
	// no session id: the session searching is not left out of its own hits
	if out, errOut, code := runTrace(t, root, "", nil, "search", "-db", other, "first"); code != 0 || !strings.Contains(out, "»first« words") {
		t.Errorf("search of the other store: exit %d\n%s\n%s", code, out, errOut)
	}
	same("search")
	for _, args := range [][]string{{"resume", "-db", other}, {"task", "list", "-db", other}, {"rule", "list", "-db", other}} {
		if _, errOut, code := runTrace(t, root, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, args...); code != 0 {
			t.Errorf("%s: exit %d\n%s", strings.Join(args, " "), code, errOut)
		}
		same(args[0])
	}
	if _, _, code := runTrace(t, root, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, "task", "add", "-db", other, "-text", "a write"); code == 0 {
		t.Error("task add wrote into another store opened read-only")
	}
	same("task add")

	// a store named board.html: task board would write the board over it (review c44e35fa13934e09)
	board := filepath.Join(root, "b", "board.html")
	os.MkdirAll(filepath.Dir(board), 0o755)
	os.WriteFile(board, before, 0o644)
	if _, _, code := runTrace(t, root, "", nil, "task", "board", "-db", board); code == 0 {
		t.Error("task board wrote over the store")
	}
	if now, _ := os.ReadFile(board); !bytes.Equal(before, now) {
		t.Error("task board changed a store named board.html")
	}

	// board.html a hard link to the store: refused, the store whole (review 53833841c41cc4ce); then the board is
	// written, and written again
	link := filepath.Join(root, "other", "board.html")
	if err := os.Link(other, link); err != nil {
		t.Fatal(err)
	}
	if _, _, code := runTrace(t, root, "", nil, "task", "board", "-db", other); code == 0 {
		t.Error("task board wrote through a hard link to the store")
	}
	same("task board through a hard link")
	os.Remove(link)
	for i := 0; i < 2; i++ {
		if _, errOut, code := runTrace(t, root, "", nil, "task", "board", "-db", other); code != 0 {
			t.Errorf("task board, run %d: exit %d\n%s", i+1, code, errOut)
		}
	}
	same("task board")

	missing := filepath.Join(root, "nope", "sub", "trace.db")
	if _, _, code := runTrace(t, root, "", nil, "search", "-db", missing, "first"); code == 0 {
		t.Error("search of a store not there succeeded")
	}
	if _, err := os.Stat(filepath.Join(root, "nope")); !os.IsNotExist(err) {
		t.Errorf("a missing store's folder was made: %v", err)
	}

	for name, change := range map[string]string{"version": "pragma user_version = 1", "column": "alter table source_file drop column bad_lines"} {
		old := filepath.Join(root, name, "trace.db")
		os.MkdirAll(filepath.Dir(old), 0o755)
		os.WriteFile(old, before, 0o644)
		db, err := driver.Open(fileURI(old), func(c *sqlite3.Conn) error { return fts5.Register(c) })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(change); err != nil {
			t.Fatal(name, err)
		}
		db.Close()
		was, _ := os.ReadFile(old)
		_, errOut, code := runTrace(t, root, "", nil, "search", "-db", old, "first")
		if code == 0 || !strings.Contains(errOut, "not a store this TRACE reads as it is") {
			t.Errorf("%s: exit %d\n%s", name, code, errOut)
		}
		if now, _ := os.ReadFile(old); !bytes.Equal(was, now) {
			t.Errorf("%s: the older store was changed", name)
		}
	}
}
