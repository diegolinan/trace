package main

import (
	"io"
	"strings"
	"testing"
)

func TestPAGEReviewRuleReadingRedactsSecrets(t *testing.T) {
	root := ruleRoot(t)
	token := "gh" + "p_" + strings.Repeat("Q7", 18)
	tkTrace(t, root, "rule", "add", "-quote", "trabajamos TDD y SDD", "-text", "Use "+token)
	db := tkStore(t, root)
	if got := mutStr(t, db, "select reading from rule where id = 1"); strings.Contains(got, token) {
		t.Error("rule add persisted the synthetic secret verbatim")
	}
	tkTrace(t, root, "rule", "text", "-text", "Rotate "+token, "1")
	if got := mutStr(t, db, "select reading from rule where id = 1"); strings.Contains(got, token) {
		t.Error("rule text persisted the synthetic secret verbatim")
	}
}

func TestPAGEReviewRuleReplacementIsAtomic(t *testing.T) {
	root := ruleRoot(t)
	tkTrace(t, root, "rule", "add", "-quote", "trabajamos TDD y SDD")
	db := tkStore(t, root)
	if _, err := db.Exec(`create trigger page_fail_replace before update of out_at on rule begin select raise(abort, 'simulated write failure'); end`); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := rdRun(t, root, "rule", "add", "-quote", "de acá en más", "-replaces", "1")
	if code == 0 {
		t.Errorf("replacement reported success despite failed write: %s %s", out, errOut)
	}
	if got := mutStr(t, db, "select count(*) from rule where out_at is null"); got != "1" {
		t.Errorf("active rules after failed replacement = %s, want 1", got)
	}
}

func TestPAGEReviewRepeatingCloseIsAtomic(t *testing.T) {
	root := ruleRoot(t)
	tkTrace(t, root, "task", "add", "-text", "daily reminder", "-at", "2030-01-01T10:00:00Z", "-every", "day")
	db := tkStore(t, root)
	if _, err := db.Exec(`create trigger page_fail_next before insert on task begin select raise(abort, 'simulated write failure'); end`); err != nil {
		t.Fatal(err)
	}
	if err := taskClose(db, []string{"done", "1"}, false, io.Discard); err == nil {
		t.Fatal("expected write failure")
	}
	if got := mutStr(t, db, "select count(*) from task where closed_at is null"); got != "1" {
		t.Errorf("open reminders after failed completion = %s, want 1: series lost", got)
	}
}
