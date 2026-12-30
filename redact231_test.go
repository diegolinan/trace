package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Task 231: a cookie key's array with arrays inside is covered whole; the first ] no longer ends it, so nothing after
// it shows, the fields beside it stay and the text stays JSON (agreed with Codex, advise trace-231).
func TestNestedCookieArrayCoveredWhole(t *testing.T) {
	for _, in := range []string{
		`{"cookie":[["a=1"],"sid=privatevalue"],"n":1}`,
		`{"cookie":[["a=1",["b=2"]],"sid=privatevalue"],"n":1}`,
		`{"cookie":[{"name":"sid","value":"privatevalue"},["x"]],"n":1}`,
		`{"cookie":["a]b","sid=privatevalue"],"n":1}`,
		`{"cookie":[[[[["deep"]]]],"sid=privatevalue"],"n":1}`, // depth 5
		`{"cookie":["say \"]\" then",["sid=privatevalue"]],"n":1}`, // an escaped quote before a ] inside a string
	} {
		got, _ := redact(in)
		if want := `{"cookie":"[REDACTED:cookie]","n":1}`; got != want || !json.Valid([]byte(got)) {
			t.Errorf("redact(%q) = %q, want %q", in, got, want)
		}
	}
	in := `{"a":1,"cookie":[["x"],"sid=privatevalue"],"set-cookie":[["y"],"tok=othervalue"],"b":2}`
	got, _ := redact(in)
	if strings.Contains(got, "privatevalue") || strings.Contains(got, "othervalue") || !strings.HasPrefix(got, `{"a":1,`) || !strings.HasSuffix(got, `,"b":2}`) || !json.Valid([]byte(got)) {
		t.Errorf("redact(%q) = %q", in, got)
	}
}

// Branch review 91c9ef031ecdc792: a single-quoted key's list (a Python dict's) is not read as JSON's array, so a [
// inside one of its strings does not carry the cover into the next line.
func TestPythonCookieListKeepsTheNextLine(t *testing.T) {
	in := "{'cookie': ['['], 'status': 200}\nimportant ] diagnostic"
	if got, _ := redact(in); !strings.HasSuffix(got, "\nimportant ] diagnostic") {
		t.Errorf("redact(%q) = %q", in, got)
	}
}

// Publish review trace-629aad92578a-25eed1359ff5: single-quoted strings in a double-quoted key's list (not JSON) hold no
// bracket, so the cover neither stops early nor runs into the next line.
func TestCookieListWithSingleQuotedStrings(t *testing.T) {
	in := "{\"cookie\": ['['], 'status': 200}\nimportant ] diagnostic"
	if got, _ := redact(in); !strings.HasSuffix(got, "\nimportant ] diagnostic") {
		t.Errorf("redact(%q) = %q", in, got)
	}
	in = `{"cookie": [']', 'sid=privatevalue']}`
	if got, _ := redact(in); strings.Contains(got, "privatevalue") {
		t.Errorf("redact(%q) = %q", in, got)
	}
}
