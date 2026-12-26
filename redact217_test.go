package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// Task 217: a secret spelled with JSON escapes inside a JSON text is found as its decoded spelling is, and the text
// stays valid JSON.
func TestEscapedSecretsInJSON(t *testing.T) {
	const priv = "privatevalue123"
	q := strings.Repeat("q", 36)
	for _, s := range []string{
		`{"c":"curl -H\u0020Cookie: sid=` + priv + `"}`, // an escaped blank before the name (the review of 214)
		`{"c":"x\u000aCookie: sid=` + priv + `"}`,
		`{"c":"x\u000dCookie: sid=` + priv + `"}`,
		`{"c":"Cookie: sid\u003d` + priv + `"}`, // an escaped = of the pair
		`{"c":"Cookie\u003a sid=` + priv + `"}`, // an escaped : of the header
		`{"c":"Cookie:\u0020sid=` + priv + `"}`, // escaped blanks of the header
		`{"c":"Cookie:\u0009sid=` + priv + `"}`,
		`{"k":"s\u006b-` + priv + q + `"}`, // a key's escaped letter
		`{"k":"gh\u0070_` + q + `"}`,
		`{"u":"https:\/\/hooks.slack.com\/services\/T000\/B000\/` + priv + `"}`, // escaped slashes
		`{"a":"\ud800 \u0022 \u005c Cookie\u003a sid=` + priv + `"}`,            // odd escapes beside it
		`{"a":"\ud83d\ude00","b":"s\u006b-` + priv + q + `"}`,                    // a surrogate pair before it
	} {
		got := redacted(s)
		if strings.Contains(got, priv) || strings.Contains(got, "qqqq") || !json.Valid([]byte(got)) || redacted(got) != got {
			t.Errorf("%s\nredacted to %s", s, got)
		}
	}
	// a key's escaped name takes its value (its text stays invalid JSON: task 216)
	if got := redacted(`{"Cooki\u0065":"sid=` + priv + `","n":1}`); strings.Contains(got, priv) || !strings.HasSuffix(got, `,"n":1}`) {
		t.Errorf("key: %s", got)
	}
	// escapes with no secret are left as written
	for _, s := range []string{`{"a":"\u0041BC \ud83d\ude00 \ud800 \/x \u0022"}`, `"Cookie\u003a see the docs"`} {
		if got := redacted(s); got != s {
			t.Errorf("%s changed to %s", s, got)
		}
	}
	// a key escaped inside a URL's path: the slashes too
	if got := redacted(`{"u":"https:\/\/hooks.slack.com\/services\/T000\/B000\/` + priv + `","n":1}`); !strings.HasSuffix(got, `,"n":1}`) {
		t.Errorf("fields after: %s", got)
	}
	// a text that is not JSON as a whole is read with its \u escapes spelled out too (review b7a92d03; once a known limit)
	if got := redacted(`log: Cookie\u003a sid=` + priv); strings.Contains(got, priv) {
		t.Errorf("not JSON: %s", got)
	}
}

// Task 217: an escaped secret a release before this one stored is redacted by the next mend.
func TestEscapedSecretMendedInTheStore(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "alpha one"}}})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text, tool_input) values ('sessionid-a', 2, '2026-11-10T10:01:00Z', 'assistant', 'tool_use', 'curl', ?)`,
		`{"command":"curl -H\u0020Cookie: sid\u003dprivate`+`value","timeout":30}`)
	mustExec(t, db, `update mend_state set fingerprint = 'v0.3.118'`)
	if err := mendEvents(db, 10, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	var input string
	db.QueryRow(`select tool_input from event where seq = 2`).Scan(&input)
	if strings.Contains(input, "privatevalue") || !strings.HasSuffix(input, `","timeout":30}`) {
		t.Errorf("after the mend: %s", input)
	}
}

// Task 217: the marker covers the escapes a secret's first and last characters were written with, and no more; an
// escaped quote or backslash keeps its meaning (a quote stays inside its string, a backslash before n is one).
func TestEscapedSecretBounds(t *testing.T) {
	for s, want := range map[string]string{
		`{"c":"Cookie: sid\u003dprivatevalue123","n":1}`:              `{"c":"[REDACTED:cookie]","n":1}`,
		`{"k":"s\u006b-qqqqqqqqqqqqqqqqqqqqqqq\u0071","n":1}`:          `{"k":"[REDACTED:sk-key]","n":1}`,
		// read decoded since review 2a2b2911, as \" is (task 221): a cookie key inside the string, its array taken
		`{"a":"say \u0022cookie\u0022: [1]","b":"keep"}`: `{"a":"say [REDACTED:cookie]","b":"keep"}`,
		`{"a":"\u005cnCookie: sid=privatevalue123"}`:                   `{"a":"\u005cn[REDACTED:cookie]"}`,
		`"x\u0041"`:                                                    `"x\u0041"`,
		`{"a":"\ud800"}`:                                               `{"a":"\ud800"}`,
		// an escaped line break ends a header as \n does: the lines after it stay (ponytail review)
		`{"c":"Cookie: sid=x\u000aHost: example.com\u000dAccept: */*","n":1}`: `{"c":"[REDACTED:cookie]\u000aHost: example.com\u000dAccept: */*","n":1}`,
	} {
		if got := redacted(s); got != want {
			t.Errorf("%s\nredacted to %s\nwant        %s", s, got, want)
		}
	}
}
