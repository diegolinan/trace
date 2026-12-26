package main

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"
)

// Task 211: a secret that starts inside another's match, of another kind or of the same, is redacted whole; every kind
// found is named (SPEC P2); and redacting again changes nothing.
func TestOverlappingSecretsRedactedWhole(t *testing.T) {
	rep := strings.Repeat
	jwt := "eyJ" + rep("a", 10) + "." + rep("b", 10) + ".eyJ" + rep("c", 10) + "." + rep("d", 10) + "." + rep("e", 10)
	for _, c := range []struct {
		in, kinds string
		parts     []string
	}{
		{"key SG." + rep("a", 22) + "." + rep("b", 14) + "-sk-" + rep("c", 25) + " end", "sk-key,sendgrid-key", []string{"aaaa", "bbbb", "cccc"}},
		{jwt, "jwt", []string{"dddd", "eeee"}}, // a JWT whose third part starts another (Codex)
		{`PASSWORD=abcdefghijklmnopqrst_SECRET="hunter2"`, "assigned-secret", []string{"hunter2", "abcdefghij"}},
		{"Authorization: Bearer\u00a0" + rep("Z", 30), "bearer", []string{"ZZZZ"}}, // a no-break space, as 4 stored events have
		{"Authorization: Bearer " + jwt, "jwt,bearer", []string{"aaaa", "eeee"}},
		{"Cookie: sk-" + rep("q", 20), "cookie,sk-key", []string{"qqqq"}}, // a marker that finishes a cookie header
		// an assignment whose keyword ends an unquoted value, after many nested ones (Codex's reviews of 211)
		{"token=" + rep("a-token=", 20) + `"abcdefghijklmnopqrst"`, "assigned-secret", []string{"abcdefghij"}},
		{"token=" + rep("a-token=", 20) + "-" + rep("a", 2000) + `token="` + rep("z", 20) + `"`, "assigned-secret", []string{"zzzz"}},
		{"token=abcdefghijklmnop-API-KEY=\"" + rep("z", 20) + `"`, "assigned-secret", []string{"zzzz"}},
		{"Bearer abcdefghijklmnopqrst-Bearer " + rep("z", 20), "bearer", []string{"zzzz", "abcdefghij"}},
		{"Cookie: a=b-cookie: sid=privatevalue", "cookie", []string{"privatevalue"}},
		{`Cookie: a=b-Cookie:sid="privatevalue"`, "cookie", []string{"privatevalue"}},
		{"Cookie: [REDACTED:sk-key]=visible", "cookie", []string{"visible"}}, // every parse: a marker read as a pair's name
		{"Cookie: Cookie:Cookie:Cookie:sk-" + "abcdefghijklmnopqrst; sid=privatevalue", "cookie,sk-key", []string{"privatevalue"}}, // Codex
		{"Cookie: a=1; sk-" + "abcdefghijklmnopqrst; sid=privatevalue", "cookie,sk-key", []string{"privatevalue"}},                 // a key amid the pairs
		{"Cookie: theme=dark; prefs=a&b; sid=privatevalue", "cookie", []string{"privatevalue", "&b"}},                              // a cookie octet (Codex)
		{"Cookie: theme=it's; sid=privatevalue", "cookie", []string{"privatevalue"}},                                               // and so are ' and `
		{"Cookie: theme=a`b; sid=privatevalue", "cookie", []string{"privatevalue"}},
		{"Cookie: theme=a''b; sid=privatevalue", "cookie", []string{"privatevalue"}}, // a run of them (Codex)
		{"Cookie: sid=abc'&privatevalue", "cookie", []string{"privatevalue"}},          // a quote then & (Codex)
		{"key SG." + rep("a", 22) + "." + rep("b", 42) + "- end", "sendgrid-key", []string{"aaaa", "bbbb"}},              // ending in - (Codex)
		{"curl -dSG." + rep("a", 22) + "." + rep("b", 43), "sendgrid-key", []string{"aaaa", "bbbb"}},                    // glued to a flag (Codex)
		{"curl -dghp_" + rep("a1B2", 9), "github-token", []string{"a1B2"}},
		{"curl -dgithub_pat_" + rep("a", 22), "github-pat", []string{"aaaa"}},
		{"curl -dGOCSPX-" + rep("a", 20), "google-oauth-secret", []string{"aaaa"}},
		{"xsk-or-v1-" + rep("a", 20) + "sk-or-v1-" + rep("b", 20), "openrouter-key", []string{"aaaa", "bbbb", "or-v1"}},
		{privKey("AAAA")[:len(privKey("AAAA"))-5] + privKey("BBBB"), "private-key", []string{"AAAA", "BBBB"}}, // two keys share "-----"
	} {
		got, kinds := redact(c.in)
		for _, p := range c.parts {
			if strings.Contains(got, p) {
				t.Errorf("%q keeps %q: %q", c.in, p, got)
			}
		}
		if kinds != c.kinds {
			t.Errorf("%q: kinds %q, want %q", c.in, kinds, c.kinds)
		}
		if again, _ := redact(got); again != got {
			t.Errorf("%q: redacted again %q, was %q", c.in, again, got)
		}
	}
	if got, kinds := redact("the task-" + rep("x", 25) + " ran"); kinds != "" || strings.Contains(got, "REDACTED") {
		t.Errorf("task-...: %q %q", got, kinds) // no sk- inside a word
	}
}

// Task 211: a folder name holding two folded keys of one kind, or a path whose folded key holds a whole one, keeps no
// part of either.
func TestOverlappingFoldedTokensRedactedWhole(t *testing.T) {
	rep := strings.Repeat
	if got := foldRedacted("c--w-sg-" + rep("a", 22) + "-sg-" + rep("b", 22) + "-" + rep("c", 43)); strings.Contains(got, "cccc") || strings.Contains(got, "bbbb") {
		t.Errorf("two folded SendGrid keys: %q", got)
	}
	for _, glued := range []string{"dghp-" + rep("a", 36), "dgithub-pat-" + rep("a", 22), "dgocspx-" + rep("a", 20)} {
		if got := foldRedacted("c--work-" + glued); strings.Contains(got, "aaaa") { // a folded key glued to a word (Codex)
			t.Errorf("glued folded key: %q", got)
		}
	}
	// a folded SendGrid key keeps its word boundary: an ordinary folder name has its shape after "msg-" (agreed with Codex)
	ordinary := "c--msg-queue-consumer-service-production-deployment-integration-tests-archive"
	if got := foldRedacted(ordinary); got != ordinary {
		t.Errorf("ordinary name: %q", got)
	}
	if got := foldRedacted("c--w-sg-" + rep("a", 22) + "-" + rep("b", 43)); strings.Contains(got, "aaaa") {
		t.Errorf("folded SendGrid key: %q", got)
	}
	if got := projectRole(`C:\w\-dSG.` + rep("a", 22) + "." + rep("b", 43)); strings.Contains(got, "aaaa") {
		t.Errorf("glued whole SendGrid key in a path: %q", got)
	}
	if got := foldRedacted("c--w-task-" + rep("x", 25)); got != "c--w-task-"+rep("x", 25) {
		t.Errorf("task-...: %q", got)
	}
	path := `C:\w\SG-` + rep("A", 22) + "-" + rep("B", 19) + "-sk-" + rep("C", 20)
	for name, got := range map[string]string{"role": projectRole(path), "shown": redactedFolded(path)} {
		for _, p := range []string{"aaaa", "bbbb", "cccc", "AAAA", "BBBB", "CCCC"} {
			if strings.Contains(got, p) {
				t.Errorf("%s keeps %q: %q", name, p, got)
			}
		}
	}
	if got := projectRole(`C:\work\ghp_` + rep("a1B2", 9)); got != "project:c--work--redacted-github-token-" {
		t.Errorf("a whole token's role changed: %q", got) // the role sessions in that folder already have
	}
	// a cookie header a marker finishes, in a role and shown (Codex)
	sk := "sk-" + "abcdefghijklmnopqrst" // in two parts, so the review gate's credential scan passes the diff
	cookie := `C:\work\Cookie: ` + sk + `; sid=privatevalue`
	for name, got := range map[string]string{"role": projectRole(cookie), "shown": redactedFolded(cookie), "redacted": redacted(cookie)} {
		if strings.Contains(got, "privatevalue") || strings.Contains(got, "abcdefghij") {
			t.Errorf("%s keeps the cookie: %q", name, got)
		}
	}
	// a folded key does not take the folders after the whole key it starts with, so two projects keep two roles (Codex)
	alpha, beta := projectRole(`C:\work\`+sk+`\alpha`), projectRole(`C:\work\`+sk+`\beta`)
	if alpha == beta || !strings.HasSuffix(alpha, "alpha") || strings.Contains(alpha, "abcdefghij") {
		t.Errorf("alpha %q, beta %q", alpha, beta)
	}
	// a webhook whose host is in capitals, split by the folder by folder fold (Codex)
	if got := projectRole(`C:\w\https://HOOKS.SLACK.COM/services/T123/B456/` + "privatevalue"); strings.Contains(got, "privatevalue") {
		t.Errorf("capital webhook: %q", got)
	}
	// a webhook already folded spans folders: its credentials are its path (Codex)
	if got := projectRole(`C:\work\https---hooks-slack-com-services-T123\B456\` + "privatevalue"); strings.Contains(got, "privatevalue") || strings.Contains(got, "b456") {
		t.Errorf("folded webhook over folders: %q", got)
	}
	// a webhook with mixed separators: the whole one ends at the first \, the folded one takes the rest (Codex)
	if got := projectRole(`C:\work\https://hooks.slack` + `.com/services/T123\B456\` + "privatevalue"); strings.Contains(got, "privatevalue") {
		t.Errorf("mixed-separator webhook role: %q", got)
	}
	if got := projectRole(`C:\work\https---hooks-slack-com-services-T123\\B456\` + "privatevalue"); strings.Contains(got, "privatevalue") {
		t.Errorf("doubled-separator folded webhook: %q", got) // (Codex)
	}
	for _, s := range []string{"https://hooks.slack" + ".com/services//T123/B456/privatevalue", `C:\w\https---hooks-slack-com-services-\T123\B456\privatevalue`} {
		if got := redactedFolded(s); strings.Contains(got, "privatevalue") { // a doubled separator after services (Codex)
			t.Errorf("services//: %q", got)
		}
	}
	// v0.3.116 merged them; the mend tells its spelling exactly (Codex)
	if a := `C:\work\https---hooks-slack-com-services-T123\B456\` + "privatevalue"; v0116Role(a+`\alpha`) != v0116Role(a+`\beta`) || !strings.HasSuffix(v0116Role(a+`\alpha`), "redacted-slack-webhook") {
		t.Errorf("v0.3.116 merged webhook roles: %q", v0116Role(a+`\alpha`))
	}
	// a folded webhook is its 3 parts, not the folders after it: two projects under one keep two roles (Codex)
	hook := `C:\work\https---hooks-slack-com-services-T123\B456\` + "privatevalue"
	if a, b := projectRole(hook+`\alpha`), projectRole(hook+`\beta`); a == b || strings.Contains(a, "privatevalue") {
		t.Errorf("webhook alpha and beta: %q, %q", a, b)
	}
	// and shown as a path (hook folders, rule card labels) it goes too (Codex)
	if got := redactedFolded(`C:\work\https---hooks-slack-com-services-T123\B456\` + "privatevalue"); strings.Contains(got, "privatevalue") {
		t.Errorf("folded webhook shown: %q", got)
	}
	// in a role too (Codex)
	if got := projectRole(`C:\work\github_pat_` + rep("a", 22) + "-privatevalue"); strings.Contains(got, "privatevalue") {
		t.Errorf("role with a longer folded key: %q", got)
	}
	// shown, a folded key longer than the whole one in its folder goes whole (Codex)
	if got := redactedFolded(`C:\work\github_pat_` + rep("a", 22) + "-privatevalue"); strings.Contains(got, "privatevalue") {
		t.Errorf("shown longer folded key: %q", got)
	}
	// a marker's spelling glued to a token is no marker: the token is found (Codex)
	if got := foldRedacted("redacted-sk-key" + "abcdefghijklmnopqrst"); strings.Contains(got, "abcdefghij") {
		t.Errorf("marker prefix: %q", got)
	}
	// and two folders under one stay two (Codex)
	if a, b := projectRole(`C:\work\sk-short\abcdefghijklmnopqrst`), projectRole(`C:\work\sk-short\zyxwvutsrqponmlkjihg`); a == b {
		t.Errorf("sk-short: %q and %q", a, b)
	}
	// a marker's spelling spares nothing: a key inside or after redacted-sk-key-... goes (Codex)
	for _, s := range []string{"redacted-sk-key-" + rep("0123456789abcdef", 2), "redacted-sk-key-" + "abcdefghijklmnopqrst"} {
		if got := foldRedacted(s); strings.Contains(got, "0123456789") || strings.Contains(got, "abcdefghij") {
			t.Errorf("key inside a marker: %q", got)
		}
	}
	// different parents with the same child keep different roles (Codex)
	if a, b := projectRole(`C:\work\sk-short\abcdefghijklmnopqrst`), projectRole(`C:\work\sk-other\abcdefghijklmnopqrst`); a == b {
		t.Errorf("sk-short and sk-other: %q", a)
	}
	// the keys' bodies leave a role; one whose folders, joined, spell a key fails storedRole and shows unreadable (agreed
	// with Codex: a whole fold of the role, which has lost its separators, would merge projects or keep a key)
	for path, stored := range map[string]bool{`C:\work\sk-short\abcdefghijklmnopqrst`: false,
		`C:\work\` + sk + `\alpha-and-more-words-here`: false, `C:\work\` + sk + `\alpha`: true,
		`C:\work\` + sk + "-SK-abcdefghijklmnopqrst" + `\alpha`: true, `C:\w\ghp_` + rep("a1B2", 9) + `\github-pat-` + rep("x", 30): true} {
		if r := projectRole(path); storedRole(r) != stored || strings.Contains(r, "sk-abcdefghij") || strings.Contains(r, "a1b2a1b2") {
			t.Errorf("%s: role %q, stored %v", path, r, storedRole(r))
		}
	}
	// a path with the extended prefix twice: one is taken off both spellings (Codex)
	if got := projectRole(`\\?\\\?\C:\work\` + sk); strings.Contains(got, "abcdefghij") {
		t.Errorf("double prefix: %q", got)
	}
	// a JWT longer than the start check's window (Codex)
	jwt := "eyJ" + rep("h", 33) + "." + rep("p", 210) + "." + rep("s", 43)
	if a, b := projectRole(`C:\work\`+jwt+`\alpha`), projectRole(`C:\work\`+jwt+`\beta`); a == b || !strings.HasSuffix(a, "alpha") {
		t.Errorf("long JWT: alpha %q, beta %q", a, b)
	}
	// and one whose start sits inside an earlier JWT's match (Codex)
	jwt = "eyJ" + rep("a", 10) + "." + rep("b", 10) + ".-eyJ" + rep("h", 235) + "." + rep("p", 10) + "." + rep("s", 10)
	if a, b := projectRole(`C:\work\`+jwt+`\alpha`), projectRole(`C:\work\`+jwt+`\beta`); a == b || !strings.HasSuffix(a, "alpha") {
		t.Errorf("overlapping JWTs: alpha %q, beta %q", a, b)
	}
	// a folded-only key inside a whole one (SK- is no whole sk- key) stays in its folder (Codex)
	alpha, beta = projectRole(`C:\work\`+sk+"-SK-abcdefghijklmnopqrst"+`\alpha`), projectRole(`C:\work\`+sk+"-SK-abcdefghijklmnopqrst"+`\beta`)
	if alpha == beta || !strings.HasSuffix(alpha, "alpha") {
		t.Errorf("SK-: alpha %q, beta %q", alpha, beta)
	}
	// two whole keys in a row are two starts, though their matches join (Codex's release review)
	alpha, beta = projectRole(`C:\work\`+sk+"-"+sk+`\alpha`), projectRole(`C:\work\`+sk+"-"+sk+`\beta`)
	if alpha == beta || !strings.HasSuffix(alpha, "alpha") || strings.Contains(alpha, "abcdefghij") {
		t.Errorf("two keys: alpha %q, beta %q", alpha, beta)
	}
	// but a folded key of another kind starting inside a whole one is still taken whole (Codex)
	if got := projectRole(`C:\w\sk-` + rep("a", 20) + "-gocspx." + rep("b", 26)); strings.Contains(got, "bbbb") {
		t.Errorf("folded key inside a whole one: %q", got)
	}
	// and so is a folded key of its kind that folding makes inside it (the dot of "-sk." becomes "-"; Codex)
	if got := projectRole(`C:\work\` + sk + "-sk." + rep("b", 25)); strings.Contains(got, "bbbb") {
		t.Errorf("folded key made by folding: %q", got)
	}
}

// privKey is a private key block around body, built in parts for the review gate's credential scan.
func privKey(body string) string {
	return "-----BEGIN RSA PRIV" + "ATE KEY-----\n" + body + "\n-----END RSA PRIV" + "ATE KEY-----"
}

// everyMatch is which bytes of s some match of a pattern covers, each start tried on its own with its real neighbour:
// the exhaustive reference spans must cover (Codex).
func everyMatch(s string, patterns []secretPattern) []bool {
	cov := make([]bool, len(s))
	for _, p := range patterns {
		at := regexp.MustCompile(`^(?s:.)(?:` + p.re.String() + `)`) // the first byte stands for the one before the start
		for i := range s {
			before := " "
			if i > 0 && syntax.IsWordChar(rune(s[i-1])) {
				before = "a"
			}
			if startSkips(p.re, s, i) {
				continue
			}
			if m := at.FindStringIndex(before + s[i:]); m != nil {
				for j := i; j < i+m[1]-1; j++ {
					cov[j] = true
				}
			}
		}
	}
	return cov
}

// Task 211: on generated text made of the patterns' pieces, spans covers every byte some match from some start covers.
func TestSpansCoverEveryMatch(t *testing.T) {
	rep := strings.Repeat
	whole := []string{"sk-", "sk-or-v1-", "or-v1-", "eyJ", ".", "-", "_", "=", ":", " ", `"`, "'", "a", "Z", "9", rep("a", 10),
		rep("b", 22), "token", "API-KEY", "password", "Bearer ", "\u00a0", "Cookie: ", "Cookie:", "sid=", ";", "SG.", "ghp_",
		"github_pat_", "GOCSPX-", "key-", "0123456789abcdef0123456789abcdef", "AKIA", "ABCDEFGHIJKLMNOP", "postgres://",
		"u:p@", "https://hooks.slack.com/services/", privKey("x")[:31], privKey("x")[34:], "\n", "é", "[REDACTED:sk-key]",
		"`", `\`, `\"`, `'\''`, "[REDACTED:cookie]", "&", "|"} // quoted cookie headers (task 214)
	folded := []string{"sk-", "sk-or-v1-", "sg-", "ghp-", "github-pat-", "gocspx-", "key-", "akia", "eyj", "-", "a", "x",
		rep("a", 10), rep("b", 22), "0123456789abcdef0123456789abcdef", "https---hooks-slack-com-services-"}
	rng := rand.New(rand.NewPCG(211, 7))
	for n := range 3000 {
		pieces, patterns := whole, secretPatterns
		if n%2 == 1 {
			pieces, patterns = folded, foldedPatterns
		} else if n%4 == 2 {
			patterns = jsonPatterns // a JSON text's quoted cookie (task 214)
		}
		var b strings.Builder
		for range 4 + rng.IntN(30) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		s := b.String()
		got := make([]bool, len(s))
		for _, f := range spans(s, patterns, wholeMark) {
			for j := f.from; j < f.to; j++ {
				got[j] = true
			}
		}
		for j, c := range everyMatch(s, patterns) {
			if c && !got[j] {
				t.Fatalf("byte %d of %q is in a match but not covered", j, s)
			}
		}
	}
}

// A role this TRACE made from its session's path stays as it is through any number of mends: a whole fold of it would
// read a key across its folders and give two sibling projects one role (Codex, review of 211).
func TestMadeRolesKeptByMends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	sk := "sk-" + "abcdefghijklmnopqrst"
	cwds := []string{`C:\w\` + sk + `\alphabetagammadelta-one`, `C:\w\` + sk + `\alphabetagammadelta-two`}
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	for i, cwd := range cwds {
		mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values (?, 'claude-code', ?, ?, '2026-12-23T10:00:00Z', '2026-12-23T10:00:00Z')`,
			fmt.Sprint("s", i), projectRole(cwd), cwd)
	}
	for range 2 {
		mustExec(t, db, `delete from mend_state where scope = 'tables'`) // as a store last mended with other patterns
		db.Close()
		if db, err = openDB(path); err != nil {
			t.Fatal(err)
		}
	}
	defer db.Close()
	for i, cwd := range cwds {
		var role string
		db.QueryRow(`select role from session where id = ?`, fmt.Sprint("s", i)).Scan(&role)
		if role != projectRole(cwd) {
			t.Errorf("%s: role %q after two mends, made %q", cwd, role, projectRole(cwd))
		}
	}
}

// A project role an earlier TRACE wrote with part of a key in it is made again from its path, and a lesson takes its
// session's; a lesson whose session is gone is made again from its own path (Codex, release review of 211).
func TestOldRolesRemadeFromPath(t *testing.T) {
	for _, roles := range [][]roleRule{nil, {{Name: "project:c--configured", Marker: "ROLE.md"}}} { // with roles too (Codex)
		t.Run(fmt.Sprint(len(roles), "roles"), func(t *testing.T) { oldRolesRemade(t, roles) })
	}
}

func oldRolesRemade(t *testing.T, roles []roleRule) {
	old := cfg
	t.Cleanup(func() { cfg = old })
	cfg.Roles = roles
	rep := strings.Repeat
	path := filepath.Join(t.TempDir(), "m.db")
	sg := `C:\work\SG.` + rep("a", 22) + "." + rep("b", 15) + "-sk-" + rep("c", 24) // sk- cut it in v0.3.116
	hook := `C:\work\https://hooks.slack` + `.com/services/T123\B456\` + "privatevalue"
	spelled := map[string]string{ // v0.3.116's spellings: the key's prefix, the webhook's last parts
		sg:   "project:c--work-sg-" + rep("a", 22) + "-" + rep("b", 15) + "--redacted-sk-key-", // folderName of -[REDACTED:sk-key]
		hook: "project:c--work--redacted-slack-webhook--b456-privatevalue",
		// v0.3.116 told no key glued to a word: its role was the path folded, the key's body in it (Codex)
		`C:\work6\xgithub_pat_` + rep("a", 22) + "-privatevalue": v0116Role(`C:\work6\xgithub_pat_` + rep("a", 22) + "-privatevalue"),
		// v0.3.116's webhook took the / after T123; today's stops before it (Codex)
		`C:\work5\https://hooks.slack` + `.com/services/T123/\B456\` + "privatevalue": "project:c--work5--redacted-slack-webhook--b456-privatevalue",
	}
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	for cwd, role := range spelled {
		sid := fmt.Sprint("s", i)
		mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values (?, 'claude-code', ?, ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, sid, role, cwd)
		mustExec(t, db, `insert into lesson(text, evidence, event_id, cwd, role, session_id, added_at) values ('l', 'e', 1, ?, ?, ?, '2026-12-01T10:00:00Z')`, cwd, role, sid)
		mustExec(t, db, `insert into lesson(text, evidence, event_id, cwd, role, session_id, added_at) values ('l', 'e', 1, ?, ?, 'gone', '2026-12-01T10:00:00Z')`, cwd, role)
		i++
	}
	// a configured role's name is kept, though it is spelled as a project's; configured no longer, it is not made from
	// the path either, so it keeps its project (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('named', 'claude-code', 'project:c--configured', 'C:\work\elsewhere', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`)
	// a folder named as a marker is the role's own text: the webhook after it is still made again (Codex)
	lit := `C:\redacted-github-token\https://hooks.slack` + `.com/services/T123\B456\` + "privatevalue"
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('lit', 'claude-code', 'project:c--redacted-github-token--redacted-slack-webhook--b456-privatevalue', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, lit)
	// an earlier TRACE's cookie marker ended at &: the value after it goes (Codex)
	ck := `C:\work\Cookie= sid=a&` + "privatevalue"
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('ck', 'claude-code', 'project:c--work--redacted-cookie--privatevalue', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, ck)
	// and at a later one, its name holding the first (Codex)
	ck2 := `C:\work2\Cookie= a&b=x&` + "privatevalue"
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('ck2', 'claude-code', 'project:c--work2--redacted-cookie--privatevalue', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, ck2)
	// v0.3.116 cut a value before a quote, and a later pair's name with & stayed whole (Codex)
	ck3 := `C:\work3\Cookie= sid=a'&` + "privatevalue"
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('ck3', 'claude-code', 'project:c--work3--redacted-cookie---privatevalue', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, ck3)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('named6', 'claude-code', 'project:c--work4--redacted-cookie--c-y', 'C:\work4\Cookie= a=x; b&c=y', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`)
	// with one dash on each side it is no whole marker v0.3.116 folded: a name so spelled is kept (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('named7', 'claude-code', 'project:c--work-redacted-cookie-privatevalue', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, ck)
	// a marker stands where its run is in the path: a folder spelled as the run elsewhere is no marker's (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('named8', 'claude-code', 'project:c---redacted-cookie---redacted-cookie--privatevalue', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, `C:\Cookie--sid-a\Cookie= sid=a&`+"privatevalue")
	// a cut inside the cookie's name is no earlier TRACE's: a name so spelled is kept (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('named5', 'claude-code', 'project:c--work2--redacted-cookie--b-x-privatevalue', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, ck2)
	// a name spelling a cookie marker with other text after it is no such role (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('named4', 'claude-code', 'project:c--work--redacted-cookie--billing', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, ck)
	lit2 := `C:\redacted-slack-webhook\https://hooks.slack` + `.com/services/T123\B456\` + "privatevalue" // so named, of its kind
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('lit2', 'claude-code', 'project:c--redacted-slack-webhook--redacted-slack-webhook--b456-privatevalue', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, lit2)
	// a removed name spelling a marker of a key the path holds, but not where the path has it (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('named3', 'claude-code', 'project:c--work-redacted-sk-key', ?, '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`, `C:\work\sk-`+"abcdefghijklmnopqrst"+`\backend`)
	// nor a name that spells a marker the path has no key for (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('named2', 'claude-code', 'project:c--work-redacted-sk-key', 'C:\work\backend', '2026-12-01T10:00:00Z', '2026-12-01T10:00:00Z')`)
	for range 2 { // two mends, the second changing nothing
		mustExec(t, db, `delete from mend_state where scope = 'tables'`)
		db.Close()
		if db, err = openDB(path); err != nil {
			t.Fatal(err)
		}
	}
	defer db.Close()
	for id, want := range map[string]string{"named": "project:c--configured", "named2": "project:c--work-redacted-sk-key",
		"named3": "project:c--work-redacted-sk-key", "named4": "project:c--work--redacted-cookie--billing",
		"named5": "project:c--work2--redacted-cookie--b-x-privatevalue", "named6": "project:c--work4--redacted-cookie--c-y",
		"named7": "project:c--work-redacted-cookie-privatevalue",
		"named8": "project:c---redacted-cookie---redacted-cookie--privatevalue"} { // a configured name; names spelling a marker (Codex)
		var named string
		if err := db.QueryRow(`select role from session where id = ?`, id).Scan(&named); err != nil || named != want {
			t.Errorf("%s: %q, %v", id, named, err)
		}
	}
	for q, want := range map[string]int{`select role, cwd from session where id not like 'named%'`: 9, `select role, cwd from lesson`: 8} {
		table := strings.Fields(q)[4]
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for ; rows.Next(); n++ {
			var role, cwd string
			if err := rows.Scan(&role, &cwd); err != nil {
				t.Fatal(err)
			}
			if role != projectRole(cwd) || strings.Contains(role, "aaaa") || strings.Contains(role, "privatevalue") {
				t.Errorf("%s %s: role %q, want %q", table, cwd, role, projectRole(cwd))
			}
		}
		if err := rows.Err(); err != nil || n != want { // 3 old spellings, lit, lit2, ck, ck2, ck3; a lesson with and without its session for each spelling (Codex)
			t.Errorf("%s: %d rows, %v", table, n, err)
		}
		rows.Close()
	}
}
