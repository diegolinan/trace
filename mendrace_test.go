package main

import (
	"path/filepath"
	"testing"
)

// Review 2a2b2911: an event deleted after the mend read it, and a new one given its id by a concurrent import, keeps
// its own text: the mend writes only a row that is still the one it read.
func TestMendSkipsAReplacedEvent(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "alpha one"}}})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text) values ('sessionid-a', 2, '2026-11-10T10:01:00Z', 'user', 'prompt', 'password: "hunter2"')`)
	var id int64
	db.QueryRow(`select max(id) from event`).Scan(&id)
	changed, _, err := mendRead(db, &lineSources{}, id-1, id, 10)
	if err != nil || len(changed) != 1 {
		t.Fatalf("read %d, %v", len(changed), err)
	}
	mustExec(t, db, `delete from event where id = ?`, id)
	mustExec(t, db, `insert into event(id, session_id, seq, ts, speaker, kind, text) values (?, 'sessionid-a', 3, '2026-11-10T10:02:00Z', 'user', 'prompt', 'a new event')`, id)
	if _, err := mendWrite(db, changed); err != nil {
		t.Fatal(err)
	}
	var text string
	db.QueryRow(`select text from event where id = ?`, id).Scan(&text)
	if text != "a new event" {
		t.Errorf("the new event became %q", text)
	}
}
