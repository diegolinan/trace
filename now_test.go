package main

import (
	"strings"
	"testing"
	"time"
)

// SPEC A11: a new session and a compacted one are told the local time and its zone, with nothing to run.
func TestSessionKnowsTheTime(t *testing.T) {
	smKeepCfg(t)
	cfg.Reinject = nil
	now := time.Date(2026, 12, 3, 7, 41, 0, 0, time.UTC)
	old := clockNow
	clockNow = func() time.Time { return now }
	t.Cleanup(func() { clockNow = old })
	want := "Now: " + showAt(now, time.Local) + ", by this computer's clock"

	db := rzDB(t)
	cwd := t.TempDir()
	rzSession(t, db, "s", projectRole(cwd), cwd, "2026-11-10T10:00:00Z", "2026-11-10T11:00:00Z", 60)
	for _, host := range []string{"claude-code", "codex"} {
		var b strings.Builder
		if err := hookBlockWith(db, "new", "startup", projectRole(cwd), host, cwd, "", &b); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(b.String(), want) {
			t.Errorf("%s start block lacks %q:\n%s", host, want, b.String())
		}
	}

	dbPath, _ := ruleNetStore(t, 0)
	for _, host := range []string{"claude-code", "codex"} {
		var w strings.Builder
		if err := compactCard(hookInput{Event: "SessionStart", Source: "compact", SessionID: "s1"}, dbPath, "r", host, &w); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.String(), want) {
			t.Errorf("%s card after a compaction lacks %q: %q", host, want, w.String())
		}
	}
}
