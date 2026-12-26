package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// Task 210 (SPEC P1): a session's title and names are stored redacted, from a transcript and from Codex's index, and
// a store that kept them whole is mended, two names that redact the same becoming one with the older date.
const key210 = "ghp_" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv1wXy4zAb3dEf"

func TestTitlesAndNamesStoredRedacted(t *testing.T) {
	f := newMutFix(t)
	f.write(t, "t1.jsonl", mutLines(mutObj{"type": "ai-title", "aiTitle": "deploy " + key210}, mutUser("t1", 0, "hola")))
	f.write(t, "t2.jsonl", mutLines(mutUser("t2", 0, "hola"), mutObj{"type": "custom-title", "customTitle": "mio " + key210},
		mutObj{"type": "agent-name", "agentName": "agente " + key210}))
	f.importAll(t)
	want := map[string]string{"t1": redacted("deploy " + key210), "t2": redacted("agente " + key210)}
	for id, w := range want {
		if got := mutStr(t, f.db, "select title from session where id = ?", id); got != w || strings.Contains(w, "Ab3dEf") {
			t.Errorf("%s title = %q, want %q", id, got, w)
		}
	}
	if got := mutStr(t, f.db, "select group_concat(name, ' | ') from (select name from session_name where session_id = 't2' order by name)"); got != redacted("agente "+key210)+" | "+redacted("mio "+key210) {
		t.Errorf("names = %q", got)
	}
}

func TestCodexNamesStoredRedacted(t *testing.T) {
	s := cmNamed(t, []string{"t-k"}, `{"id":"t-k","thread_name":"hilo `+key210+`","updated_at":"2026-11-10T12:00:00Z"}`)
	if n := s.n("select count(*) from session_name where session_id = 't-k' and name = ?", redacted("hilo "+key210)); n != 1 {
		t.Errorf("redacted names = %d, want 1", n)
	}
}

func TestMendRedactsTitlesAndMergesNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `insert into session(id, host, role, title, started_at, ended_at) values ('s', 'claude-code', 'r', ?, '2026-11-10T10:00:00Z', '2026-11-10T10:00:00Z')`, "deploy "+key210)
	whole, marked := "mio "+key210, redacted("mio "+key210)
	for _, r := range [][]any{
		{whole, "2026-11-12T10:00:00Z"}, {marked, "2026-11-11T10:00:00Z"}, // twins: the older date stays
		{"otro " + key210, nil}, {redacted("otro " + key210), "2026-11-13T10:00:00Z"}, // a date beats none
		{"tercero " + key210, "2026-11-09T10:00:00Z"}, {"plain", nil},
		{"cuarto " + key210, "2026-11-14T10:00:00Z"}, {redacted("cuarto " + key210), nil}, // and the other way round
	} {
		mustExec(t, db, `insert into session_name(session_id, name, first_seen) values ('s', ?, ?)`, r...)
	}
	// two renames of one date keep their order, which their rowids give
	mustExec(t, db, `insert into session_name(session_id, name, first_seen) values ('s2', ?, 'd'), ('s2', 'b', 'd')`, "a "+key210)
	mustExec(t, db, `delete from mend_state where scope = 'tables'`)
	db.Close()
	if db, err = openDB(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := mutStr(t, db, "select title from session where id = 's'"); got != redacted("deploy "+key210) {
		t.Errorf("title = %q", got)
	}
	if got := mutStr(t, db, "select group_concat(name, ' | ') from (select name from session_name where session_id = 's2' order by first_seen, rowid)"); got != redacted("a "+key210)+" | b" {
		t.Errorf("s2 names in order = %q", got)
	}
	got := mutStr(t, db, "select group_concat(name || '@' || coalesce(first_seen, '-'), ' | ') from (select * from session_name where session_id = 's' order by name)")
	want := strings.Join([]string{redacted("cuarto "+key210) + "@2026-11-14T10:00:00Z", marked + "@2026-11-11T10:00:00Z", redacted("otro "+key210) + "@2026-11-13T10:00:00Z",
		"plain@-", redacted("tercero "+key210) + "@2026-11-09T10:00:00Z"}, " | ")
	if got != want {
		t.Errorf("names =\n%s\nwant\n%s", got, want)
	}
}
