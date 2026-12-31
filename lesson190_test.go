package main

import (
	"strings"
	"testing"
)

// Task 190: compact JSON whose only secret-like words are a tokenizer, a context-window count or a field whose secret
// was already redacted whole splits at JSON's punctuation like any other result; the secret is never stored.
func TestLessonEvidenceBesideARedactedSecret(t *testing.T) {
	root := tkRoot(t, mutLines(
		mutWith(mutUser("u1", 0, "probá la base"), "cwd", lsDir),
		mutWith(mutToolResult("r1", 1, "x1", "first", false), "cwd", lsDir),
	))
	rdRun(t, root, "task", "list") // imports the session
	db := tkStore(t, root)
	add := func(result, ev string) (string, int) {
		t.Helper()
		// each case alone: the session's cap of lessons and the duplicate check must not be what refuses it
		if _, err := db.Exec(`delete from lesson`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`update event set text = ? where kind = 'tool_result'`, result); err != nil {
			t.Fatal(err)
		}
		out, errOut, code := rdRun(t, root, "lesson", "add", "-text", "the base answers in compact JSON", "-evidence", ev)
		return out + errOut, code
	}
	for _, c := range []struct{ result, ev string }{
		{`{"password":"abc123","status":"ok","region":"east"}`, "status ok region east"},
		{`{"api_key":"[REDACTED:assigned-secret]","status":"ok","region":"east"}`, "status ok region east"},
		{`{"status":"ok","tokenizer":"bpe","count":3}`, "status ok tokenizer bpe"},
		{`{"status":"ok","tokens_in_context_window":1200,"count":3}`, "status ok tokens_in_context_window 1200"},
		{`{"note":"tokenizer tokenizer","status":"ok","region":"east"}`, "status ok region east"},               // review 4509279e9df00b17
		{`{"tokenizer":"[REDACTED:assigned-secret]","status":"ok","region":"east"}`, "status ok region east"}, // the same
	} {
		if out, code := add(c.result, c.ev); code != 0 || !strings.Contains(out, "recorded") {
			t.Errorf("%s: evidence %q refused: %q", c.result, c.ev, out)
		}
		if got := mutStr(t, db, `select evidence from lesson`); got != c.ev {
			t.Errorf("%s: stored %q", c.result, got)
		}
	}
	// Still at spaces only, as the redactor leaves them: a marker with a fragment glued (under a password key the
	// redactor takes the whole value, fragment too), a key that is no plain name, another secret-named field, a tokens
	// field that is no count, a context-window field holding a string.
	for _, r := range []string{`{"note":"[REDACTED:assigned-secret]xyz","status":"ok","region":"east"}`,
		`{"note":"[REDACTED:secret-1234]","status":"ok","region":"east"}`, // a kind the redactor never writes (review 0a6768caf196e8b9)
		`{"violet:paper:lantern":"[REDACTED:assigned-secret]","status":"ok","region":"east"}`,
		`{"api_key":"[REDACTED:assigned-secret]","secret_hint":"violet","status":"ok","region":"east"}`,
		`{"tokens_backup":123456,"status":"ok","region":"east"}`,
		`{"tokens_in_context_window":"violet","status":"ok","region":"east"}`} {
		if out, code := add(r, "status ok region east"); code == 0 || !strings.Contains(out, "no tool result of this session holds those words") {
			t.Errorf("%s split at JSON's punctuation: %q", r, out)
		}
	}
}

// Task 190: only a whole tokenizer word is taken out; one glued to a secret's name still names it.
func TestTokenizedPasswordStillNamesASecret(t *testing.T) {
	// the last three name no secret but through their token: glued to a word, a digit, another script (review bc9cb1fb77d82b99)
	for _, s := range []string{`tokenized_password status ok region east`, `pre_tokenizer_secret status ok`, `pre_tokenizer status ok`,
		`tokenizer2 status ok`, `{"tokenizer密钥":"violet:paper:lantern","status":"ok"}`} {
		if splitsAtJSON(s) {
			t.Errorf("%q splits at JSON's punctuation", s)
		}
	}
	if !splitsAtJSON(`{"tokenizer":"bpe","status":"ok"}`) {
		t.Error("a tokenizer alone keeps the result at spaces")
	}
}
