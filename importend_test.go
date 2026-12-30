package main

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// SPEC E4: an import's end never holds up another writer. A reader on an older snapshot (a hook, a search, stats) made
// the truncating checkpoint at the end of every import keep the write lock while it waited for that reader, so a
// command's write right after a Stop hook waited and failed with "database is locked" (2026-12-23, three times).
func TestImportEndDoesNotHoldWriters(t *testing.T) {
	p := filepath.Join(t.TempDir(), "trace.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("create table w(x)"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	reader, err := openReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	reader.SetMaxOpenConns(1)
	if _, err := reader.Exec("begin"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := reader.QueryRow("select count(*) from w").Scan(&n); err != nil { // the reader's snapshot starts here
		t.Fatal(err)
	}
	const held = 2 * time.Second
	done, wrote := make(chan error, 1), make(chan struct{})
	go func() {
		done <- importLocked(p, tryLock, func(db *sql.DB) error {
			_, err := db.Exec("insert into w values (1)") // newer than the reader's snapshot
			close(wrote)
			return err
		})
	}()
	select { // the reader's hold counts from the import's write (branch review a0f015c0bf1a730f)
	case <-wrote:
	case err := <-done: // the import ended before its run: no lock or no store (branch review bf3f39b445d86ef6)
		select {
		case <-wrote: // or it wrote and ended already: both were ready (publish review trace-3278edddfb60-8d037a1d46f3)
			done <- err
		default:
			t.Fatalf("the import ended before writing: %v", err)
		}
	}
	released := time.AfterFunc(held, func() { reader.Exec("rollback") })
	defer released.Stop()
	time.Sleep(200 * time.Millisecond) // the import returns from its run and starts its checkpoint

	writer, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	start := time.Now()
	if _, err := writer.Exec("insert into w values (2)"); err != nil {
		t.Errorf("a write after an import: %v", err)
	}
	if d := time.Since(start); d > held/2 {
		t.Errorf("a write after an import waited %v for a reader the import's checkpoint waited on", d.Round(time.Millisecond))
	}
	if err := <-done; err != nil {
		t.Errorf("the import: %v", err)
	}
}
