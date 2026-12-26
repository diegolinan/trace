package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// Review b49c4181: a fragment glued to an old marker through a JSON escape (\u002e is ".") is the secret's too.
func TestSwallowGluedThroughAnEscape(t *testing.T) {
	in := `{"key":"[REDACTED:sk-key]\u002e` + frag213 + `","n":1}`
	if got := swallowGlued(in); got != `{"key":"[REDACTED:sk-key]","n":1}` {
		t.Errorf("%s => %s", in, got)
	}
	if got := swallowGlued(`{"a":"[REDACTED:sk-key]\n next"}`); got != `{"a":"[REDACTED:sk-key]\n next"}` {
		t.Errorf("an escaped blank ends the run: %s", got)
	}
}

// Review b49c4181: a JSON value a pattern takes only part of (a space in it) is taken whole, so no suffix is left and
// the text stays JSON.
func TestJSONValueTakenWhole(t *testing.T) {
	for _, in := range []string{`{"token":"abcdefghijklmnop privatevalue","n":1}`, `{"password":"abc def","n":1}`, `{"api_key":"abcdefghijklmnopqrstu v","n":1}`} {
		got := redacted(in)
		if strings.Contains(got, "privatevalue") || strings.Contains(got, `def"`) || strings.Contains(got, ` v"`) || !json.Valid([]byte(got)) || !strings.Contains(got, `"n":1`) {
			t.Errorf("%s => %s", in, got)
		}
	}
}

// Review b49c4181: rule add's list of the last messages, when no quote matches, shows an unmended event as search does.
func TestRuleMissListsNoUnmendedFragment(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"s1": {
		{"2026-11-10T10:00:00Z", "prompt", "Bearer [REDACTED:sk-key]." + frag213 + " ok"}}})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `insert into mend_state(scope, fingerprint, cursor, top) values ('event', 'v0.3.117', 0, 2)
		on conflict(scope) do update set fingerprint = 'v0.3.117', cursor = 0, top = 2`)
	db.Close()
	_, errOut, code := rdRun(t, root, "rule", "add", "-quote", "words nobody wrote here")
	if code == 0 || strings.Contains(errOut, frag213) || !strings.Contains(errOut, "Bearer [REDACTED:sk-key] ok") {
		t.Errorf("exit %d:\n%s", code, errOut)
	}
}
