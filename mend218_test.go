package main

import (
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Task 218: the mend redacting stored events again never holds the store's lock long: another process that waits 1 s
// for it (as rule add waits 10 s), a command's or a hook's, always writes while the mend runs. Before the fix, 13 of
// about 100 such writes failed.
func TestMendLetsOthersWrite(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "alpha one"}}})
	dbPath := filepath.Join(root, "trace", "trace.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	body := strings.Repeat("the build log goes on and on with words ", 60) // a tool output; one batch's writes take seconds
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		if _, err := tx.Exec(`insert into event(session_id, seq, ts, speaker, kind, text) values ('sessionid-a', ?, '2026-11-10T10:01:00Z', 'tool', 'tool_result', ?)`,
			i+2, body+"\nCookie: sid=private"+"value\n"+body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `update mend_state set fingerprint = 'v0.3.118' where scope != 'piece'`) // the redaction's, not the pieces' (SPEC Q8)
	mustExec(t, db, `create table probe(x)`)
	var outs [2]strings.Builder
	var probes [2]*exec.Cmd
	for i, hook := range []string{"", "hook"} {
		probes[i] = exec.Command(os.Args[0], "-test.run=^TestMendProbe$", "-test.count=1")
		probes[i].Env = append(os.Environ(), "TRACE_MEND_PROBE="+dbPath, "TRACE_MEND_PROBE_HOOK="+hook, fmt.Sprintf("TRACE_MEND_PROBE_READY=%s.ready%d", dbPath, i))
		probes[i].Stdout, probes[i].Stderr = &outs[i], &outs[i]
		if err := probes[i].Start(); err != nil {
			t.Fatal(err)
		}
		p := probes[i]
		t.Cleanup(func() { os.WriteFile(dbPath+".stop", nil, 0o644); p.Process.Kill() }) // never left running (review 532dfac0)
	}
	for i := range probes { // both probes have written once before the mend starts (review f8184956)
		for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if _, err := os.Stat(fmt.Sprintf("%s.ready%d", dbPath, i)); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("probe %d never wrote: %s", i, outs[i].String())
			}
		}
	}
	var during int
	db.QueryRow(`select count(*) from probe`).Scan(&during)
	err = mendEvents(db, 2000, func() bool { return false })
	var after int
	db.QueryRow(`select count(*) from probe`).Scan(&after)
	os.WriteFile(dbPath+".stop", nil, 0o644)
	for i, p := range probes {
		if werr := p.Wait(); werr != nil || !strings.Contains(outs[i].String(), "PROBE fails=0 ") {
			t.Errorf("a %q write while the mend ran failed: %v %s", []string{"command", "hook"}[i], werr, outs[i].String())
		}
	}
	if after-during < 2 {
		t.Errorf("only %d probe writes landed while the mend ran", after-during)
	}
	if err != nil {
		t.Fatal(err)
	}
	var left int
	db.QueryRow(`select count(*) from event where text like '%privatevalue%'`).Scan(&left)
	if left != 0 {
		t.Errorf("%d events still hold the value", left)
	}
}

// TestMendProbe is TestMendLetsOthersWrite's other process: it writes every 20 ms until told to stop, each write from
// a fresh open waiting at most 1 s (a hook's way with TRACE_MEND_PROBE_HOOK), and says how many failed.
func TestMendProbe(t *testing.T) {
	path := os.Getenv("TRACE_MEND_PROBE")
	if path == "" {
		t.Skip("run by TestMendLetsOthersWrite")
	}
	open := func(p string) (*sql.DB, error) { return openWaiting(p, 1000, nil) }
	if os.Getenv("TRACE_MEND_PROBE_HOOK") != "" {
		open = openHookDB
	}
	writes, fails, ready := 0, 0, false
	for {
		if _, err := os.Stat(path + ".stop"); err == nil {
			break
		}
		db, err := open(path)
		if err == nil {
			_, err = db.Exec(`insert into probe values (1)`)
			db.Close()
		}
		if err != nil {
			fails++
		} else if !ready { // the first write that lands, not the first tried (review 532dfac0)
			ready = os.WriteFile(os.Getenv("TRACE_MEND_PROBE_READY"), nil, 0o644) == nil
		}
		writes++
		time.Sleep(20 * time.Millisecond)
	}
	fmt.Printf("PROBE fails=%d writes=%d\n", fails, writes)
}

// Rows written fast go in one transaction, not one each: the 100 ms are a budget, not a row's limit.
func TestMendWriteBatchesFastRows(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"sessionid-a": {
		{"2026-11-10T10:00:00Z", "prompt", "alpha one"}, {"2026-11-10T10:01:00Z", "prompt", "beta two"}, {"2026-11-10T10:02:00Z", "prompt", "gamma three"}}})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`select id, session_id, coalesce(text, ''), coalesce(tool_input, ''), kind, speaker from event order by id`)
	if err != nil {
		t.Fatal(err)
	}
	var all []mendRow
	for rows.Next() {
		var r mendRow
		rows.Scan(&r.id, &r.sid, &r.was, &r.wasInput, &r.kind, &r.speaker)
		r.text, r.input = r.was+" mended", r.wasInput // a change to write, the row as read (review 9a371270)
		all = append(all, r)
	}
	rows.Close()
	if n, err := mendWrite(db, all); err != nil || n != len(all) || n < 3 {
		t.Errorf("mendWrite wrote %d of %d rows in one call: %v", n, len(all), err)
	}
	var mended int
	db.QueryRow(`select count(*) from event where text like '% mended'`).Scan(&mended)
	if mended != len(all) {
		t.Errorf("%d of %d rows updated", mended, len(all))
	}
}

// An event deleted between the mend's read and its write gets no anchors back.
func TestMendWriteSkipsADeletedEvent(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "alpha one https://example.com/x"}}})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var r mendRow
	if err := db.QueryRow(`select id, text, kind, speaker from event limit 1`).Scan(&r.id, &r.text, &r.kind, &r.speaker); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `delete from anchor where event_id = ?`, r.id)
	mustExec(t, db, `delete from event where id = ?`, r.id)
	if n, err := mendWrite(db, []mendRow{r}); err != nil || n != 1 {
		t.Fatalf("mendWrite: %d %v", n, err)
	}
	var anchors int
	db.QueryRow(`select count(*) from anchor where event_id = ?`, r.id).Scan(&anchors)
	if anchors != 0 {
		t.Errorf("%d anchors for a deleted event", anchors)
	}
}
