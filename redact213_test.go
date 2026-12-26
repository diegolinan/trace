package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const frag213 = "privatevalue"

// mend213 mends every event as a store last mended by a release before this one.
func mend213(t *testing.T, f *mutFix) {
	t.Helper()
	mustExec(t, f.db, `update mend_state set fingerprint = 'v0.3.117'`)
	if err := mendEvents(f.db, 10, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
}

// noFrag213 says where the fragment is still kept: the event's text or input, its anchors, the word indexes.
func noFrag213(t *testing.T, f *mutFix) {
	t.Helper()
	for q, want := range map[string]int{
		`select count(*) from event where text like '%` + frag213 + `%' or tool_input like '%` + frag213 + `%'`: 0,
		`select count(*) from anchor where value like '%` + frag213 + `%'`:                                       0,
		`select count(*) from event_fts where event_fts match '` + frag213 + `'`:                                 0,
		`select count(*) from event_tri where event_tri match '` + frag213 + `'`:                                 0,
	} {
		if got := count(t, f.db, q); got != want {
			t.Errorf("%s: %d", q, got)
		}
	}
}

// Task 213, criteria 1 and 3: an event an older release stored with a fragment beside a marker is made again from its
// line in the raw copy: text, tool input, anchors and indexes as an import with today's patterns writes them.
func TestMarkedEventRebuiltFromItsRawLine(t *testing.T) {
	f := newMutFix(t)
	cmd := "curl -H 'Cookie: a=b; sid=" + frag213 + "' https://x.test"
	f.write(t, "s1.jsonl", mutLines(
		mutUser("u1", 0, "my key is sk-"+"Ab3dEf6hIj9kLm2nOp5qRs8tUv and that is all"),
		mutAssistant("a1", 1, "m", mutObj{"type": "tool_use", "id": "t1", "name": "Bash", "input": mutObj{"command": cmd}})))
	f.importAll(t)
	var wantText, wantPrompt, wantInput string
	f.db.QueryRow(`select text, tool_input from event where uuid = 'a1:0'`).Scan(&wantText, &wantInput)
	f.db.QueryRow(`select text from event where uuid = 'u1:0'`).Scan(&wantPrompt)
	if strings.Contains(wantText+wantInput, frag213) {
		t.Fatalf("test setup: today's import keeps the value: %q %q", wantText, wantInput)
	}
	// what v0.3.117 left: a cookie cut at a JSON escape, and a key's tail after its marker
	oldInput := `{"command":"curl -H 'Cookie: [REDACTED:cookie]\u003b sid=` + frag213 + `' https://x.test"}`
	mustExec(t, f.db, `update event set text = ?, tool_input = ? where uuid = 'a1:0'`, "Bash "+oldInput, oldInput)
	mustExec(t, f.db, `update event set text = ? where uuid = 'u1:0'`, "my key is [REDACTED:sk-key]."+frag213+" and that is all")
	mustExec(t, f.db, `insert into anchor(event_id, type, value) select id, 'path', ? from event where uuid = 'u1:0'`, frag213)
	mend213(t, f)
	var text, input, prompt string
	f.db.QueryRow(`select text, tool_input from event where uuid = 'a1:0'`).Scan(&text, &input)
	f.db.QueryRow(`select text from event where uuid = 'u1:0'`).Scan(&prompt)
	if text != wantText || input != wantInput || prompt != wantPrompt {
		t.Errorf("rebuilt:\n%q %q %q\nwant\n%q %q %q", text, input, prompt, wantText, wantInput, wantPrompt)
	}
	noFrag213(t, f)
}

// Task 213, criteria 2 and 3: with no line to make it from (no raw copy, or a line that is not the event's), what is
// glued to an old marker joins it; after a cookie's, the rest of the line or of the JSON string. A JSON text stays
// JSON, and a second mend changes nothing.
func TestMarkedEventWithoutItsLineSwallowsWhatIsGlued(t *testing.T) {
	f := newMutFix(t)
	f.write(t, "s1.jsonl", mutLines(mutUser("u1", 0, "hello there")))
	f.importAll(t)
	// the line there is not this event's: its text before the marker is another
	mustExec(t, f.db, `update event set text = ? where uuid = 'u1:0'`, "other words [REDACTED:sk-key]."+frag213+" end")
	cases := [][2]string{ // as v0.3.117 left it, as the mend must leave it
		{"Bearer [REDACTED:sk-key]." + frag213 + " ok", "Bearer [REDACTED:sk-key] ok"},
		{"curl -H '[REDACTED:cookie]'; sid=" + frag213 + "\nnext line", "curl -H '[REDACTED:cookie]\nnext line"},
		{`curl -H '[REDACTED:cookie]'" ` + frag213 + `"`, "curl -H '[REDACTED:cookie]"},
		{`{"c":"[REDACTED:cookie]\u003b sid=` + frag213 + `","t":30}`, `{"c":"[REDACTED:cookie]","t":30}`},
		{`{"c":"[REDACTED:cookie];\tsid=` + frag213 + `","t":30}`, `{"c":"[REDACTED:cookie]","t":30}`},
		{`{"t":"[REDACTED:cookie]; MODE\nsid =` + frag213 + ` keep"}`, `{"t":"[REDACTED:cookie]"}`},
		{`{"t":"x [REDACTED:sk-key]` + frag213 + `\" y"}`, `{"t":"x [REDACTED:sk-key]\" y"}`},
		{"a [REDACTED:sk-key] b, [REDACTED:jwt]," + frag213, "a [REDACTED:sk-key] b, [REDACTED:jwt]," + frag213},
	}
	for i, c := range cases {
		mustExec(t, f.db, `insert into event(session_id, seq, ts, speaker, kind, text, redacted) values ('s1', ?, '2026-11-10T10:05:00Z', 'user', 'prompt', ?, 'sk-key')`, 100+i, c[0])
	}
	mend213(t, f)
	for i, c := range cases {
		old, want := c[0], c[1]
		var got string
		f.db.QueryRow(`select text from event where session_id = 's1' and seq = ?`, 100+i).Scan(&got)
		if got != want {
			t.Errorf("%q mended to %q, want %q", old, got, want)
		}
		if strings.HasPrefix(old, "{") && !json.Valid([]byte(got)) {
			t.Errorf("%q: not JSON after the mend", got)
		}
	}
	var other string
	f.db.QueryRow(`select text from event where uuid = 'u1:0'`).Scan(&other)
	if other != "other words [REDACTED:sk-key] end" {
		t.Errorf("an event whose line is another's: %q", other)
	}
	const all = `select group_concat(id || ':' || text || coalesce(tool_input, '') || coalesce(redacted, ''), '|') from event`
	var before, after string
	f.db.QueryRow(all).Scan(&before)
	mend213(t, f) // with other patterns again: what it made, it leaves
	f.db.QueryRow(all).Scan(&after)
	if after != before {
		t.Errorf("a second mend changed the events:\n%s\n%s", before, after)
	}
}

// Task 213, criterion 1: a Codex thread's marked event is made again from its rollout, a compressed one too.
func TestMarkedCodexEventRebuiltFromItsRollout(t *testing.T) {
	codex := codexFixture(t)
	empty := t.TempDir()
	f := &mutFix{dir: empty}
	db, err := openDB(filepath.Join(empty, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f.db = db
	if err := runImport(db, filepath.Join(empty, "projects"), filepath.Join(empty, "h.jsonl"), codex, "", "acme", "test"); err != nil {
		t.Fatal(err)
	}
	for old, want := range map[string]string{
		"arreglá el [REDACTED:sk-key]" + frag213:     "arreglá el login",
		"sesión [REDACTED:jwt]." + frag213 + " algo": "sesión vieja comprimida",
	} {
		mustExec(t, db, `update event set text = ? where text = ?`, old, want)
		mend213(t, f)
		if got := count(t, db, `select count(*) from event where text = ?`, want); got != 1 {
			t.Errorf("%q: %d events made again as %q", old, got, want)
		}
	}
	noFrag213(t, f)
}

// Task 213 (ponytail review): a thread Codex moved to archived_sessions is read where it is now; a restored store's
// events (their source the raw copy itself) are made again too; a relay's result and an alarm are their tool result;
// an input that starts otherwise is another event's; a uuid's negative place reads nothing.
func TestMarkedEventFoundWhereItsLineIsNow(t *testing.T) {
	codex := codexFixture(t)
	empty := t.TempDir()
	db, err := openDB(filepath.Join(empty, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := &mutFix{dir: empty, db: db}
	imp := func() {
		if err := runImport(db, filepath.Join(empty, "projects"), filepath.Join(empty, "h.jsonl"), codex, "", "acme", "test"); err != nil {
			t.Fatal(err)
		}
	}
	imp()
	from := filepath.Join(codex, "sessions", "2026", "11", "10", "rollout-a-t-main.jsonl")
	to := filepath.Join(codex, "archived_sessions", "rollout-a-t-main.jsonl")
	os.MkdirAll(filepath.Dir(to), 0o755)
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	imp()
	mustExec(t, db, `update event set text = ? where text = 'arreglá el login'`, "arreglá el [REDACTED:sk-key]"+frag213)
	mend213(t, f)
	if got := count(t, db, `select count(*) from event where text = 'arreglá el login'`); got != 1 {
		t.Errorf("a moved rollout's event made again %d times", got)
	}
}

func TestMarkedEventOfARestoredStoreAndOtherKinds(t *testing.T) {
	f := newMutFix(t)
	f.write(t, "s1.jsonl", mutLines(
		mutUser("u1", 0, "hello there friend"),
		mutAssistant("a1", 1, "m", mutObj{"type": "tool_use", "id": "t1", "name": "Bash", "input": mutObj{"command": "ls -la"}}),
		mutToolResult("r1", 2, "t1", "listing of files", false),
		mutUser("u2", 3, "second prompt here")))
	f.importAll(t)
	// as restore leaves it: the source is the raw copy, no copy beside it
	mustExec(t, f.db, `update source_file set path = archived_as, archived_as = null`)
	mustExec(t, f.db, `update event set text = ? where uuid = 'u1:0'`, "hello [REDACTED:sk-key]"+frag213)
	mustExec(t, f.db, `update event set text = ?, kind = 'relay' where uuid = 'r1:0'`, "listing [REDACTED:sk-key]"+frag213)
	mustExec(t, f.db, `update event set tool_input = ? where uuid = 'a1:0'`, `{"command":"rm [REDACTED:sk-key]`+frag213+`"}`)
	mustExec(t, f.db, `update event set text = ?, uuid = 'u2:-1' where uuid = 'u2:0'`, "second [REDACTED:sk-key]"+frag213)
	mend213(t, f)
	for uuid, want := range map[string]string{"u1:0": "hello there friend", "r1:0": "listing of files", "u2:-1": "second [REDACTED:sk-key]"} {
		var got string
		f.db.QueryRow(`select text from event where uuid = ?`, uuid).Scan(&got)
		if got != want {
			t.Errorf("%s: %q, want %q", uuid, got, want)
		}
	}
	var input string
	f.db.QueryRow(`select tool_input from event where uuid = 'a1:0'`).Scan(&input)
	if input != `{"command":"rm [REDACTED:sk-key]"}` {
		t.Errorf("an input that starts otherwise: %q", input)
	}
}

// Task 213: a source asked for a line before the one it last read opens again; one asked past its end gives none and
// opens again for an earlier line; with more sources than may stay open, each is opened again as asked.
func TestLineSourcesReadBackAndPastTheEnd(t *testing.T) {
	f := newMutFix(t)
	f.write(t, "s1.jsonl", mutLines(mutUser("a1", 0, "one"), mutUser("a2", 1, "two"), mutUser("a3", 2, "three")))
	f.write(t, "s2.jsonl", mutLines(mutUser("b1", 0, "uno"), mutUser("b2", 1, "dos")))
	f.importAll(t)
	rows, err := mendRows(f.db, 0, 1000, 100)
	if err != nil || len(rows) != 5 {
		t.Fatalf("rows %d, %v", len(rows), err)
	}
	old := maxOpenSources
	t.Cleanup(func() { maxOpenSources = old })
	for _, limit := range []int{32, 1} {
		maxOpenSources = limit
		ls := newLineSources(f.db)
		order := []int{2, 1, 0, 4, 3, 1} // back within a file, across files, and back to the first
		for _, i := range order {
			r := rows[i]
			line, ok := ls.lineAt(&r)
			if !ok || !strings.Contains(string(line), `"uuid":"`+strings.TrimSuffix(r.uuid, ":0")+`"`) {
				t.Errorf("limit %d: %s: %q %v", limit, r.uuid, line, ok)
			}
			if len(ls.open) > limit {
				t.Errorf("limit %d: %d open after %s", limit, len(ls.open), r.uuid)
			}
		}
		past := rows[2]
		past.offset += 10_000
		if _, ok := ls.lineAt(&past); ok {
			t.Errorf("limit %d: a line past the end", limit)
		}
		if line, ok := ls.lineAt(&rows[0]); !ok || !strings.Contains(string(line), `"a1"`) {
			t.Errorf("limit %d: after the end, the first line: %q %v", limit, line, ok)
		}
		mid := rows[0]
		mid.offset += 3 // inside a line: none starts there
		if _, ok := ls.lineAt(&mid); ok {
			t.Errorf("limit %d: a line inside another", limit)
		}
		if len(ls.open) > limit {
			t.Errorf("limit %d: %d open", limit, len(ls.open))
		}
		// forward, one line twice, from inside a line on: one source, never opened again
		ls.lineAt(&rows[0])
		kept := ls.open[rows[0].source()]
		for _, r := range []mendRow{rows[0], mid, rows[1], rows[1], rows[2]} {
			ls.lineAt(&r)
		}
		if ls.open[rows[0].source()] != kept {
			t.Errorf("limit %d: a source read forward was opened again", limit)
		}
		ls.close()
		if len(ls.open) != 0 {
			t.Errorf("limit %d: %d left open", limit, len(ls.open))
		}
	}
}

// Task 213 (mutation testing): only a marked event is made again, and only from its own line, of its kind, as the
// import parses it (a subagent's own transcript too); a copy gone, a uuid naming no place among the line's events, a
// line of another Codex record, or a kind of another falls back; markers glued one after another each take theirs.
func TestRebuildOnlyTheStoredEvent(t *testing.T) {
	f := newMutFix(t)
	alarm := "trace-alarm:5:0123456789abcdef"
	f.write(t, "s1.jsonl", mutLines(
		mutUser("u1", 0, "first words here"), mutUser("u2", 1, "second words here"), mutUser("u3", 2, "third words here"),
		mutUser("u4", 3, "fourth words here"), mutUser("u5", 4, "fifth words here"), mutUser("u6", 5, "sixth words here"),
		mutUser("u7", 8, "seventh words here"),
		mutAssistant("a1", 6, "m", mutObj{"type": "tool_use", "id": "t1", "name": "Bash", "input": mutObj{"command": "ls"}}),
		mutToolResult("r1", 7, "t1", "result words here", false)))
	f.write(t, "s1/subagents/agent-a.jsonl", mutLines(mutUser("q1", 0, alarm+" asks this")))
	f.write(t, "s2.jsonl", mutLines(mutUser("g0", 0, "before the gone one"), mutUser("g1", 1, "gone words here")))
	f.importAll(t)
	os.Remove(f.raw("s2.jsonl"))
	set := func(uuid, text string) {
		mustExec(t, f.db, `update event set text = ? where uuid = ?`, text, uuid)
	}
	set("u1:0", "first words")                            // no marker: kept as stored, though its line goes on
	set("u2:0", "second [REDACTED:sk-key]"+frag213)       // made again
	mustExec(t, f.db, `update event set text = ?, uuid = 'u3' where uuid = 'u3:0'`, "third [REDACTED:sk-key]"+frag213)
	mustExec(t, f.db, `update event set text = ?, uuid = 'u4:x' where uuid = 'u4:0'`, "fourth [REDACTED:sk-key]"+frag213)
	mustExec(t, f.db, `update event set text = ?, uuid = 'u5:1' where uuid = 'u5:0'`, "fifth [REDACTED:sk-key]"+frag213)
	mustExec(t, f.db, `update event set text = ?, kind = 'reply' where uuid = 'u6:0'`, "sixth [REDACTED:sk-key]"+frag213)
	mustExec(t, f.db, `update event set text = ?, kind = 'alarm' where uuid = 'r1:0'`, "result [REDACTED:sk-key]"+frag213)
	mustExec(t, f.db, `update event set text = ?, kind = 'alarm' where uuid = 'u7:0'`, "seventh [REDACTED:sk-key]"+frag213)
	set("q1:0", alarm+" [REDACTED:sk-key]"+frag213)
	set("g1:0", "gone [REDACTED:sk-key]"+frag213)
	mustExec(t, f.db, `insert into event(session_id, seq, ts, speaker, kind, text) values ('s1', 50, '2026-11-10T10:09:00Z', 'user', 'prompt', ?)`,
		"[REDACTED:sk-key]aa"+frag213+"[REDACTED:jwt]bb"+frag213+" end")
	mend213(t, f)
	for uuid, want := range map[string]string{
		"u1:0": "first words", "u2:0": "second words here", "u3": "third [REDACTED:sk-key]",
		"u7:0": "seventh [REDACTED:sk-key]",
		"u4:x": "fourth [REDACTED:sk-key]", "u5:1": "fifth [REDACTED:sk-key]", "u6:0": "sixth [REDACTED:sk-key]",
		"r1:0": "result words here", "q1:0": alarm + " asks this", "g1:0": "gone [REDACTED:sk-key]",
	} {
		var got string
		f.db.QueryRow(`select text from event where uuid = ?`, uuid).Scan(&got)
		if got != want {
			t.Errorf("%s: %q, want %q", uuid, got, want)
		}
	}
	var glued string
	f.db.QueryRow(`select text from event where seq = 50`).Scan(&glued)
	if glued != "[REDACTED:sk-key][REDACTED:jwt] end" {
		t.Errorf("markers glued one after another: %q", glued)
	}
}

// Task 213 (mutation testing): a Codex event whose line is another record's (its uuid names another) falls back,
// though nothing stands before its marker and the line makes an event of its kind; a moved rollout is told by its whole name, not by a name holding it.
func TestCodexLineOfAnotherRecordFallsBack(t *testing.T) {
	codex := codexFixture(t)
	empty := t.TempDir()
	db, err := openDB(filepath.Join(empty, "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	f := &mutFix{dir: empty, db: db}
	if err := runImport(db, filepath.Join(empty, "projects"), filepath.Join(empty, "h.jsonl"), codex, "", "acme", "test"); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `update event set text = ?, uuid = 'codex:t-main:99:0' where text = 'arreglá el login'`, "[REDACTED:sk-key]"+frag213)
	// the rollout moves; a file whose name holds its name, of another thread, is no copy of it
	day := filepath.Join(codex, "sessions", "2026", "11", "10")
	decoy := filepath.Join(codex, "aa", "old-rollout-a-t-main.jsonl") // read before archived_sessions
	os.MkdirAll(filepath.Dir(decoy), 0o755)
	os.WriteFile(decoy, []byte(codexSub), 0o644)
	mustExec(t, db, `insert into source_file(host, path) values ('codex', ?)`, decoy)
	to := filepath.Join(codex, "archived_sessions", "rollout-a-t-main.jsonl")
	os.MkdirAll(filepath.Dir(to), 0o755)
	os.Rename(filepath.Join(day, "rollout-a-t-main.jsonl"), to)
	mustExec(t, db, `insert into source_file(host, path) values ('codex', ?)`, to)
	mustExec(t, db, `update event set text = ? where text = 'listo, arreglado' and kind = 'reply'`, "listo, [REDACTED:sk-key]"+frag213)
	mend213(t, f)
	if got := count(t, db, `select count(*) from event where text = ?`, "[REDACTED:sk-key]"); got != 1 {
		t.Errorf("an event on another record's line: %d fell back", got)
	}
	if got := count(t, db, `select count(*) from event where text = 'listo, arreglado' and kind = 'reply'`); got != 1 {
		t.Errorf("the moved rollout, past a file whose name holds its name: %d made again", got)
	}
}

// Task 213 (mutation testing): a batch with no event left in its range (ids have gaps) moves the cursor to the top.
func TestMendBatchWithNoEventLeft(t *testing.T) {
	f := newMutFix(t)
	f.write(t, "s1.jsonl", mutLines(mutUser("u1", 0, "only words")))
	f.importAll(t)
	mustExec(t, f.db, `update mend_state set fingerprint = ?, cursor = (select max(id) from event), top = (select max(id) + 10 from event) where scope = 'event'`, patternFingerprint)
	if err := mendEvents(f.db, 10, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if got := count(t, f.db, `select count(*) from mend_state where scope = 'event' and cursor = top`); got != 1 {
		t.Errorf("the cursor did not reach the top")
	}
}

// Task 213: until the mend reaches it, an old event's fragment is not shown by a search's window or by show either.
func TestUnmendedFragmentNeverShown(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"sessionid-a": {
		{"2026-11-10T10:00:00Z", "prompt", "Bearer [REDACTED:sk-key]." + frag213 + " ok"},
		{"2026-11-10T10:01:00Z", "prompt", "plain words"}}})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `insert into mend_state(scope, fingerprint, cursor, top) values ('event', 'v0.3.117', 0, 2)
		on conflict(scope) do update set fingerprint = 'v0.3.117', cursor = 0, top = 2`)
	db.Close()
	window, _ := traceOut(t, root, 0, "search", "-all", "-since", "2026-11-01")
	show, _ := traceOut(t, root, 0, "show", "-all", "-n", "5", "sessionid-a#2")
	for name, out := range map[string]string{"window": window, "show": show} {
		if strings.Contains(out, frag213) || !strings.Contains(out, "Bearer [REDACTED:sk-key] ok") || !strings.Contains(out, "plain words") {
			t.Errorf("%s:\n%s", name, out)
		}
	}
}
