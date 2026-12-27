package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// oldTok is a GitHub token as an event stored before redact knew a kind would hold it; tokPart is a run of it that no
// output may show, whole or cut.
var oldTok = "ghp_" + strings.Repeat("Q7w8E9r0T1", 4)

const tokPart = "Q7w8E9r0"

func noTok(t *testing.T, name, out string) {
	t.Helper()
	if strings.Contains(out, tokPart) || strings.Contains(out, "E9r0T1") {
		t.Errorf("%s shows an old event's secret:\n%s", name, out)
	}
}

// Task 207: an event's text stored before redact learned a kind is redacted when shown, wherever it is shown.
func TestOldEventTextNeverShownRaw(t *testing.T) {
	filler := strings.Repeat("palabra ", 60)
	root := searchStore(t, map[string][][3]string{
		"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "deploy with " + oldTok + " now"},
			{"2026-11-10T10:01:00Z", "prompt", filler + oldTok + " needle " + filler}},
	})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `update session set role = 'project:w'`)
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, tool_name, tool_input) values ('sessionid-a', 3, '2026-11-10T10:02:00Z', 'assistant', 'tool_call', 'Bash', ?)`,
		`{"command":"git push https://x:`+oldTok+`@github.com/a/b"}`)
	mustExec(t, db, `insert into task(text, created_at, asked_event) values ('a task', '2026-11-10T10:03:00Z', (select id from event where text like 'deploy%'))`)
	db.Close()
	search, _ := traceOut(t, root, 0, "search", "-all", "deploy")
	cut, _ := traceOut(t, root, 0, "search", "-all", "needle")
	window, _ := traceOut(t, root, 0, "search", "-all", "-since", "2026-11-01")
	show, _ := traceOut(t, root, 0, "show", "-all", "-n", "5", "sessionid-a#1")
	tasks, _ := traceOut(t, root, 0, "task", "list")
	for name, out := range map[string]string{"search": search, "search cut": cut, "window": window, "show": show, "task list": tasks} {
		noTok(t, name, out)
	}
	if !strings.Contains(search, "[REDACTED:github-token]") || !strings.Contains(search, "»deploy«") {
		t.Errorf("search's line names the kind and marks the word:\n%s", search)
	}
	if !strings.Contains(cut, "»needle«") || !strings.Contains(cut, "…") {
		t.Errorf("a long text's hit is clipped around the marked word:\n%s", cut)
	}
}

// Task 207: the start block's sections of an old session's words, replies, pins and refusals redact them too.
func TestOldEventTextNeverInStartBlock(t *testing.T) {
	rzNoRoles(t)
	db := rzDB(t)
	f := t.TempDir()
	now := clockNow().UTC()
	at := func(m int) string { return now.Add(time.Duration(m-60) * time.Minute).Format(time.RFC3339) }
	rzSession(t, db, "s1", projectRole(f), f, at(0), at(30), 60)
	for i := 1; i <= 12; i++ {
		rzEvent(t, db, "s1", i, at(i), "user", "prompt", "paso "+oldTok+" numero")
	}
	rzEvent(t, db, "s1", 13, at(13), "assistant", "reply", "use "+oldTok)
	rzRefusal(t, db, "s1", 14, at(14), "no hace falta usar archivos "+oldTok)
	rzExec(t, db, `insert into anchor(event_id, type, value) select id, 'pin', 'user' from event where seq = 13`)
	noTok(t, "block", rzBlock(t, db, f))
}

// Task 207: a folder whose path holds a token gives a role that does not spell it, as folderName would (ghp_ to ghp-),
// on every path a role is made: a transcript with its cwd and a transcript folder alone.
func TestDerivedRolesHoldNoSecret(t *testing.T) {
	rzNoRoles(t)
	tok := "gh" + "p_" + strings.Repeat("Q7", 18)
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cwd := `C:\\work\\` + tok
	for _, f := range []struct{ folder, id, line string }{
		{"C--work-" + notAlnum.ReplaceAllString(tok, "-"), "s1", `{"type":"user","sessionId":"s1","uuid":"u1","timestamp":"2026-11-10T10:00:00Z","cwd":"` + cwd + `","message":{"role":"user","content":"hola"}}`},
		{"C--old-" + notAlnum.ReplaceAllString(tok, "-"), "s2", `{"type":"user","sessionId":"s2","uuid":"u2","timestamp":"2026-11-10T10:00:00Z","message":{"role":"user","content":"hola"}}`},
	} {
		proj := filepath.Join(dir, "projects", f.folder)
		os.MkdirAll(proj, 0o755)
		os.WriteFile(filepath.Join(proj, f.id+".jsonl"), []byte(f.line+"\n"), 0o644)
	}
	if err := runImport(db, filepath.Join(dir, "projects"), "", "", "", "", "test"); err != nil {
		t.Fatal(err)
	}
	var n int
	db.QueryRow(`select count(*) from session`).Scan(&n)
	if n != 2 {
		t.Fatalf("fixture: %d sessions imported", n)
	}
	secretScan(t, db, tok)
	for _, ordinary := range []string{`C:\Projects\password-manager-application`, `C:\Projects\token-budget-tracker-2026`, `C:\Projects\cookie-clicker-game`} {
		if r := projectRole(ordinary); r != "project:"+folderName(ordinary) {
			t.Errorf("an ordinary folder's role changed: %s", r)
		}
	}
}

// Task 207: events stored before redact knew a kind are redacted in the store by the import, a batch at a time; until
// an event is, search leaves it out and says how many it left out, so a search for the secret confirms nothing.
func TestOldEventsMendedInTheStore(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "alpha one"}}})
	dbPath := filepath.Join(root, "trace", "trace.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `update session set role = 'project:w'`)
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text, tool_input, redacted) values ('sessionid-a', 2, '2026-11-10T10:01:00Z', 'user', 'prompt', ?, ?, 'jwt')`,
		"deploy with "+oldTok+" see https://x.test/"+oldTok, `{"t":"`+oldTok+`"}`)
	mustExec(t, db, `insert into anchor(event_id, type, value) select id, 'url', 'https://x.test/'||? from event where seq = 2`, oldTok)
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text) values ('sessionid-a', 3, '2026-11-10T10:02:00Z', 'user', 'prompt', 'deploy later')`)
	// An anchor that holds a secret only with the text around it (Codex's review): redacting it alone keeps it.
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text) values ('sessionid-a', 4, '2026-11-10T10:03:00Z', 'user', 'prompt', 'password="https://example.test/private-value"')`)
	mustExec(t, db, `insert into anchor(event_id, type, value) select id, 'url', 'https://example.test/private-value"' from event where seq = 4`)
	mustExec(t, db, `delete from mend_state`) // a store from before task 207
	db.Close()

	before, _ := traceOut(t, root, 0, "search", "-all", oldTok)
	if !strings.Contains(before, "not found") || !strings.Contains(before, "left out") {
		t.Errorf("a search for the secret before the mend:\n%s", before)
	}
	db, _ = openDB(dbPath)
	if err := mendEvents(db, 1, func() bool { return true }); err != nil { // one batch of one event, then stop
		t.Fatal(err)
	}
	db.Close()
	midway, _ := traceOut(t, root, 0, "search", "-all", "deploy")
	if !strings.Contains(midway, "left out") || strings.Contains(midway, "later") {
		t.Errorf("midway, the events not yet checked are left out:\n%s", midway)
	}
	db, _ = openDB(dbPath)
	defer db.Close()
	if err := mendEvents(db, 2, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if secretScan(t, db, oldTok) == 0 {
		t.Error("nothing was redacted")
	}
	var kinds string
	var inIndex int
	db.QueryRow(`select redacted from event where seq = 2`).Scan(&kinds)
	db.QueryRow(`select count(*) from event_fts where event_fts match ?`, `"`+oldTok[4:]+`"`).Scan(&inIndex)
	if kinds != "github-token,jwt" || inIndex != 0 {
		t.Errorf("redacted %q, index rows with the secret %d", kinds, inIndex)
	}
	var leftAnchors int
	db.QueryRow(`select count(*) from anchor where value like '%private-value%'`).Scan(&leftAnchors)
	if leftAnchors != 0 {
		t.Errorf("%d anchors keep a secret their event lost", leftAnchors)
	}
	after, _ := traceOut(t, root, 0, "search", "-all", "deploy")
	if strings.Contains(after, "left out") || !strings.Contains(after, "»deploy« later") || !strings.Contains(after, "[REDACTED:github-token]") {
		t.Errorf("after the mend:\n%s", after)
	}
	var changed int
	db.QueryRow(`select total_changes()`).Scan(&changed)
	if err := mendEvents(db, 2, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	var again int
	db.QueryRow(`select total_changes()`).Scan(&again)
	if again != changed {
		t.Errorf("a second mend wrote %d rows", again-changed)
	}
}

// Task 207: a stored role spelling a token is rewritten when a store opens with new patterns, and only then.
func TestStoredRolesFoldedOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	bad := "project:c--work-" + strings.ToLower(notAlnum.ReplaceAllString(oldTok, "-"))
	mustExec(t, db, `insert into session(id, host, role, started_at, ended_at) values ('s1', 'claude-code', ?, '2026-11-10T10:00:00Z', '2026-11-10T10:00:00Z')`, bad)
	mustExec(t, db, `insert into session(id, host, role, started_at, ended_at) values ('s2', 'claude-code', 'project:c--projects-password-manager-application', '2026-11-10T10:00:00Z', '2026-11-10T10:00:00Z')`)
	// a cached instructions record cut short: unreadable, yet its token goes (Codex)
	mustExec(t, db, `insert into claude_instructions(transcript, offset, files) values ('t.jsonl', 0, ?)`, `[{"path":"x","content":"use `+oldTok)
	// A password in the folder: folded it is not told, so the role is made again from the path while whole (Codex).
	pw := `C:\work\password=abcdefghijklmnopq`
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('s3', 'claude-code', ?, ?, '2026-11-10T10:00:00Z', '2026-11-10T10:00:00Z')`,
		"project:"+folderName(pw), pw)
	// A lesson keeps a copy of its session's role (Codex's review).
	mustExec(t, db, `insert into lesson(text, evidence, event_id, cwd, role, session_id, added_at) values ('l', 'e', 1, ?, ?, 's3', '2026-11-10T10:00:00Z')`,
		pw, "project:"+folderName(pw))
	db.Close()
	reopen := func() (roles []string) {
		db, err := openDB(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		rows, _ := db.Query(`select role from session union all select role from lesson`)
		for rows.Next() {
			var r string
			rows.Scan(&r)
			roles = append(roles, r)
		}
		rows.Close()
		mustExec(t, db, `delete from mend_state where scope = 'tables'`) // as a store last mended with other patterns
		return roles
	}
	if got := reopen(); got[0] != bad {
		t.Fatalf("mended without new patterns: %q", got)
	}
	if got := reopen(); got[0] != "project:c--work-redacted-github-token" || got[1] != "project:c--projects-password-manager-application" ||
		got[2] != projectRole(pw) || strings.Contains(got[2], "abcdefghijklmnop") || got[3] != projectRole(pw) {
		t.Errorf("roles after the mend: %q", got)
	}
	db, err = openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var files string
	if err := db.QueryRow(`select files from claude_instructions where transcript = 't.jsonl'`).Scan(&files); err != nil || files != "[]" {
		t.Errorf("an unreadable instructions record: %q, %v", files, err)
	}
}

// Task 207: an instruction file whose path or text holds a token is read by its whole path and shown redacted in
// the card (Codex's review: trace rules prints the labels and the card).
func TestInstructionSourcesShownRedacted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "w-"+oldTok)
	os.MkdirAll(dir, 0o755)
	rules := filepath.Join(dir, "CLAUDE.md")
	os.WriteFile(rules, []byte("deploy with "+oldTok+" now"), 0o644)
	files, _ := json.Marshal([]map[string]string{{"path": rules, "type": "Project", "content": "old"}})
	transcript := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(transcript, []byte(`{"type":"attachment","sessionId":"s","uuid":"u","timestamp":"2026-11-10T10:00:01Z","attachment":{"type":"instructions","files":`+string(files)+`}}`+"\n"), 0o644)
	srcs := claudeSources(nil, transcript)
	if len(srcs) != 1 || !strings.Contains(srcs[0].text, "deploy with [REDACTED:github-token] now") {
		t.Fatalf("sources: %+v", srcs) // read from the whole path: the file's text, not the recorded one
	}
	text, _ := card(srcs, "", 8000)
	noTok(t, "label", srcs[0].label)
	noTok(t, "card", text)
}

// Task 207: the snippet's byte limit cuts around the match, never the match away (Codex's review).
func TestSnippetKeepsTheMatchPastALongWord(t *testing.T) {
	got := snippet(strings.Repeat("x", 600)+" deploy now", "deploy", false)
	if !strings.Contains(got, "»deploy« now") || len(got) > 520 {
		t.Errorf("snippet of a long word then the match: %q (%d bytes)", got, len(got))
	}
}

// Task 207: the snippet finds the match the index found: without accents, as remove_diacritics does, and a substring
// of several words where it is whole, not where its first word is (Codex's review).
func TestSnippetCentersOnTheIndexMatch(t *testing.T) {
	filler := strings.Repeat("palabra ", 60)
	if got := snippet(filler+"una canción vieja", "cancion", false); !strings.Contains(got, "»canción«") {
		t.Errorf("accents: %q", got)
	}
	if got := snippet("xfoo "+filler+"xfoo barz", "foo bar", true); !strings.Contains(got, "x»foo bar«z") {
		t.Errorf("substring: %q", got)
	}
	// A letter whose lower case is longer (İ) does not stop the substring from being found (Codex's review).
	if got := snippet("İ "+filler+"xfooz", "foo", true); !strings.Contains(got, "x»foo«z") {
		t.Errorf("substring after İ: %q", got)
	}
	// Any Latin diacritic, not only Spanish's (Codex's review), either side.
	if got := snippet(filler+"jazyk český dnes", "cesky", false); !strings.Contains(got, "»český«") {
		t.Errorf("Czech accent: %q", got)
	}
	if got := snippet(filler+"una cancion vieja", "canción", false); !strings.Contains(got, "»cancion«") {
		t.Errorf("accent in the query: %q", got)
	}
	// A letter pairs only with its own base letter, not with any ASCII one (Codex's review).
	if got := snippet("éat "+filler+"cat", "cat", false); !strings.Contains(got, "»cat«") || strings.Contains(got, "»éat«") {
		t.Errorf("é is not c: %q", got)
	}
	// The substring is found where the index found it, before spaces are collapsed for display.
	if got := snippet("xfoo  barz "+filler+"xfoo barz", "foo bar", true); !strings.HasSuffix(got, "x»foo bar«z") {
		t.Errorf("double space: %q", got)
	}
	// Only from the real match on: an earlier double-spaced near-match in the window is not marked (Codex's review).
	if got := snippet("xfoo  barz xfoo barz", "foo bar", true); got != "xfoo barz x»foo bar«z" {
		t.Errorf("double space in the window: %q", got)
	}
	longer := strings.TrimSpace(strings.Repeat("w ", 41)) // longer than the window: the window grows to hold it
	if got := snippet("x"+longer, longer, true); !strings.Contains(got, "x»"+longer[:20]) {
		t.Errorf("substring longer than the window: %q", got)
	}
	// The byte limit keeps a long substring whole: its context is cut first (Codex's review).
	nine := strings.TrimSpace(strings.Repeat("wwwwwwwww ", 30))
	if got := snippet(strings.Repeat(strings.Repeat("p", 25)+" ", 10)+nine, nine, true); !strings.Contains(got, nine+"«") {
		t.Errorf("long substring past the byte limit: %q", got)
	}
	// No … where nothing was cut before the match, and never more than 500 bytes (Codex's review).
	for _, n := range []int{245, 247} {
		whole := strings.Repeat("a ", n) + "b"
		if got := snippet(whole, whole, true); strings.HasPrefix(got, "…") || len(got) > 500 || !strings.HasSuffix(got, "«") {
			t.Errorf("a match that fits from the start: %d bytes, %.20q", len(got), got)
		}
		if got := snippet("x"+whole, whole, true); n == 245 && !strings.HasPrefix(got, "x»") { // all of it fits: no cut
			t.Errorf("context that fits: %.20q", got)
		}
	}
	if got := snippet("foo "+strings.Repeat("x", 600), "foo", false); len(got) > 500 {
		t.Errorf("clipped snippet: %d bytes", len(got))
	}
	// A long matched word after long context is kept whole; and a match that fits after the cut is not clipped.
	if got := snippet(strings.Repeat("p", 280)+" "+strings.Repeat("w", 230), strings.Repeat("w", 230), false); !strings.HasSuffix(got, "«") {
		t.Errorf("long matched word: %d bytes, ends %q", len(got), got[max(0, len(got)-10):])
	}
	exact := strings.Repeat("s", 493)
	if got := snippet(strings.Repeat("c", 10)+" "+exact, exact, true); !strings.HasSuffix(got, "«") || len(got) > 500 {
		t.Errorf("match that fits after the cut: %d bytes", len(got))
	}
	// Codex's last byte cases: a match that fits with a trailing … only, and a phrase across two words.
	q492 := strings.Repeat("s", 492)
	if got := snippet("x"+q492+" tail", q492, true); !strings.Contains(got, q492+"«") || len(got) > 500 {
		t.Errorf("match with a trailing … only: %d bytes", len(got))
	}
	if got := snippet(strings.Repeat("p", 280)+" foo "+strings.Repeat("b", 120), "foo_"+strings.Repeat("b", 120), false); !strings.HasSuffix(got, "«") || len(got) > 500 {
		t.Errorf("phrase across two words: %d bytes, ends %q", len(got), got[max(0, len(got)-8):])
	}
	// A phrase over 26 words after 15 others is held whole in the window (Codex's review).
	words26 := strings.TrimSpace(strings.Repeat("a ", 26))
	if got := snippet(strings.Repeat("palabra ", 15)+words26, strings.ReplaceAll(words26, " ", "_"), false); strings.Count(got, "»a«") != 26 {
		t.Errorf("phrase over 26 words: %q", got)
	}
	// Greek final sigma is one letter with σ to the index's case folding (Codex's release review).
	if got := snippet(filler+"ΚΌΣΜΟΣ", "κόσμος", false); !strings.Contains(got, "»ΚΌΣΜΟΣ«") {
		t.Errorf("final sigma: %q", got)
	}
	if got := snippet(filler+"xΚΟΣz", "κος", true); !strings.Contains(got, "x»ΚΟΣ«z") { // substring: Unicode case folding too
		t.Errorf("substring with final sigma: %q", got)
	}
	if got := snippet(filler+"5 µm", "μm", false); !strings.Contains(got, "»µm«") { // micro sign and mu fold together
		t.Errorf("micro sign: %q", got)
	}
	// Any text and query: never more than 500 bytes, never a cut rune.
	for _, tc := range [][2]string{{strings.Repeat("é", 400) + " x", "x"}, {strings.Repeat("ab ", 300), "ab"}, {"", "x"}} {
		if got := snippet(tc[0], tc[1], false); len(got) > 500 || !utf8.ValidString(got) {
			t.Errorf("snippet of %.10q: %d bytes, valid %v", tc[0], len(got), utf8.ValidString(got))
		}
	}
	// A word search of many words keeps its 40-word window.
	many := strings.TrimSpace(strings.Repeat("t ", 41))
	if got := snippet(strings.Repeat("palabra ", 20)+"t"+strings.Repeat(" palabra", 60), many, false); len(strings.Fields(got)) > 41 || !strings.Contains(got, "»t«") {
		t.Errorf("word search of 41 words: %d fields: %q", len(strings.Fields(got)), got)
	}
	long := strings.TrimSpace(strings.Repeat("w ", 30))
	if got := snippet(filler+"x"+long+" end", long, true); !strings.Contains(got, "x»"+long+"«") { // a match of 30 words fits whole
		t.Errorf("long substring: %q", got)
	}
	if got := snippet("xfoo barz xfoo  barz", "foo bar", true); got != "x»foo bar«z xfoo barz" { // nor a later one
		t.Errorf("double space after the match: %q", got)
	}
	// An accent written as a combining mark (o + U+0301) is part of the word, as in the index.
	if got := snippet(filler+"una canción vieja", "cancion", false); !strings.Contains(got, "»canción«") {
		t.Errorf("combining accent: %q", got)
	}
	// A » the user wrote is not taken for the snippet's own mark when cutting a long text.
	if got := snippet("» "+strings.Repeat("x", 600)+" deploy now", "deploy", false); !strings.Contains(got, "»deploy« now") {
		t.Errorf("user's » before a long word: %q", got)
	}
	// Marks the user wrote stay as written; only the snippet's own are joined.
	if got := snippet("deploy «→»", "deploy", false); got != "»deploy« «→»" {
		t.Errorf("user's marks: %q", got)
	}
	// Many matches in one long word are marked in one pass, not by copying the word for each.
	start := time.Now()
	if got := snippet(strings.Repeat("a_", 100000), "a", false); !strings.HasPrefix(got, "»a_a") || time.Since(start) > 2*time.Second {
		t.Errorf("a long word of matches took %s: %.40q", time.Since(start), got)
	}
	// One query word of several tokens is a phrase to the index: the snippet finds the tokens together.
	if got := snippet("foo "+filler+"call foo_bar now", "foo_bar", false); !strings.Contains(got, "»foo_bar« now") || strings.Contains(got, "»foo« ") {
		t.Errorf("phrase: %q", got)
	}
}

// Task 207: a prompt-log path keeps its configured role though a password sits before the role's folder, and without
// roles its project role holds no password (Codex's release review).
func TestPromptLogRoleOfAPathWithAPassword(t *testing.T) {
	pw := "/work/password=abcdefghijklmnop/backend"
	old := cfg
	t.Cleanup(func() { cfg = old })
	cfg.Roles = []roleRule{{Name: "be", Folder: "-backend"}}
	if r := promptLogRole(pw); r != "be" {
		t.Errorf("configured role: %s", r)
	}
	cfg.Roles = []roleRule{{Name: "project:backend", Folder: "-backend"}} // a configured role may be named project:
	if r := promptLogRole(pw); r != "project:backend" {
		t.Errorf("configured project: role: %s", r)
	}
	cfg.Roles = nil
	if r := promptLogRole(pw); strings.Contains(r, "abcdefghijklmnop") || !strings.HasPrefix(r, "project:") {
		t.Errorf("project role: %s", r)
	}
}

// Task 207: a transcript's cwd from another system (C:\ read on Linux) still gives the role from the whole path, so
// a password in it is told (Codex's review).
func TestRoleFromAForeignPathIsRedacted(t *testing.T) {
	rzNoRoles(t)
	pw := `C:\work\password=abcdefghijklmnopq`
	if runtime.GOOS == "windows" {
		pw = `/work/password=abcdefghijklmnopq`
	}
	if r := roleFor(pw, "project:"+folderName(pw)); strings.Contains(r, "abcdefghijklmnop") {
		t.Errorf("role of a foreign path: %s", r)
	}
}

// Task 207: the session line redacts each name alone: joined first, one name's open quote takes the next one's and
// leaves its password out of the match (Codex's review).
func TestSessionLineRedactsEachName(t *testing.T) {
	rzNoRoles(t)
	db := rzDB(t)
	f := t.TempDir()
	rzSession(t, db, "s1", projectRole(f), f, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzEvent(t, db, "s1", 1, "2026-11-10T08:01:00Z", "user", "prompt", "hola")
	rzExec(t, db, `insert into session_name(session_id, name, first_seen) values ('s1', 'x password="a', '2026-11-10T08:00:00Z'), ('s1', 'password="hunter2"', '2026-11-10T08:30:00Z'),
		('s1', 'password="hunterA'||char(31)||'hunterB"', '2026-11-10T08:40:00Z')`) // a JSON string may hold the separator (Codex)
	if block := rzBlock(t, db, f); strings.Contains(block, "hunter") || !strings.Contains(block, "(named ") {
		t.Errorf("session line:\n%s", block)
	}
}

// Task 207: the picker reads each earlier name as a row: a name may hold the separator a joined list would split it
// at, breaking a quoted password before redaction (Codex's review).
func TestPickerRedactsEachName(t *testing.T) {
	rzNoRoles(t)
	db := rzDB(t)
	f := t.TempDir()
	rzSession(t, db, "s1", projectRole(f), f, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzEvent(t, db, "s1", 1, "2026-11-10T08:01:00Z", "user", "prompt", "hola")
	rzExec(t, db, `insert into session_name(session_id, name, first_seen) values ('s1', 'old', '2026-11-10T08:00:00Z'),
		('s1', 'password="hunterA'||char(31)||'hunterB"', '2026-11-10T08:10:00Z'), ('s1', 'now', '2026-11-10T08:20:00Z')`)
	rzExec(t, db, `update session set title = 'now' where id = 's1'`)
	var pick strings.Builder
	if err := pickText(db, &pick, "Ana", "new", "claude-code", f); err != nil {
		t.Fatal(err)
	}
	if out := pick.String(); strings.Contains(out, "hunter") || !strings.Contains(out, "now") || !strings.Contains(out, "old") {
		t.Errorf("picker:\n%s", out)
	}
}

// printed is what fn writes to stdout.
func printed(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan []byte)
	go func() { b, _ := io.ReadAll(r); done <- b }()
	fn()
	os.Stdout = old
	w.Close()
	return string(<-done)
}

// Task 207: a store opened read-only before its tables were mended with these patterns (another import holds the
// lock, or none of this version ran yet) shows no project role, which may spell a password folded (Codex's review).
func TestUnmendedProjectRolesHiddenReadOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	pw := `C:\work\password=abcdefghijklmnopq`
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('sessionid-a', 'claude-code', ?, ?, '2026-11-10T10:00:00Z', '2026-11-10T10:00:00Z')`,
		"project:"+folderName(pw), pw)
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text) values ('sessionid-a', 1, '2026-11-10T10:00:00Z', 'user', 'prompt', 'alpha')`)
	mustExec(t, db, `delete from mend_state where scope = 'tables'`)
	db.Close()
	view := func() string {
		ro, err := openReadOnly(path)
		if err != nil {
			t.Fatal(err)
		}
		defer ro.Close()
		return printed(t, func() {
			windowList(ro, 10, "", nil, false)
			windowList(ro, 10, "", nil, true)
			show(ro, "sessionid#1", 2, true)
			stats(ro, t.TempDir())
		})
	}
	if out := view(); strings.Contains(out, "abcdefghijklmnop") || !strings.Contains(out, "alpha") {
		t.Errorf("before the mend:\n%s", out)
	}
	db, _ = openDB(path) // the mend of the tables
	db.Close()
	if out := view(); !strings.Contains(out, projectRole(pw)) {
		t.Errorf("after the mend the role shows again:\n%s", out)
	}
}

// Task 207: each token kind, as redact knows it whole, is told in its folder-name spelling too, either case.
func TestFoldedPatternsTellEveryTokenKind(t *testing.T) {
	r := strings.Repeat
	samples := map[string]string{
		"openrouter-key": "sk-or-v1-" + r("a1B2", 8), "sk-key": "sk-" + r("aB1_", 6), "github-token": "gh" + "p_" + r("aB1", 12),
		"github-pat": "github_pat_" + r("aB1_", 6), "slack-webhook": "https://hooks.slack" + ".com/services/T0/B1/xyz", // in two, so no literal webhook sits here
		"sendgrid-key": "SG." + r("a", 22) + "." + r("b", 43), "google-oauth-secret": "GOCSPX-" + r("aB1", 7),
		"mailgun-key": "key-" + r("0a", 16), "aws-key": "AKIA" + r("AB12", 4), "jwt": "eyJ" + r("a", 10) + "." + r("b", 10) + "." + r("c", 10),
	}
	if len(samples) != len(foldedPatterns) {
		t.Fatalf("%d samples for %d folded kinds", len(samples), len(foldedPatterns))
	}
	// One kind's match inside another's: both are found on the whole name first, so neither leaves the other's part
	// out (Codex's review: an sk- inside a SendGrid key's second part).
	sg := "SG." + r("a", 22) + "." + r("b", 14) + "-sk-" + r("c", 25)
	if got := foldRedacted(folderName(`C:\x\` + sg)); strings.Contains(got, "aaaa") || strings.Contains(got, "bbbb") || strings.Contains(got, "cccc") {
		t.Errorf("overlapping kinds: %s", got)
	}
	for kind, s := range samples {
		if _, k := redact(s); !strings.Contains(k, kind) {
			t.Errorf("fixture: redact does not take %s as %s (%q)", s, kind, k)
		}
		for _, f := range []string{folderName(`C:\x\` + s), "C--x-" + notAlnum.ReplaceAllString(s, "-")} {
			if got := foldRedacted(f); !strings.Contains(got, "redacted-"+kind) {
				t.Errorf("%s folded as %s is not told: %s", kind, f, got)
			}
		}
	}
}

// Task 207: a role or folder stored before, spelling a token as a folder name does, is not shown by search or stats.
func TestStoredDerivedTokenNeverShown(t *testing.T) {
	folded := strings.ToLower(notAlnum.ReplaceAllString(oldTok, "-"))
	root := searchStore(t, map[string][][3]string{"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "alpha one"}}})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `update session set role = ?, cwd = ?`, "project:c--work-"+folded, `C:\work\`+oldTok)
	// a session id that is a token, in the context TRACE wrote: cut to 8 characters before redaction it read as none
	mustExec(t, db, `insert into hook_out(ts, session_id, event, chars) values ('2026-11-10T10:00:00Z', ?, 'SessionStart', 10), ('2026-11-10T10:00:01Z', ?, 'SessionStart', 10)`,
		oldTok, folded) // and one spelled as a folder name does
	db.Close()
	search, _ := traceOut(t, root, 0, "search", "-all", "alpha")
	stats, _ := traceOut(t, root, 0, "stats")
	for name, out := range map[string]string{"search": search, "stats": stats} {
		if strings.Contains(strings.ToLower(out), strings.ToLower(tokPart)) || strings.Contains(out, "ghp_Q7") || strings.Contains(out, "ghp-q7") {
			t.Errorf("%s shows a token:\n%s", name, out)
		}
	}
}
