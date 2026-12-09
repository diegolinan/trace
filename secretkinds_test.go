package main

import (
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
