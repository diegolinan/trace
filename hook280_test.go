package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dirBytes is every file directly in dir with its bytes.
func dirBytes(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		m[e.Name()] = string(b)
	}
	return m
}

func hookPayload(event, source, sid, cwd string) string {
	b, _ := json.Marshal(map[string]any{"hook_event_name": event, "source": source, "session_id": sid, "cwd": cwd})
	return string(b)
}

// Task 280 (SPEC I8b): a hook on another store with no -archive changes not a byte of that store, on any event and
// either host, and leaves no heartbeat or timing line that would read as a healthy hook.
func TestOtherStoreHookChangesNothing(t *testing.T) {
	db, other := alarmStore(t)
	rzExec(t, db, `insert into task(text, due, created_at, announced_at, fire_state, fire_session, marker) values
		('call Bob', '2026-11-12T09:00:00Z', '2026-11-11T09:00:00Z', '2026-11-12T09:00:00Z', 'delivered', 's1', 'trace-alarm:1:00112233aabbccdd')`)
	db.Close()
	dir := filepath.Dir(other)
	before := dirBytes(t, dir)
	missing := filepath.Join(t.TempDir(), "trace.db")
	root := t.TempDir()
	run := func(dbPath, event, source string, host ...string) {
		t.Helper()
		args := append([]string{"hook", "-db", dbPath}, host...)
		out, errOut, code := runTrace(t, root, hookPayload(event, source, "s1", dir), nil, args...)
		if code != 0 || out != "" || !strings.Contains(errOut, "is not this home's store") {
			t.Errorf("%s %v on another store: exit %d, stdout %q, stderr %q", event, host, code, out, errOut)
		}
	}
	for _, e := range hookEvents {
		run(other, e.name, "startup")
	}
	run(other, "SessionStart", "compact")
	run(other, "Stop", "", "-host", "codex")
	run(missing, "SessionStart", "startup")
	if after := dirBytes(t, dir); len(after) != len(before) {
		t.Errorf("files beside the store: %d before, %d after", len(before), len(after))
	} else {
		for name, b := range before {
			if after[name] != b {
				t.Errorf("%s changed", name)
			}
		}
	}
	if left, _ := os.ReadDir(filepath.Dir(missing)); len(left) != 0 {
		t.Errorf("a hook on a missing store made %d files", len(left))
	}
	if _, err := os.Stat(filepath.Join(root, "trace", "health")); !os.IsNotExist(err) {
		t.Errorf("a refused hook wrote health files: %v", err)
	}
}

// Task 280, criterion 2: on the home's own store a Stop still holds twice for a task not told, then lets the turn end.
func TestHomeStoreStopHoldsTwiceThenEnds(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "trace")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(home, "trace.db")
	db := alarmReopen(t, dbPath)
	rzExec(t, db, `insert into task(text, due, created_at, announced_at, fire_state, fire_session, marker) values
		('call Bob', '2026-11-12T09:00:00Z', '2026-11-11T09:00:00Z', '2026-11-12T09:00:00Z', 'delivered', 's1', 'trace-alarm:1:00112233aabbccdd')`)
	db.Close()
	for i, want := range []int{2, 2, 0} {
		_, errOut, code := runTrace(t, root, hookPayload("Stop", "", "s1", home), nil, "hook")
		if code != want {
			t.Errorf("stop %d on the home store: exit %d, want %d (stderr %q)", i+1, code, want, errOut)
		}
	}
	db = alarmReopen(t, dbPath)
	defer db.Close()
	var holds int
	if err := db.QueryRow(`select holds from task where id = 1`).Scan(&holds); err != nil || holds != 2 {
		t.Errorf("holds = %d (%v), want 2", holds, err)
	}
}
