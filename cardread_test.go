package main

import (
	"path/filepath"
	"testing"
	"time"
)

// SPEC W (task 165): a tool call for which the card is not due decides so by reading, and takes no write lock, so it
// never waits for another process that holds the store; a due card is still decided and recorded in one transaction.
func TestCardNotDueTakesNoWriteLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "trace.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	card := "## Rules\n- keep it short"
	now := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)
	if _, reason, err := reinjection(db, "s1", 1000, card, 12, now); err != nil || reason != "start" {
		t.Fatalf("baseline: %q %v", reason, err)
	}
	hold, err := openBrief(p)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	hold.SetMaxOpenConns(1)
	if _, err := hold.Exec("begin immediate"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out, reason, err := reinjection(db, "s1", 1010, card, 12, now) // 10 tokens more: far from 12 cards' worth
	if took := time.Since(start); took > time.Second || err != nil || out != "" || reason != "" {
		t.Errorf("a call with nothing due waited %v for the lock: %q %q %v", took, out, reason, err)
	}
	hold.Exec("rollback")
	if out, reason, err := reinjection(db, "s1", 1000+12*len(card), card, 12, now); err != nil || reason != "threshold" || out == "" {
		t.Errorf("a due card: %q %q %v", out, reason, err)
	}
}
