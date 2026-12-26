package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// Review 54a76891: in JSON an API key's or token's string value of 16 characters or more is taken whole, a blank in it
// too; a short one stays.
func TestJSONTokenWithABlank(t *testing.T) {
	for in, want := range map[string]string{
		`{"token":"abc defghijklmnopqrstuvwxyz","n":1}`: `{"token":"[REDACTED:assigned-secret]","n":1}`,
		`{"api_key":"a b c d e f g h i j k","n":1}`:     `{"api_key":"[REDACTED:assigned-secret]","n":1}`,
		`{"token":"abc def","n":1}`:                     `{"token":"abc def","n":1}`,
	} {
		if got := redacted(in); got != want || redacted(got) != got {
			t.Errorf("%s => %s", in, got)
		}
	}
}

// Review 54a76891: an old tool call whose input holds an escaped key (s\u006b-) gets its shown text made again from
// the input the mend redacts, as an import makes it, so the key is in neither.
func TestMendRebuildsToolCallText(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "hello"}}})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	in := `{"command":"echo s\u006b-` + "ABCDEFGHIJKLMNOPQRST1234" + `"}`
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text, tool_name, tool_input) values ('sessionid-a', 2, '2026-11-10T10:01:00Z', 'assistant', 'tool_call', ?, 'Bash', ?)`,
		"Bash "+in, in)
	mustExec(t, db, `update mend_state set fingerprint = 'v0.3.117'`) // stored by an older version
	if err := mendEvents(db, 100, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	var text, input string
	db.QueryRow(`select text, tool_input from event where seq = 2`).Scan(&text, &input)
	if strings.Contains(text, "ABCDEFGH") || strings.Contains(input, "ABCDEFGH") || text != "Bash "+input {
		t.Errorf("text %s\ninput %s", text, input)
	}
}

// Review 62fcf564: a tool call as shown, its name then its JSON input, is read as JSON after the name, so an escaped
// key in it is found whether or not the mend has reached the event, marked or not.
func TestToolCallTextReadAsJSON(t *testing.T) {
	key := "s\\u006b-" + "ABCDEFGHIJKLMNOPQRST1234"
	for _, in := range []string{
		`Bash {"command":"echo ` + key + `"}`,
		`Bash {"command":"echo [REDACTED:cookie] then ` + key + `"}`,
		`Bash {"command":"curl -d {\"token\":\"abc defghijklmnopqrstuvwxyz\"}"}`,
	} {
		got := shownText(in, false)
		if strings.Contains(got, "ABCDEFGH") || strings.Contains(got, "defghijklm") || !strings.HasPrefix(got, "Bash {") {
			t.Errorf("%s => %s", in, got)
		}
	}
	for _, in := range []string{`echo {\"token\":\"abc defghijklmnopqrstuvwxyz\"} next`, `{"token": "abc defghijklmnopqrstuvwxyz"} in a log`} {
		if got := redacted(in); strings.Contains(got, "defghijklm") || !strings.HasSuffix(got, "next") && !strings.HasSuffix(got, "in a log") {
			t.Errorf("%s => %s", in, got)
		}
	}
	if s := `Parser diagnostic: unexpected token: "hello world again"`; redacted(s) != s { // a key not in quotes: a parser's words
		t.Errorf("%s => %s", s, redacted(s))
	}
}
