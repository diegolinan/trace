package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Task 221: a secret's key in a JSON string inside a JSON text (its quotes escaped, one level or more) is redacted: its
// value only, as a marker string escaped as the quotes it replaces, so the outer text stays JSON and the inner one too
// when it was; a string that holds a command, not JSON, loses its secret too. Redacting twice changes nothing.
func TestNestedJSONSecretsAreRedacted(t *testing.T) {
	const m = "[REDACTED:assigned-secret]"
	for _, c := range []struct{ in, want string }{
		{`{"msg": "{\"password\": \"abc\"}"}`, `{"msg": "{\"password\": \"` + m + `\"}"}`},
		{`{"a": "{\"b\": \"{\\\"password\\\": \\\"abc\\\"}\"}"}`, `{"a": "{\"b\": \"{\\\"password\\\": \\\"` + m + `\\\"}\"}"}`},
		{`{"m": "{\"password\": \"ab\\\"cd\"}"}`, `{"m": "{\"password\": \"` + m + `\"}"}`}, // a quote in it
		{`{"m": "{\"password\": \"x\\\\\"}"}`, `{"m": "{\"password\": \"` + m + `\"}"}`},    // a backslash ends it
		{`{"m": "{\"pass\u0077ord\": \"abc\"}"}`, `{"m": "{\"pass\u0077ord\": \"` + m + `\"}"}`},
		{`{"m": "{\"api_key\": \"abcdefghijklmnopqrst\", \"n\": 1}"}`, `{"m": "{\"api_key\": \"` + m + `\", \"n\": 1}"}`},
		{`{"m": "{\"token\": \"abc\"}"}`, `{"m": "{\"token\": \"abc\"}"}`}, // a token needs 16 characters
		{`{"m": "unexpected token: \"return\""}`, `{"m": "unexpected token: \"return\""}`},
		{`{"m": "{\"Cookie\": \"a=1\"}"}`, `{"m": "{\"[REDACTED:cookie]"}`}, // #154: a header to its string's end
	} {
		got := redacted(c.in)
		if got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.in, got, c.want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("%s: not JSON: %s", c.in, got)
		}
		if again := redacted(got); again != got {
			t.Errorf("%s: redacted twice: %s", c.in, again)
		}
	}
	cmd := `{"command": "curl -d '{\"password\":\"hunter2\"}' https://x"}` // a command, not JSON, in the string
	if got := redacted(cmd); strings.Contains(got, "hunter2") || !json.Valid([]byte(got)) || redacted(got) != got {
		t.Errorf("%s => %s", cmd, got)
	}
	var inner map[string]string // the inner text stays JSON
	var outer struct{ Msg string }
	json.Unmarshal([]byte(redacted(`{"msg": "{\"password\": \"abc\", \"user\": \"ana\"}"}`)), &outer)
	if err := json.Unmarshal([]byte(outer.Msg), &inner); err != nil || inner["user"] != "ana" || inner["password"] != m {
		t.Errorf("inner %q: %v", outer.Msg, err)
	}
}

// Review 2a2b2911: quotes spelled as \u0022 inside a JSON string hide a nested key no less than \" does.
func TestNestedUnicodeQuotesAreRedacted(t *testing.T) {
	for _, in := range []string{`{"msg":"{\u0022password\u0022:\u0022hunter2\u0022}"}`, `{"msg":"{\u0022password\u0022: \"hunter2\"}"}`} {
		got := redacted(in)
		if strings.Contains(got, "hunter2") || !json.Valid([]byte(got)) || redacted(got) != got {
			t.Errorf("%s => %s", in, got)
		}
	}
}

// Review 9a371270: an escaped blank glues its letter to a key (first line\nsk-...), which a word boundary then misses;
// such a string is read decoded too, as one holding an escaped quote is.
func TestKeyAfterAnEscapedBlank(t *testing.T) {
	key := "sk-" + "ABCDEFGHIJKLMNOPQRST1234"
	for _, in := range []string{`{"text":"first line\n` + key + `"}`, `{"text":"a\t` + key + `"}`, `{"text":"a\r\n` + key + ` end"}`,
		`{"text":"first\u000a` + key + `"}`, `{"text":"first\u0009` + key + `"}`, // spelled as \u too (review 8aa57f6e)
		`{"text":"first\u0001` + key + `"}`, `{"text":"first\u001b` + key + `"}`, `{"text":"C:\\x\\` + key + `"}`} { // any control escape's last digit, a path
		got := redacted(in)
		if strings.Contains(got, "ABCDEFGH") || !json.Valid([]byte(got)) || redacted(got) != got {
			t.Errorf("%s => %s", in, got)
		}
	}
}
