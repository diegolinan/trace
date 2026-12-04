package main

import (
	"strings"
	"testing"
)

// SPEC D4: the card shows each rule without the reply it answered and without D9's text; the card after a compaction
// keeps D9's text.
func TestCardIsShort(t *testing.T) {
	smKeepCfg(t)
	cfg.Reinject = &reinjectCfg{}
	dbPath, db := ruleNetStore(t, 0)
	rzEvent(t, db, "s1", 1, "2026-12-03T10:00:00Z", "assistant", "reply", "¿Achico la tarjeta de reglas?")
	ev := ruleEvent(t, db, "s1", 2, "2026-12-03T10:01:00Z", "dale, achicala")
	ruleRow(t, db, ev, "dale, achicala", true, clockNow().UTC().Format("2006-01-02T15:04:05Z"), "")

	card, _ := sessionCard(db, "", "", "r", "claude-code", reinjectBudget())
	if !strings.Contains(card, `"dale, achicala"`) || strings.Contains(card, "(answering:") || strings.Contains(card, "rule add -quote") {
		t.Errorf("card:\n%s", card)
	}
	var w strings.Builder
	if err := compactCard(hookInput{Event: "SessionStart", Source: "compact", SessionID: "s1"}, dbPath, "r", "claude-code", &w); err != nil {
		t.Fatal(err)
	}
	if got := w.String(); !strings.Contains(got, `"dale, achicala"`) || strings.Contains(got, "(answering:") || strings.Count(got, "gives you a rule") != 1 {
		t.Errorf("card after a compaction:\n%s", got)
	}
}
