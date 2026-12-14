package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC I5: the call-name lookup goes by the call id's index, before and after ANALYZE, never walking a session.
func TestCallNameLookupUsesCallIndex(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	plan := func() string {
		var all string
		rows, err := db.Query("explain query plan "+callNameSQL, "s", "call_1")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, unused int
			var detail string
			rows.Scan(&id, &parent, &unused, &detail)
			all += detail + "; "
		}
		return all
	}
	before := plan()
	// One call and its result, so ANALYZE records numbers: on so small a table they favour a scan.
	for i, kind := range []string{"tool_call", "tool_result"} {
		if i == 0 {
			db.Exec("insert into session(id, host, role) values ('s', 'codex', 'main')")
		}
		if _, err := db.Exec("insert into event(session_id, seq, ts, speaker, kind, tool_use_id) values ('s', ?, '2026-12-14T00:00:00Z', 'a', ?, 'call_1')", i, kind); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec("analyze"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{before, plan()} {
		if !strings.Contains(p, "SEARCH event USING INDEX event_call (tool_use_id=? AND session_id=?)") || strings.Contains(p, "TEMP B-TREE") {
			t.Errorf("the lookup's plan: %s", p)
		}
	}
}

// SPEC I5: a result read in a later import is named after its own session's call, though another session used the
// same call id with another tool, stored after it.
func TestLaterResultNamedFromItsOwnSession(t *testing.T) {
	root := t.TempDir()
	codex := filepath.Join(root, "codex")
	day := filepath.Join(codex, "sessions", "2026", "11", "10")
	os.MkdirAll(day, 0o755)
	call := func(id, tool string) string {
		return `{"timestamp":"2026-11-10T12:00:02Z","ordinal":1,"type":"response_item","payload":{"type":"function_call","name":"` + tool + `","arguments":"{}","call_id":"same"}}` + "\n"
	}
	result := `{"timestamp":"2026-11-10T12:00:03Z","ordinal":2,"type":"response_item","payload":{"type":"function_call_output","call_id":"same","output":"done"}}` + "\n"
	meta := func(id string) string {
		return `{"timestamp":"2026-11-10T12:00:00Z","ordinal":0,"type":"session_meta","payload":{"id":"` + id + `","timestamp":"2026-11-10T12:00:00Z","cwd":"/w"}}` + "\n"
	}
	db, err := openDB(filepath.Join(root, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	imp := func() {
		if err := runImport(db, "", "", codex, "", "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	// Another thread, stored first, uses the same call id for a relay tool.
	os.WriteFile(filepath.Join(day, "rollout-b-t-b.jsonl"), []byte(meta("t-b")+call("t-b", "mcp__relay_send")), 0o644)
	imp()
	a := filepath.Join(day, "rollout-a-t-a.jsonl")
	os.WriteFile(a, []byte(meta("t-a")+call("t-a", "exec")), 0o644)
	imp()
	f, _ := os.OpenFile(a, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(result)
	f.Close()
	imp()
	var name, kind string
	db.QueryRow("select coalesce(tool_name, ''), kind from event where session_id = 't-a' and text = 'done'").Scan(&name, &kind)
	if name != "exec" || kind != "tool_result" {
		t.Errorf("t-a's result named %q as %s, want exec as tool_result", name, kind)
	}
}
