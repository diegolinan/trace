package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

// Task 281 (SPEC T24): task board writes over its own board.html only: not a user's file, not another store's board
// copied in, not an older TRACE's board, not a hard link (to a user's file or to its own board).
func TestBoardWrittenOnlyOverItsOwn(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "first words")))
	store := func(dir string) string {
		p := filepath.Join(root, dir, "trace.db")
		tkTrace(t, root, "import", "-db", p, "-archive", "")
		return p
	}
	board := func(dbPath string) (string, int) {
		_, errOut, code := runTrace(t, root, "", nil, "task", "board", "-db", dbPath)
		return errOut, code
	}
	a := store("a")
	own := filepath.Join(root, "a", "board.html")
	for i := 0; i < 2; i++ {
		if errOut, code := board(a); code != 0 {
			t.Fatalf("own board, run %d: exit %d\n%s", i+1, code, errOut)
		}
	}
	page, err := os.ReadFile(own)
	if err != nil || !strings.Contains(string(page), "TRACE Tasks") {
		t.Fatalf("own board: %v", err)
	}
	refused := func(what, dir, kept string, content []byte) {
		t.Helper()
		if errOut, code := board(store(dir)); code == 0 {
			t.Errorf("%s: written over", what)
		} else if !strings.Contains(errOut, "nothing written") {
			t.Errorf("%s: %s", what, errOut)
		}
		if b, err := os.ReadFile(kept); err != nil || string(b) != string(content) {
			t.Errorf("%s: changed (%v)", what, err)
		}
	}
	put := func(dir, name string, b []byte) string {
		p := filepath.Join(root, dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	refused("a user's file", "u", put("u", "board.html", []byte("mine")), []byte("mine"))
	refused("another store's board", "c", put("c", "board.html", page), page)
	legacy := []byte("<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>TRACE Tasks</title>")
	refused("an older TRACE's board", "o", put("o", "board.html", legacy), legacy)
	refused("an empty file", "e", put("e", "board.html", nil), nil)
	refused("half a board's header", "p", put("p", "board.html", page[:40]), page[:40])
	// a refresh cut short leaves its header and a tail: the next run rewrites it whole (review fee720448d743ad9)
	if err := os.WriteFile(own, append(append([]byte{}, page...), strings.Repeat("CUT SHORT ", 100000)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if errOut, code := board(a); code != 0 {
		t.Fatalf("a board cut short: exit %d\n%s", code, errOut)
	}
	if b, _ := os.ReadFile(own); strings.Contains(string(b), "CUT SHORT") || !strings.HasSuffix(strings.TrimSpace(string(b)), "</html>") {
		t.Errorf("a board cut short was not rewritten whole (%d bytes)", len(b))
	}
	notes := put("h", "notes.html", []byte("notes"))
	if err := os.Link(notes, filepath.Join(root, "h", "board.html")); err != nil {
		t.Fatal(err)
	}
	refused("a hard link to a user's file", "h", notes, []byte("notes"))
	linked, err := os.ReadFile(own) // as it is now: the cut-short run above wrote it again, its time maybe changed
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Link(own, filepath.Join(root, "a", "kept.html")); err != nil {
		t.Fatal(err)
	}
	if _, code := board(a); code == 0 {
		t.Error("its own board hard-linked: written over")
	}
	if b, err := os.ReadFile(filepath.Join(root, "a", "kept.html")); err != nil || string(b) != string(linked) {
		t.Errorf("the hard-linked board changed (%v)", err)
	}

	// a store with a view named pragma_database_list cannot send its board elsewhere (review 1fe4bb9b15faad53)
	v := store("v")
	elsewhere := filepath.Join(root, "elsewhere", "trace.db")
	os.MkdirAll(filepath.Dir(elsewhere), 0o755)
	db, err := driver.Open(fileURI(v), func(c *sqlite3.Conn) error { return fts5.Register(c) })
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`create view pragma_database_list as select 0 as seq, 'main' as name, '` + strings.ReplaceAll(elsewhere, "'", "''") + `' as file`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if errOut, code := board(v); code != 0 {
		t.Fatalf("a store with the view: exit %d\n%s", code, errOut)
	}
	if exists(filepath.Join(root, "elsewhere", "board.html")) || !exists(filepath.Join(root, "v", "board.html")) {
		t.Error("the board followed the store's view, not the file SQLite opened")
	}
}
