package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SPEC A11a: while another process holds the store's write lock, a prompt's hook still answers within its share of the
// host's 10 s limit, with the time and without what it could not write. Before, each write waited out SQLite's 10 s
// busy timeout, so the host cancelled the hook and the prompt went without its context (2026-12-09, 12-14, 12-16).
func TestPromptHookDoesNotWaitOutABusyStore(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "trace.db")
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
	var w bytes.Buffer
	start := time.Now()
	err = ruleHook(hookInput{Event: "UserPromptSubmit", SessionID: "s1", Cwd: dir, Prompt: "hola"}, "r", "claude-code", p, false, &w)
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the prompt hook took %v with the store busy; the host cancels it at 10 s", took)
	}
	if err != nil || !strings.Contains(w.String(), "Now: ") {
		t.Errorf("the prompt went without its time: %v %q", err, w.String())
	}
	// the second is the whole hook's, not each write's: ten rules shown for the first time are ten writes
	hd, err := openHookDB(p)
	if err != nil {
		t.Fatal(err)
	}
	defer hd.Close()
	first := firstShow(hd, hookInput{SessionID: "s1"})
	time.Sleep(1200 * time.Millisecond) // a slow check before the writes: only waiting for the lock counts
	released := make(chan struct{})
	go func() { time.Sleep(100 * time.Millisecond); hold.Exec("rollback"); close(released) }()
	if !first("rule", 99) { // the lock is let go 0.1 s into the write, more than a second after opening
		t.Fatal("a rule shown before")
	}
	<-released
	if !first("rule", 98) {
		t.Fatal("a rule shown before")
	}
	if n := mutStr(t, hd, "select count(*) from about_shown"); n != "2" {
		t.Fatalf("a write after a slow step was dropped: %s rows", n)
	}
	if _, err := hold.Exec("begin immediate"); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	for id := int64(1); id <= 10; id++ {
		first("rule", id)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("ten writes took %v with the store busy, want one second in all", took)
	}
}

// SPEC A11a: a store that needs a migration cannot be opened while another process writes; the hook tries once and
// goes without it, instead of each of its parts trying again with a second of its own.
func TestPromptHookOpensABusyStoreOnce(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "trace.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("alter table task drop column zone"); err != nil { // as a store from before the column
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
	var w bytes.Buffer
	start := time.Now()
	err = ruleHook(hookInput{Event: "UserPromptSubmit", SessionID: "s1", Cwd: dir, Prompt: "hola"}, "r", "claude-code", p, false, &w)
	if took := time.Since(start); took > 2500*time.Millisecond {
		t.Errorf("the prompt hook took %v opening a store it could not migrate", took)
	}
	if err != nil || !strings.Contains(w.String(), "Now: ") {
		t.Errorf("the prompt went without its time: %v %q", err, w.String())
	}
}

// SPEC C3, A11a: a check's run is logged even when another process holds the lock past the hook's second, and a
// check that failed before the call still stops it: the verdict is taken when the check ends, not after the log.
func TestCheckRunLoggedThroughABusyStore(t *testing.T) {
	p := filepath.Join(t.TempDir(), "trace.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	hd, err := openHookDB(p)
	if err != nil {
		t.Fatal(err)
	}
	defer hd.Close()
	hold, err := openBrief(p)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	hold.SetMaxOpenConns(1)
	if _, err := hold.Exec("begin immediate"); err != nil {
		t.Fatal(err)
	}
	go func() { time.Sleep(2 * time.Second); hold.Exec("rollback") }()
	start := time.Now()
	if logCheckRun(hd, []any{"t", "s", "n", "Bash", "x", true, ""}) {
		t.Fatal("a run logged while another process holds the lock")
	}
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Errorf("a check's first log waited %v for the lock; it takes no check's time", took)
	}
	cs := []check{{Name: "commit", On: "Bash", Match: `^git commit`, Run: "lint", Before: true}}
	fail := func(context.Context, string, string, ...string) (string, error) {
		return "broken\n", errors.New("exit status 1")
	}
	in := hookInput{SessionID: "s", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"git commit -m x"}`), Cwd: "w"}
	if got := runChecks(storeOf(hd), in, cs, fail); !strings.Contains(got, `"commit" failed`) {
		t.Errorf("the failed check did not stop the call: %q", got)
	}
	if n := count(t, hd, "select count(*) from check_run"); n != 1 {
		t.Errorf("runs logged through a lock held 2 s: %d, want 1", n)
	}
}

// SPEC A11a, C3: a check's run is logged even when the hook could not open the store because it needed a migration
// while another process held the lock; the store is opened again after the verdicts.
func TestCheckRunLoggedWhenTheStoreOpensLate(t *testing.T) {
	p := filepath.Join(t.TempDir(), "trace.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("alter table task drop column zone"); err != nil { // as a store from before the column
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
	go func() { time.Sleep(2 * time.Second); hold.Exec("rollback") }()
	cs := []check{{Name: "commit", On: "Bash", Match: `^git commit`, Run: "lint", Before: true}}
	fail := func(context.Context, string, string, ...string) (string, error) {
		return "broken\n", errors.New("exit status 1")
	}
	in := hookInput{SessionID: "s", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"git commit -m x"}`), Cwd: "w"}
	store := &lazyStore{path: p}
	defer store.close()
	if got := runChecks(store, in, cs, fail); !strings.Contains(got, `"commit" failed`) {
		t.Errorf("the failed check did not stop the call: %q", got)
	}
	after, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	defer after.Close()
	if n := count(t, after, "select count(*) from check_run"); n != 1 {
		t.Errorf("runs logged after the store opened late: %d, want 1", n)
	}
}

// SPEC C2, C3: a check that used its whole limit leaves 3 s to log; a store that opens late in them is still used.
func TestCheckRunLoggedWhenTheLockClearsLate(t *testing.T) {
	old := checkLimit
	checkLimit = time.Second
	t.Cleanup(func() { checkLimit = old })
	p := filepath.Join(t.TempDir(), "trace.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("alter table task drop column zone"); err != nil {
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
	// open fails at 1 s, the check runs to 2 s, a reopen fails at 3 s; the lock clears at 3.5 s, before 1+1+3 = 5 s
	go func() { time.Sleep(3500 * time.Millisecond); hold.Exec("rollback") }()
	cs := []check{{Name: "commit", On: "Bash", Match: `^git commit`, Run: "lint"}}
	slow := func(context.Context, string, string, ...string) (string, error) {
		time.Sleep(time.Second)
		return "broken", errors.New("exit status 1")
	}
	in := hookInput{SessionID: "s", ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"git commit -m x"}`), Cwd: "w"}
	store := &lazyStore{path: p}
	defer store.close()
	runChecks(store, in, cs, slow)
	after, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	defer after.Close()
	if n := count(t, after, "select count(*) from check_run"); n != 1 {
		t.Errorf("runs logged when the lock cleared in the last seconds: %d, want 1", n)
	}
}

// SPEC A11a: the row that records a hook's output size (K2) is written with the hooks' short wait, after the output:
// the host waits for the process to end, so a 10 s wait here held the prompt as long as before the fix.
func TestHookOutRowDoesNotWaitOutABusyStore(t *testing.T) {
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
	start := time.Now()
	logHookOut(p, hookInput{Event: "UserPromptSubmit", SessionID: "s1"}, "Now: Saturday.")
	if took := time.Since(start); took > 2500*time.Millisecond {
		t.Errorf("recording the output size took %v with the store busy", took)
	}
}
