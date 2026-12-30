package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Task 189 (agreed with Codex, advise trace-189): an HTTP(S) URL's credentials with a blank for the scheme's colon
// (https //u:p@h) are covered, with the @; a blank for both colons is ordinary text (review 6b3bdd4f), and evidence is
// redacted before its punctuation becomes blanks;
// an API key's quoted value holding a blank is covered to its closing quote, 16 characters or more; a token's is not,
// as a parser's words have that shape.
func TestSpacedURLAndQuotedKeyWithABlank(t *testing.T) {
	for _, c := range []struct{ in, gone string }{
		{"see https //user:" + "hunter2pass@host/x", "hunter2pass"},
		{`API_KEY="abcdefghijklmnopqr ` + `stuvwxyz12345678" next`, "stuvwxyz"},
		{`export API_KEY='abcdefghijklmnopqr ` + `stuvwxyz12345678' next`, "stuvwxyz"},
		{`OPENAI_API_KEY="abc \" def ` + `ghijklmnopqrstu" next`, "ghijklm"}, // an escaped quote inside
	} {
		got, _ := redact(c.in)
		if strings.Contains(got, c.gone) || !strings.Contains(got, "[REDACTED:") {
			t.Errorf("redact(%q) = %q", c.in, got)
		}
		if strings.HasSuffix(c.in, " next") && !strings.HasSuffix(got, " next") {
			t.Errorf("redact(%q) = %q: the text after the closing quote is gone", c.in, got)
		}
	}
	for _, plain := range []string{
		"https //example.com/path and more", // no credentials
		"https //example.com and mail a@b",
		"https //example.com alice@example.org", // a blank for both colons is ordinary text (review 6b3bdd4fe1905ca6)
		`unexpected token: "return"`,      // a parser's words: under 16
		`API_KEY="short one" and more`,     // under 16
		`a="x" API_KEY="ab cd" b="y z"`,    // neighbouring fields, a short value
		`unexpected token: "hello world again"`, // a token's quoted value holds no blank (tests of review 6)
	} {
		if got, _ := redact(plain); got != plain {
			t.Errorf("redact(%q) = %q", plain, got)
		}
	}
}

// Branch review b83bb3255b473404: a password holding a colon is two words once spaced, so evidence is redacted before
// JSON's punctuation becomes blanks; a spaced URL needs no word boundary before it (_https in Markdown).
func TestEvidenceRedactedBeforeSpacing(t *testing.T) {
	text, q := evidenceWords(`{"url":"https://user:pass:`+`word@host/x","note":"the deploy failed again today"}`, "the deploy failed again")
	if q == nil || strings.Contains(text, "pass") || strings.Contains(text, "word@") {
		t.Errorf("evidence text %q, words %q", text, q)
	}
	if got, _ := redact("_https //user:" + "password@host"); strings.Contains(got, "password") {
		t.Errorf("redact = %q", got)
	}
}

// Publish review trace-629aad92578a-f5e5902ddda9: a single-quoted API key value does not cross a JSON string's end.
func TestQuotedKeyStaysInItsJSONString(t *testing.T) {
	in := `{"a":"API_KEY='abc def","status":"it's ok"}`
	if got, _ := redact(in); !strings.Contains(got, `"status":"it's ok"`) || !json.Valid([]byte(got)) {
		t.Errorf("redact(%q) = %q", in, got)
	}
	in = `export API_KEY='abc"def ` + `ghijklmnop' next` // outside JSON a " may be in the value
	if got, _ := redact(in); strings.Contains(got, "ghijklmnop") || !strings.HasSuffix(got, " next") {
		t.Errorf("redact(%q) = %q", in, got)
	}
}

// Branch review 56bddf084acf97db (decision #200): the blank-free API key or token pattern's single-quoted value does
// not cross a JSON string's end either; outside JSON it is covered as before.
func TestBlankFreeQuotedKeyStaysInItsJSONString(t *testing.T) {
	for _, in := range []string{`{"a":"API_KEY='abc","status":"it's ok"}`, `{"a":"TOKEN='abc","status":"it's ok"}`} {
		if got, _ := redact(in); !strings.Contains(got, `"status":"it's ok"`) || !json.Valid([]byte(got)) {
			t.Errorf("redact(%q) = %q", in, got)
		}
	}
	for _, in := range []string{`export API_KEY='abcdefghijklmnop` + `qrstuv' next`, `export TOKEN='abcdefghijklmnop` + `qrstuv' next`} {
		if got, _ := redact(in); strings.Contains(got, "qrstuv") || !strings.HasSuffix(got, " next") {
			t.Errorf("redact(%q) = %q", in, got)
		}
	}
}

// Advise trace-232 (on branch review ec6e90e4bc8f01e6): in JSON a " right after API_KEY= closes the string it is in, so
// the quoted-with-blanks form takes no value there: the array keeps its three elements.
func TestQuotedKeyWithBlanksTakesNoJSONStringEnd(t *testing.T) {
	in := `["API_KEY=", 1234567890123456, "ok"]`
	if got, _ := redact(in); got != in {
		t.Errorf("redact(%q) = %q", in, got)
	}
}

// Publish review trace-629aad92578a-25bab1961f87 (advise trace-232): a tool call as shown reads a key's quoted value in
// its JSON form, so the fields after it stay.
func TestPrefixedToolCallKeyStaysInItsString(t *testing.T) {
	for _, in := range []string{`Bash {"a":"API_KEY='abc def","status":"it's ok"}`, `Bash {"a":"API_KEY='abc","status":"it's ok"}`,
		`Bash {"a":["API_KEY=", 1234567890123456, "ok"]}`} {
		if got, _ := redact(in); got != in {
			t.Errorf("redact(%q) = %q", in, got)
		}
	}
}
