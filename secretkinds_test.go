package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC P1: secrets that stand alone, with no NAME= before them, are redacted too (gaps found by comparing ECC's
// opensource-sanitizer, 2026-12-09). The samples are built by concatenation so no scanner takes them for real keys.
func TestRedactsStandaloneSecrets(t *testing.T) {
	for _, c := range []struct{ kind, secret string }{
		{"github-pat", "github" + "_pat_" + "11AB" + strings.Repeat("c9_", 20)},
		{"slack-webhook", "https://hooks." + "slack.com/services/T0123ABCD/B0123ABCD/" + strings.Repeat("x7", 12)},
		{"sendgrid-key", "SG" + "." + strings.Repeat("a1", 11) + "." + strings.Repeat("Bc", 21) + "d"},
		{"db-url-credentials", "postgres" + "://admin:" + "hunter2secret" + "@db.example.com:5432/app"},
		{"google-oauth-secret", "GOCSPX" + "-" + strings.Repeat("aZ9", 10)},
		{"mailgun-key", "key" + "-" + strings.Repeat("0a", 16)},
	} {
		got, kinds := redact("here it is: " + c.secret + " ok")
		if strings.Contains(got, c.secret) || !strings.Contains(kinds, c.kind) {
			t.Errorf("%s: redact gave %q, kinds %q", c.kind, got, kinds)
		}
	}
	for _, s := range []string{"see key-points of the plan", "postgres://localhost:5432/app", "monkey-business-as-usual-again-and-again-1234"} {
		if got, kinds := redact(s); got != s || kinds != "" {
			t.Errorf("not a secret, yet redacted: %q -> %q (%s)", s, got, kinds)
		}
	}
}

// SPEC P1: a store written before these kinds were known loses them once when opened (user_version 3 to 4), in the
// text stored outside events (events keep them: see mendNewSecretKinds).
func TestOldStoreLosesNewSecretKinds(t *testing.T) {
	pat := "github" + "_pat_" + "11AB" + strings.Repeat("c9_", 20)
	path := filepath.Join(t.TempDir(), "m.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`insert into check_run(ts, session_id, name, tool, target, ok, output) values ('2026-11-10', 's', 'c', 'Bash', 'curl ` + pat + `', 0, 'said ` + pat + `')`,
		`insert into card(sha, first_seen, text) values ('b', '2026-11-10', 'key ` + pat + `')`,
		`pragma user_version = 3`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	if db, err = openDB(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n := secretScan(t, db, pat); n < 3 {
		t.Errorf("%d redacted texts, want the 3 old ones", n)
	}
}

// SPEC P1: a cookie header's value goes whole, and an API key's or token's value goes whole even when it holds a colon
// (Codex, review of v0.3.94). Samples are built by concatenation so no scanner takes them for real values.
func TestRedactsCookiesAndWholeKeyValues(t *testing.T) {
	sess := "session" + "id=" + "example-session-value"
	priv := "private" + "-part-of-it"
	for _, c := range []struct{ kind, text, secret string }{
		{"cookie", `{"Cookie":"` + sess + `","status":"ok"}`, "example-session-value"},
		{"cookie", "Set-Cookie: " + sess + "; Path=/; HttpOnly", "example-session-value"},
		{"cookie", `{"set-cookie":["` + sess + `"]}`, "example-session-value"},
		{"assigned-secret", `{"X-API-Key":"publicidentifier:` + priv + `"}`, priv},
		{"assigned-secret", "X-API-Key: publicidentifier:" + priv, priv},
		{"cookie", `{"Set-Cookie":["first=sample-one","second=sample-two"]}`, "sample-two"},
		{"cookie", `Cookie: theme="dark"; ` + sess, "example-session-value"},
		{"assigned-secret", `{"X-API-Key":"publicidentifier:abc\/` + priv + `"}`, priv},
		{"cookie", "Cookie: session_token=abcdefghijklmnop; " + sess, "example-session-value"},
		{"cookie", "{\"Set-Cookie\": [\n  \"" + sess + "\"\n]}", "example-session-value"},
		{"cookie", `Cookie: "theme=dark"; ` + sess, "example-session-value"},
		{"cookie", "Set-Cookie: sk" + "-" + strings.Repeat("AB", 10) + "=example-session-value", "example-session-value"},
		{"assigned-secret", "X-API-Key: publicidentifier:abc%2F" + priv, priv},
		{"cookie", "Cookie: [REDACTED:assigned-secret]; " + sess, "example-session-value"},
	} {
		got, kinds := redact(c.text)
		if strings.Contains(got, c.secret) || !strings.Contains(kinds, c.kind) {
			t.Errorf("%s: redact gave %q, kinds %q", c.kind, got, kinds)
		}
	}
	if got := redacted(`curl -H "Cookie: ` + sess + `" --output report.json -H "Accept: application/json"`); !strings.HasSuffix(got, `" --output report.json -H "Accept: application/json"`) || strings.Contains(got, "example-session-value") {
		t.Errorf("a cookie header argument took the rest of the command: %q", got)
	}
	if got := redacted(`curl -H 'Cookie: ` + sess + `' --output report.json https://example.test/api`); !strings.HasSuffix(got, `' --output report.json https://example.test/api`) || strings.Contains(got, "example-session-value") {
		t.Errorf("a single-quoted cookie header argument took the rest of the command: %q", got)
	}
	for _, tail := range []string{"|tee report.txt", "`; echo done"} {
		if got := redacted("printf '%s\\n' API_KEY=abcdefghijklmnop" + tail); !strings.HasSuffix(got, tail) {
			t.Errorf("a key's value took shell syntax after it: %q", got)
		}
	}
	if got := redacted(`{"command":"curl -H \"Cookie: ` + sess + `\" --output report.json"}`); !strings.HasSuffix(got, `\" --output report.json"}`) || strings.Contains(got, "example-session-value") {
		t.Errorf("a cookie in a JSON-escaped command took the rest of it: %q", got)
	}
	if got := redacted("Use `Cookie: " + sess + "` then restart the worker."); !strings.HasSuffix(got, "` then restart the worker.") || strings.Contains(got, "example-session-value") {
		t.Errorf("an inline-code cookie took the rest of the line: %q", got)
	}
	if got := redacted("Cookie:\nContent-Type: application/json"); !strings.Contains(got, "Content-Type: application/json") {
		t.Errorf("an empty cookie header took the next line: %q", got)
	}
	for _, s := range []string{"the cookie banner is fine", "cookies: 3 stored", "token expires at 12:34 UTC", `unexpected token: "return"`, `{"cookie":null,"diagnostic":"permission denied"}`, "fortune-cookie: update the packaging copy",
		"Compare cookie name=value with the documented format", `{"has-cookie":"false","status":"ok"}`, "GET https://api.example.test/[REDACTED:sk-key]/status",
		"https://[REDACTED:sk-key]:8443/status", "[REDACTED:assigned-secret]/status", `{"files":[{"content":"Cookie: theme\n"}],"ok":1}`} {
		if got, kinds := redact(s); got != s || kinds != "" {
			t.Errorf("not a secret, yet redacted: %q -> %q (%s)", s, got, kinds)
		}
	}
}

// SPEC P1: a store at user_version 4 loses the cookies and whole key values added on 2026-12-16 once when opened, in
// the text stored outside events.
func TestStoreAtVersion4LosesCookies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`insert into check_run(ts, session_id, name, tool, target, ok, output) values ('2026-12-15', 's', 'c', 'Bash', 'curl', 0, 'Set-Cookie: sessionid=example-session-value')`,
		`insert into lesson(text, evidence, event_id, cwd, session_id, added_at) values ('Cookie: sid=example-session-value', 'a b c', 1, 'x', 's', '2026-12-15')`,
		`insert into claude_instructions(transcript, offset, files) values ('t.jsonl', 1, '[{"path":"CLAUDE.md","type":"project","content":"Cookie: sid=example-session-value\nrest"},{"path":"b.md","type":"project","content":"keep me"}]')`,
		`pragma user_version = 4`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	if db, err = openDB(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n := secretScan(t, db, "example-session-value"); n < 3 {
		t.Errorf("%d redacted texts, want the old cookies", n)
	}
	var files []loadedFile
	var raw string
	db.QueryRow("select files from claude_instructions").Scan(&raw)
	if err := json.Unmarshal([]byte(raw), &files); err != nil || len(files) != 2 || files[1].Content != "keep me" || !strings.HasSuffix(files[0].Content, "\nrest") {
		t.Errorf("the mend broke the cached instructions: %v %q", err, raw)
	}
}

// SPEC P1: the words that asked for a task are redacted before a reminder or an alarm quotes them: an alarm can go to a
// session of another host, and an older import may have missed a kind added since (Codex, task 150).
func TestTaskAskRedactedWhenQuoted(t *testing.T) {
	ask := "guardame esto Set-Cookie: sid=example-session-value"
	if got := taskWords("t", ask, false); strings.Contains(got, "example-session-value") {
		t.Errorf("a reminder quoted the cookie: %q", got)
	}
	if got := quotedTask(dueTask{text: "t", asked: ask}, "D"); strings.Contains(got, "example-session-value") {
		t.Errorf("an alarm quoted the cookie: %q", got)
	}
}

// SPEC P1: a tool call's clipped preview is cut from the redacted input, so a cut cannot leave a cookie the full
// input's redaction would have caught.
func TestToolPreviewClippedAfterRedaction(t *testing.T) {
	// the 4000-byte cut lands inside the cookie's value
	in := strings.Repeat("x", 3950) + `","h":{"Cookie":"sid=example-session-value-that-runs-past-the-cut"}}`
	line := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"` + in + `}]}}`
	events := rzParse(t, line).events
	if len(events) == 0 {
		t.Fatal("no event parsed")
	}
	for _, e := range events {
		if got, _ := redact(e.text); strings.Contains(got, "example-session") {
			t.Errorf("a clipped preview kept the cookie: %q", got[len(got)-120:])
		}
	}
	// A marker's glued tail stops at a \n escape; an unquoted header argument stops before the next option.
	for s, keep := range map[string]string{
		"curl -H Cookie:sid=example-session-value --output report.json https://example.test":                            " --output report.json https://example.test",
		"curl -H Cookie:sid=example-session-value https://example.test/api":                                             " https://example.test/api",
		"Cookie: theme=dark; -sid=example-session-value":                                                                "[REDACTED:cookie]",
		"X-API-Key: publicidentifier=example-private-tail":                                                              "]",
		"curl -H Cookie:sid=example-session-value; echo done":                                                           "; echo done",
		"curl -H Cookie:sid=example-session-value|tee report.txt":                                                       "|tee report.txt",
		"curl -H Cookie:sid=example-session-value; MODE=debug show_mode":                                                "; MODE=debug show_mode",
		"curl -H Cookie:sid=example-session-value;MODE=debug show_mode":                                                 ";MODE=debug show_mode",
		"curl -H 'Cookie: sid=example-session-value'; echo done":                                                        "'; echo done", // Codex, review of 211
		"curl -H Cookie: sid=example-session-value; echo done":                                                          "; echo done",
		"curl -H Cookie: sid=example-session-value; true; MODE=debug show_mode":                                         "; true; MODE=debug show_mode",
		`curl -H "Cookie: theme=dark; sid=example-session-value" https://example.test`:                                  `" https://example.test`,
		`{"command":"curl -H 'Cookie: sid=\"example-session-value\"; auth=example-session-auth' https://example.test"}`: `' https://example.test"}`,
	} {
		if got := redacted(s); strings.Contains(got, "example-session") || strings.Contains(got, "example-private") || !strings.HasSuffix(got, keep) {
			t.Errorf("redaction leaked or ate what followed: %q", got)
		}
	}
}
