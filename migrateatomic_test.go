package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A column and its fill are one step: when the fill fails (another process held the lock past a hook's second, SPEC
// A11a), the column is not left added and empty, so the next opening fills it, and no import truncates the archives
// its zeros would describe.
func TestColumnAndItsFillAreAdded(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "trace.db")
	arch := filepath.Join(dir, "a.jsonl")
	if err := os.WriteFile(arch, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"insert into source_file(host, path, archived_as) values ('claude-code', 'x.jsonl', '" + filepath.ToSlash(arch) + "')",
		"alter table source_file drop column archive_bytes", // as a store from before the column
		"create trigger stop_fill before update on source_file begin select raise(abort, 'duplicate column? no: the fill was stopped'); end",
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(s, err)
		}
	}
	db.Close()
	if d, err := openDB(p); err == nil {
		d.Close()
		t.Fatal("the fill was stopped, yet the store opened")
	}
	ro, err := openBrief(p)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	ro.QueryRow("select count(*) from pragma_table_info('source_file') where name = 'archive_bytes'").Scan(&n)
	if n != 0 {
		t.Error("the column was left added without its fill")
	}
	if _, err := ro.Exec("drop trigger stop_fill"); err != nil {
		t.Fatal(err)
	}
	ro.Close()
	db, err = openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := count(t, db, "select archive_bytes from source_file"); got != 10 {
		t.Errorf("archive_bytes %d after the next opening, want 10", got)
	}
}
