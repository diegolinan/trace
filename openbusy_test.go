package main

import (
	"path/filepath"
	"testing"
)

// Opening a current store takes no write lock: a command that only reads opens while another process writes (task
// 157; before, every open ran an update and waited out the busy timeout, then failed).
func TestOpenWhileAnotherWrites(t *testing.T) {
	p := filepath.Join(t.TempDir(), "trace.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	hold, err := openBrief(p)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	hold.SetMaxOpenConns(1)
	if _, err := hold.Exec("begin immediate"); err != nil {
		t.Fatal(err)
	}
	defer hold.Exec("rollback")
	again, err := openDB(p) // the held lock would make a write here wait out the busy timeout and fail
	if err != nil {
		t.Fatalf("open while another writes: %v", err)
	}
	defer again.Close()
	var n int
	if err := again.QueryRow(`select count(*) from task`).Scan(&n); err != nil {
		t.Errorf("read while another writes: %v", err)
	}
}
