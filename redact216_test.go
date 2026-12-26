package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Task 216 (#157): in a JSON text a cookie key's or a password, secret, API key or token key's value is replaced by a
// JSON string holding the marker; the key, its colon and every other field stay, so the text stays JSON. Redacting
// twice gives the same text; text that is not JSON is as before.
func TestJSONKeyKeepsItsNameAndTheTextStaysJSON(t *testing.T) {
	const v = "privatevalue"
	for in, want := range map[string]string{
		`{"cookie":"sid=` + v + `1234","command":"ls","timeout":30}`:     `{"cookie":"[REDACTED:cookie]","command":"ls","timeout":30}`,
		`{"Set-Cookie":["sid=` + v + `1234","x=y"],"n":1}`:              `{"Set-Cookie":"[REDACTED:cookie]","n":1}`,
		`{"headers":{"Cookie" : "sid=` + v + `1234"},"n":1}`:            `{"headers":{"Cookie" : "[REDACTED:cookie]"},"n":1}`,
		`{"password":"hunter2","n":1}`:                                  `{"password":"[REDACTED:assigned-secret]","n":1}`,
		`{"db_password": "` + v + `", "n": [1]}`:                        `{"db_password": "[REDACTED:assigned-secret]", "n": [1]}`,
		`{"api_key":"abcdefghijklmnop` + v + `","n":1}`:                 `{"api_key":"[REDACTED:assigned-secret]","n":1}`,
		`{"token":"abcdefghijklmnop` + v + `","n":1}`:                   `{"token":"[REDACTED:assigned-secret]","n":1}`,
		`{"client_secret":"abc\"` + v + `","n":1}`:                      `{"client_secret":"[REDACTED:assigned-secret]","n":1}`,
		`[{"cookie":"a=` + v + `1234"},{"password":"` + v + `"}]`:       `[{"cookie":"[REDACTED:cookie]"},{"password":"[REDACTED:assigned-secret]"}]`,
		`{"note":"key sk-` + strings.Repeat("a", 24) + `","password":"x` + v + `"}`: `{"note":"key [REDACTED:sk-key]","password":"[REDACTED:assigned-secret]"}`,
		// spelled with escapes (task 217): still the value only
		`{"pass\u0077ord":"` + v + `","n":1}`: `{"pass\u0077ord":"[REDACTED:assigned-secret]","n":1}`,
	} {
		got, _ := redact(in)
		if got != want {
			t.Errorf("%s\n got  %s\n want %s", in, got, want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("not JSON: %s", got)
		}
		if again, _ := redact(got); again != got {
			t.Errorf("twice: %s\n  then %s", got, again)
		}
		if strings.Contains(got, v) || strings.Contains(got, "hunter2") {
			t.Errorf("a fragment shows: %s", got)
		}
	}
	// not JSON: as before, the key and its value go
	for in, want := range map[string]string{
		`password: "hunter2"`:                  `[REDACTED:assigned-secret]`,
		`log {"password":"hunter2"} end`:       `log {"[REDACTED:assigned-secret]} end`,
		"Cookie: sid=" + v + "1234\nnext line": "[REDACTED:cookie]\nnext line",
	} {
		if got, _ := redact(in); got != want {
			t.Errorf("not JSON %q: %q, want %q", in, got, want)
		}
	}
}

// Task 216: an event the old key form left invalid is made again from its line by the mend (task 213), as JSON.
func TestMendRemakesTheOldKeyFormAsJSON(t *testing.T) {
	f := newMutFix(t)
	f.write(t, "s1.jsonl", mutLines(mutUser("u1", 0, `{"cookie":"sid=privatevalue1234","command":"ls","timeout":30}`)))
	f.importAll(t)
	mustExec(t, f.db, `update event set text = '{[REDACTED:cookie],"command":"ls","timeout":30}' where uuid = 'u1:0'`)
	mend213(t, f)
	var got string
	f.db.QueryRow(`select text from event where uuid = 'u1:0'`).Scan(&got)
	if got != `{"cookie":"[REDACTED:cookie]","command":"ls","timeout":30}` {
		t.Errorf("mended: %s", got)
	}
}
