package main

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// Task 259 (publish review trace-736427cb26e8-34dff85ff619): the overlap check of rule add takes a quote in the same
// forms of a message ruleMessage takes it from: an unmended message's text as shown (its glued fragment gone) too.
func TestOverlapSeesTheShownText(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{`insert into session(id, host, role) values ('s1', 'claude-code', 'main')`,
		`insert into event(session_id, seq, ts, speaker, kind, text) values ('s1', 1, '2026-12-29T10:00:00Z', 'user', 'prompt', 'always hide [REDACTED:sk-key].fragment before publishing')`,
		`insert or replace into mend_state(scope, fingerprint, cursor, top) values ('event', 'older patterns', 0, 1)`} { // not mended yet
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	quote := ruleWords("always hide [REDACTED:sk-key]")
	ev, said, err := ruleMessage(db, "s1", quote, false, false)
	if err != nil {
		t.Fatalf("the quote is not found in the shown text: %v", err)
	}
	if _, err := db.Exec(`insert into rule(event_id, quote, decision, added_at) values (?, ?, 0, '2026-12-29T10:01:00Z')`, ev, said); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		quote string
		want  bool
	}{
		{"always hide [REDACTED:sk-key]", true},       // the same again
		{"hide [REDACTED:sk-key]", true},              // contained (2 words: whole message only, still overlapping)
		{"[REDACTED:sk-key] before publishing", true}, // partly
		{"before publishing", false},                  // after it
	} {
		id, err := overlapping(db, ev, ruleWords(c.quote), "")
		if err != nil {
			t.Fatal(err)
		}
		if (id != 0) != c.want {
			t.Errorf("%q: overlapping %d, want overlap %v", c.quote, id, c.want)
		}
	}
	// review 90ad76e03f308ac0: a record taken before from the stored text, its glued fragment included, overlaps a new
	// quote taken from the shown text
	if _, err := db.Exec(`update rule set quote = 'always hide [REDACTED:sk-key].fragment'`); err != nil {
		t.Fatal(err)
	}
	if id, err := overlapping(db, ev, quote, ""); err != nil || id == 0 {
		t.Errorf("a quote from the shown text passes over an older one from the stored text: %d, %v", id, err)
	}
	// review 8bfe5062ed5050ed: and after the event is mended (its fragment gone from the store), the older quote keeps it
	for _, q := range []string{`update event set text = 'always hide [REDACTED:sk-key] before publishing'`,
		`update mend_state set fingerprint = '` + patternFingerprint + `', cursor = 1, top = 1 where scope = 'event'`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, mended, _, _ := quotedMessage(db, ev); !mended {
		t.Fatal("the event is not mended")
	}
	if id, err := overlapping(db, ev, quote, ""); err != nil || id == 0 {
		t.Errorf("after the mend a new quote passes over an older one with the fragment: %d, %v", id, err)
	}
}

// Review 60dd880c9a875275: an older quote found as it is in the shown message is not cut there, so a message that
// holds the words with and without the fragment keeps two distinct quotes apart.
func TestOverlapKeepsAnOlderQuoteFoundAsItIs(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{`insert into session(id, host, role) values ('s1', 'claude-code', 'main')`,
		`insert into event(session_id, seq, ts, speaker, kind, text) values ('s1', 1, '2026-12-29T10:00:00Z', 'user', 'prompt', 'always hide [REDACTED:sk-key] then always hide [REDACTED:sk-key].fragment')`,
		`insert into rule(event_id, quote, decision, added_at) values (1, 'always hide [REDACTED:sk-key].fragment', 0, '2026-12-29T10:01:00Z')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, mended, _, _ := quotedMessage(db, 1); !mended {
		t.Fatal("the event is not mended")
	}
	if id, err := overlapping(db, 1, ruleWords("always hide [REDACTED:sk-key] then"), ""); err != nil || id != 0 {
		t.Errorf("a distinct quote was taken as overlapping #%d (%v)", id, err)
	}
}

// Publish review trace-c70935a08715-cac00a77791a: two quotes both placed in the shown text are compared there alone;
// the stored text, where a glued fragment moves one to another occurrence, does not decide.
func TestOverlapDecidedInTheShownText(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{`insert into session(id, host, role) values ('s1', 'claude-code', 'main')`,
		`insert into event(session_id, seq, ts, speaker, kind, text) values ('s1', 1, '2026-12-29T10:00:00Z', 'user', 'prompt', 'always hide [REDACTED:sk-key].fragment then always hide [REDACTED:sk-key] before publishing')`,
		`insert or replace into mend_state(scope, fingerprint, cursor, top) values ('event', 'older patterns', 0, 1)`,
		`insert into rule(event_id, quote, decision, added_at) values (1, 'always hide [REDACTED:sk-key]', 0, '2026-12-29T10:01:00Z')`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if id, err := overlapping(db, 1, ruleWords("[REDACTED:sk-key] before publishing"), ""); err != nil || id != 0 {
		t.Errorf("a distinct quote was refused as overlapping #%d (%v)", id, err)
	}
	if id, err := overlapping(db, 1, ruleWords("always hide [REDACTED:sk-key] then"), ""); err != nil || id == 0 {
		t.Errorf("an overlapping quote passed (%v)", err)
	}
}

// The known limit of SPEC D1 (review 541698e9365ee5c5, advise trace-259), pinned so it is not taken for a wish: an
// older quote that has to lose its glued fragment to be placed in the shown text is placed on the first occurrence
// there, so an overlap with the second one is missed.
func TestOverlapRewrittenOlderQuoteUsesFirstShownOccurrence(t *testing.T) {
	db := overlapStore(t, `always hide [REDACTED:sk-key] then always hide [REDACTED:sk-key].fragment`,
		`always hide [REDACTED:sk-key].fragment`)
	if id, err := overlapping(db, 1, ruleWords("then always hide"), ""); err != nil || id != 0 {
		t.Errorf("the documented limit changed: id %d, %v (update SPEC D1)", id, err)
	}
}

// Publish review trace-c70935a08715-b4b774a9df9a: the new quote keeps the occurrence it is taken from in the shown
// text; it is not searched again in the stored text, where it may land on the older quote's occurrence.
func TestOverlapNewQuoteKeepsItsOccurrence(t *testing.T) {
	db := overlapStore(t, `always hide [REDACTED:sk-key].one then always hide [REDACTED:sk-key] before publishing [REDACTED:sk-key].two`,
		`always hide [REDACTED:sk-key] before publishing [REDACTED:sk-key].two`)
	if id, err := overlapping(db, 1, ruleWords("always hide [REDACTED:sk-key]"), ""); err != nil || id != 0 {
		t.Errorf("a quote of the first occurrence was refused for the older quote of the second (id %d, %v)", id, err)
	}
}

// overlapStore is a store not yet mended holding one prompt and one rule quoting it.
func overlapStore(t *testing.T, prompt, quote string) *sql.DB {
	db, err := openDB(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{`insert into session(id, host, role) values ('s1', 'claude-code', 'main')`,
		`insert or replace into mend_state(scope, fingerprint, cursor, top) values ('event', 'older patterns', 0, 1)`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`insert into event(session_id, seq, ts, speaker, kind, text) values ('s1', 1, '2026-12-29T10:00:00Z', 'user', 'prompt', ?)`, prompt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`insert into rule(event_id, quote, decision, added_at) values (1, ?, 0, '2026-12-29T10:01:00Z')`, quote); err != nil {
		t.Fatal(err)
	}
	return db
}
