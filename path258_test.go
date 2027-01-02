package main

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Task 258: a source path spelled another way (with / on Windows, with a "." in it) names the same file: importing
// through it adds no source_file row and leaves the raw copies as they were.
func TestPathSpelledAnotherWayIsTheSameFile(t *testing.T) {
	dir, db, run := setup(t)
	run()
	f, _ := os.OpenFile(filepath.Join(dir, "history.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"display":"un prompt más","timestamp":1762768900000,"project":"D:\\Work\\acme","sessionId":"lost2"}` + "\n")
	f.Close()
	run() // the copy now holds two gzip members, one per import; a rewrite from byte 0 would make it one
	rows := count(t, db, "select count(*) from source_file")
	raw := filepath.Join(dir, "raw", ".claude", "history.jsonl.gz")
	before, err := os.ReadFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	other := func(name string) string { return filepath.ToSlash(dir) + "/./" + name }
	if err := runImport(db, other("projects"), other("history.jsonl"), other("codex"), other("raw"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file"); n != rows {
		t.Errorf("source_file rows %d after the other spelling, want %d", n, rows)
	}
	after, err := os.ReadFile(raw)
	if err != nil || !bytes.Equal(after, before) {
		t.Errorf("the prompt log's raw copy changed: %d bytes, was %d (%v)", len(after), len(before), err)
	}
}

// oldImport reads the prompt log the way a build before task 258 did when given another spelling of its path.
func oldImport(t *testing.T, db *sql.DB, dir string) string {
	t.Helper()
	return oldImportAs(t, db, dir, filepath.ToSlash(dir)+"/./history.jsonl")
}

func oldImportAs(t *testing.T, db *sql.DB, dir, odd string) string {
	t.Helper()
	im := &importer{db: db, archiveDir: filepath.Join(dir, "raw"), scope: "acme", touched: map[string]struct{}{}, unmapped: map[string]int{},
		beats: newStamper(activeHome, time.Now())}
	defer im.closeRaw()
	if err := im.importFile(odd, "prompt-log"); err != nil {
		t.Fatal(err)
	}
	return odd
}

// reopen runs the store's migrations again as an older store would meet them: from user_version 6.
func reopen(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec("pragma user_version = 6"); err != nil {
		t.Fatal(err)
	}
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
}

func addPrompt(t *testing.T, dir, text string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, "history.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString(`{"display":"` + text + `","timestamp":1762768900000,"project":"D:\\Work\\acme","sessionId":"` + text + `"}` + "\n")
}

// A store where the prompt log was only ever read under another spelling: the migration gives its row the clean
// path, so the next import goes on from where it was and appends to the copy, never starting it over.
func TestLoneOddPathTakesTheCleanOne(t *testing.T) {
	dir, db, run := setup(t)
	odd := oldImport(t, db, dir)
	addPrompt(t, dir, "segundo")
	oldImport(t, db, dir) // two members now
	var id int64
	db.QueryRow("select id from source_file where path = ?", odd).Scan(&id)
	raw := filepath.Join(dir, "raw", ".claude", "history.jsonl.gz")
	before, _ := os.ReadFile(raw)
	reopen(t, db)
	addPrompt(t, dir, "tercero")
	run()
	if n := count(t, db, "select count(*) from source_file where path like '%history%'"); n != 1 {
		t.Errorf("prompt log rows %d, want 1", n)
	}
	if n := count(t, db, "select count(*) from source_file where id = ? and path = ?", id, filepath.Join(dir, "history.jsonl")); n != 1 {
		t.Errorf("row %d does not hold the clean path", id)
	}
	after, _ := os.ReadFile(raw)
	if len(before) == 0 || len(after) <= len(before) || !bytes.Equal(after[:len(before)], before) {
		t.Errorf("the copy was not appended to: %d bytes, was %d", len(after), len(before))
	}
}

// A store already hit: both spellings have a row, and the odd one started the copy over shorter than the clean one
// recorded. After the migration the clean row reads its file again from byte 0, the short copy set aside whole, and
// a restore into an empty store finds every prompt, one the log has dropped since included.
func TestTwinPathsRepaired(t *testing.T) {
	dir, db, run := setup(t)
	run()
	addPrompt(t, dir, "segundo")
	run()
	oldImport(t, db, dir) // the copy is now one member, shorter than the clean row's archive_bytes
	// the code before task 265 wrote over the clean row's copy; today's sets it aside: drop that, as a store hit then
	early, _ := filepath.Glob(filepath.Join(dir, "raw", ".claude", "history.jsonl.replaced-*.gz"))
	for _, p := range early {
		os.Remove(p)
	}
	log := filepath.Join(dir, "history.jsonl")
	addPrompt(t, dir, "tercero")
	reopen(t, db)
	imp := func() {
		t.Helper()
		if err := runImport(db, filepath.Join(dir, "projects"), log, filepath.Join(dir, "codex"), filepath.Join(dir, "raw"), "acme", "test"); err != nil {
			t.Fatalf("import after the migration: %v", err)
		}
	}
	// an import without raw copies first must not use up the repair (review 0cc5abbdb2c0d254)
	if err := runImport(db, filepath.Join(dir, "projects"), log, "", "", "acme", "test"); err != nil {
		t.Fatal(err)
	}
	addPrompt(t, dir, "tercero bis")
	imp() // without the migration: "shorter than the ... recorded; not appended to"
	if n := count(t, db, "select count(*) from source_file where skipped = ?", "another spelling of "+log); n != 1 {
		t.Errorf("rows marked as another spelling of the prompt log: %d, want 1", n)
	}
	aside, _ := filepath.Glob(filepath.Join(dir, "raw", ".claude", "history.jsonl.replaced-*.gz"))
	if len(aside) != 1 {
		t.Fatalf("copies set aside %v, want 1", aside)
	}
	b, _ := os.ReadFile(log)
	os.WriteFile(log, b[bytes.IndexByte(b, '\n')+1:], 0o644) // the log drops its first prompt: only the copies set aside hold it
	addPrompt(t, dir, "cuarto")
	imp()
	db2, err := openDB(filepath.Join(dir, "restored.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	raw := filepath.Join(dir, "raw")
	restore := func() int { // the empty scope walks raw/.claude too: a copy set aside is still no transcript (R1)
		t.Helper()
		before := count(t, db2, "select count(*) from event")
		if err := runImport(db2, raw, filepath.Join(raw, ".claude", "history.jsonl.gz"), "", "", "", "restore"); err != nil {
			t.Fatal(err)
		}
		return count(t, db2, "select count(*) from event") - before
	}
	restore()
	if n := restore(); n != 0 { // task 172: restoring twice adds nothing
		t.Errorf("a second restore added %d events", n)
	}
	if n := count(t, db2, "select count(*) from source_file where host = 'claude-code' and path like '%replaced-%'"); n != 0 {
		t.Errorf("%d set-aside prompt logs read as transcripts", n)
	}
	for _, p := range []string{"sesión perdida", "segundo", "tercero", "cuarto"} {
		if count(t, db2, "select count(*) from event where text like ?", "%"+p+"%") == 0 {
			t.Errorf("restore lost the prompt %q", p)
		}
	}
}

// Review 3810f6e7ebf2f735: a prompt log always given as ./history.jsonl is mended too, since imports now clean that
// spelling to history.jsonl; otherwise the next import would start its copy over from byte 0. Since task 262 a
// relative path is read as the absolute one it names now, and a relative row stored before stays its own (the folder
// it was read from is unknown; advise trace-262f): the new row copies to a place of its own, the old copy is left
// whole, and restore gives every prompt back.
func TestRelativeOddPathTakesTheCleanOne(t *testing.T) {
	dir, db, _ := setup(t)
	t.Chdir(dir)
	oldImportAs(t, db, dir, "./history.jsonl")
	addPrompt(t, dir, "segundo")
	oldImportAs(t, db, dir, "./history.jsonl")
	raw := filepath.Join(dir, "raw", ".claude", "history.jsonl.gz")
	before, _ := os.ReadFile(raw)
	reopen(t, db)
	addPrompt(t, dir, "tercero")
	if err := runImport(db, "", "./history.jsonl", "", filepath.Join(dir, "raw"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where path = 'history.jsonl' and read_to_byte > 0"); n != 1 {
		t.Errorf("rows under the clean relative path: %d, want 1, as it was", n)
	}
	if n := count(t, db, "select count(*) from source_file where path = ?", filepath.Join(dir, "history.jsonl")); n != 1 {
		t.Errorf("rows under the absolute path: %d, want 1", n)
	}
	if after, _ := os.ReadFile(raw); len(before) == 0 || !bytes.Equal(after, before) {
		t.Errorf("the old row's copy changed: %d bytes, was %d", len(after), len(before))
	}
	if got := h264Restore(t, filepath.Join(dir, "raw"), "acme"); !strings.Contains(got, "segundo") || !strings.Contains(got, "tercero") {
		t.Errorf("restore gave %q, want every prompt", got)
	}
}

// Review 3810f6e7ebf2f735: restore reads the copies set aside before the log, so a lost session's prompts keep the
// order they were said in; and it finds them beside a log named without a folder. Review 3f7cb5a0a2da7dca: in any
// letter case, the one the walk leaves out (besideLog).
func TestRestoreReadsSetAsideLogsFirst(t *testing.T) {
	for _, name := range []string{"history.jsonl.replaced-20261201T000000.gz", "HISTORY.jsonl.REPLACED-20261201T000000.gz"} {
		t.Run(name, func(t *testing.T) { restoreReadsSetAsideFirst(t, name) })
	}
}

func restoreReadsSetAsideFirst(t *testing.T, aside string) {
	dir := t.TempDir()
	logs := filepath.Join(dir, "raw", ".claude")
	os.MkdirAll(logs, 0o755)
	gz := func(name, text string, ms int) {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		fmt.Fprintf(zw, `{"display":"%s","timestamp":%d,"project":"D:\\Work\\acme","sessionId":"gone"}`+"\n", text, ms)
		zw.Close()
		os.WriteFile(filepath.Join(logs, name), b.Bytes(), 0o644)
	}
	gz(aside, "primero", 1762768800000)
	gz("history.jsonl.gz", "segundo", 1762768900000)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t.Chdir(logs)
	if err := runImport(db, filepath.Join(dir, "raw"), "history.jsonl.gz", "", "", "", "restore"); err != nil {
		t.Fatal(err)
	}
	seq := func(text string) int { return count(t, db, "select coalesce(max(seq), -1) from event where text like ?", "%"+text+"%") }
	if a, b := seq("primero"), seq("segundo"); a < 0 || b < 0 || a >= b {
		t.Errorf("seq of the older prompt %d, of the newer %d: want both, older first", a, b)
	}
	if n := count(t, db, "select count(*) from source_file where host = 'claude-code'"); n != 0 { // review eccf7d9a053f998f
		t.Errorf("%d prompt logs read as transcripts too", n)
	}
}

// Review 31607c9d6c36bf34: copies set aside in one second sort by their number, -10 after -2.
func TestPromptLogsSameSecondOrder(t *testing.T) {
	dir := t.TempDir()
	var want []string
	for _, s := range []string{"", "-2", "-10"} {
		p := filepath.Join(dir, "history.jsonl.replaced-20261201T000000"+s+".gz")
		os.WriteFile(p, nil, 0o644)
		want = append(want, p)
	}
	// review bb706bc2299fa1cf: the log's part of the name in any letter case, sorted by its time; the rest exact
	upper := filepath.Join(dir, "HISTORY.jsonl.REPLACED-20261201T000004.gz")
	os.WriteFile(upper, nil, 0o644)
	want = append(want, upper)
	os.WriteFile(filepath.Join(dir, "history.jsonl.replaced-20261201T000002.GZ"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "history.jsonl.replaced-20261201t000003.gz"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "history.jsonl.replaced-not-a-copy.jsonl.gz"), nil, 0o644) // review 9ba4e894c58f6d4d
	os.Mkdir(filepath.Join(dir, "history.jsonl.replaced-20261201T000001.gz"), 0o755)          // not a plain file
	log := filepath.Join(dir, "history.jsonl.gz")
	got, err := promptLogs(log)
	if want = append(want, log); err != nil || !slices.Equal(got, want) {
		t.Errorf("promptLogs %v (%v), want %v", got, err, want)
	}
}

// Review 31607c9d6c36bf34: a restore before task 258 read a set-aside prompt log as a transcript, to its end; the
// mend makes it a prompt log, so the next restore brings its prompts back.
func TestOlderRestoreSetAsideReadAgain(t *testing.T) {
	dir := t.TempDir()
	logs := filepath.Join(dir, "raw", ".claude")
	os.MkdirAll(logs, 0o755)
	gz := func(name, text string, ms int) string { // one lost session, "gone"
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		fmt.Fprintf(zw, `{"display":"%s","timestamp":%d,"project":"D:\\Work\\acme","sessionId":"gone"}`+"\n", text, ms)
		zw.Close()
		p := filepath.Join(logs, name)
		os.WriteFile(p, b.Bytes(), 0o644)
		return p
	}
	aside := gz("history.jsonl.replaced-20261201T000000.gz", "apartado", 1762768800000)
	current := gz("history.jsonl.gz", "actual", 1762768900000)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	im := &importer{db: db, touched: map[string]struct{}{}, unmapped: map[string]int{}, beats: newStamper(activeHome, time.Now())}
	if err := im.importFile(aside, "claude-code"); err != nil { // as restore did before
		t.Fatal(err)
	}
	if err := im.importFile(current, "prompt-log"); err != nil {
		t.Fatal(err)
	}
	seq := func(text string) int { return count(t, db, "select coalesce(max(seq), -1) from event where text like ?", "%"+text+"%") }
	newer := seq("actual")
	others := []string{ // transcripts' names (reviews 01d27666b80272ce, 1b1a1536e5d74b79)
		filepath.Join(logs, "myhistory.jsonl.replaced-20261201T000000.gz"),
		filepath.Join(logs, "history.jsonl.replaced-extra.replaced-20261201T000000.gz"),
	}
	for _, o := range others {
		db.Exec("insert into source_file(host, path) values ('claude-code', ?)", o)
	}
	reopen(t, db)
	for _, o := range others {
		if n := count(t, db, "select count(*) from source_file where path = ? and host = 'claude-code'", o); n != 1 {
			t.Errorf("the mend made the transcript %s a prompt log", filepath.Base(o))
		}
	}
	if err := runImport(db, filepath.Join(dir, "raw"), current, "", "", "", "restore"); err != nil {
		t.Fatal(err)
	}
	if seq("apartado") < 0 {
		t.Error("the set-aside prompt log read before as a transcript was not read again")
	}
	// Known limit, agreed with Codex (advise trace-258-b): the prompt found late goes after the one stored, which
	// keeps its address <session>#<seq>; nothing is renumbered.
	if got := seq("actual"); got != newer {
		t.Errorf("the stored prompt moved from #%d to #%d", newer, got)
	}
}

// Advise trace-258-c: a copy of unknown length is set aside even when the next copying import reads from byte 0,
// as it does after an import without copies saw the log rewritten empty.
func TestUnknownCopySetAsideAfterAnEmptyRewrite(t *testing.T) {
	dir, db, run := setup(t)
	run()
	raw := filepath.Join(dir, "raw", ".claude", "history.jsonl.gz")
	before, _ := os.ReadFile(raw)
	log := filepath.Join(dir, "history.jsonl")
	db.Exec("update source_file set archive_bytes = -1 where path = ?", log)
	os.WriteFile(log, nil, 0o644)
	if err := runImport(db, filepath.Join(dir, "projects"), log, "", "", "acme", "test"); err != nil {
		t.Fatal(err)
	}
	addPrompt(t, dir, "nuevo")
	run()
	aside, _ := filepath.Glob(filepath.Join(dir, "raw", ".claude", "history.jsonl.replaced-*.gz"))
	if len(aside) != 1 {
		t.Fatalf("copies set aside %v, want 1", aside)
	}
	if got, _ := os.ReadFile(aside[0]); len(before) == 0 || !bytes.Equal(got, before) {
		t.Errorf("the copy set aside is not the old copy: %d bytes, was %d", len(got), len(before))
	}
}

// Advise trace-258-d: a copy of unknown length is rebuilt whole by the next copying import, even with nothing new in
// the file, so a line only the lost copy held (B here) is in the new one; the lines read before are not counted again.
func TestUnknownCopyRebuiltWhole(t *testing.T) {
	dir, db, run := setup(t)
	run()
	addPrompt(t, dir, "B")
	run()
	log := filepath.Join(dir, "history.jsonl")
	db.Exec("update source_file set archive_bytes = -1, bad_lines = 7 where path = ?", log)
	if err := runImport(db, filepath.Join(dir, "projects"), log, "", "", "acme", "test"); err != nil { // no copies: kept for later
		t.Fatal(err)
	}
	run() // the file did not change
	var z bytes.Buffer
	gzr, err := gzip.NewReader(bytes.NewReader(must(os.ReadFile(filepath.Join(dir, "raw", ".claude", "history.jsonl.gz")))))
	if err != nil {
		t.Fatal(err)
	}
	z.ReadFrom(gzr)
	for _, p := range []string{"sesión perdida", `"display":"B"`} {
		if !strings.Contains(z.String(), p) {
			t.Errorf("the rebuilt copy lacks %s:\n%s", p, z.String())
		}
	}
	if strings.Contains(z.String(), "otro proyecto") { // advise trace-258-e: the scope filter still applies
		t.Errorf("the rebuilt copy holds another project's prompt:\n%s", z.String())
	}
	if n := count(t, db, "select bad_lines from source_file where path = ?", log); n != 7 {
		t.Errorf("bad_lines %d after the rebuild, want 7: lines read before are not read again", n)
	}
	if n := count(t, db, "select count(*) from source_file where path = ? and archive_bytes > 0", log); n != 1 {
		t.Error("the copy's length is still unknown after the rebuild")
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

// Advise trace-258-d: a \\?\ path skips Win32 normalization, so it is kept as given.
func TestCleanPathKeepsExtendedPaths(t *testing.T) {
	keep := []string{`\\?\C:\x\.\history.jsonl`}
	if runtime.GOOS == "windows" { // the current drive's root: the mend leaves it too (review 7a427e67e28d9b57)
		keep = append(keep, "/work/./history.jsonl")
	}
	for _, p := range keep {
		if cleanPath(p) != p {
			t.Errorf("cleanPath(%q) = %q, want it as given", p, cleanPath(p))
		}
	}
}

// Advise trace-258-d: off Windows the kernel resolves ".." after following a link, so a path with ".." is kept as
// given: data/link/../history.jsonl is real/history.jsonl when link points to real/sub, not data/history.jsonl.
func TestDotDotThroughALinkReadsTheKernelsFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Win32 removes .. before following links")
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "real", "sub"), 0o755)
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	if err := os.Symlink(filepath.Join(dir, "real", "sub"), filepath.Join(dir, "data", "link")); err != nil {
		t.Fatal(err)
	}
	line := func(text string) []byte {
		return []byte(`{"display":"` + text + `","timestamp":1762768800000,"project":"/w/acme","sessionId":"` + text + `"}` + "\n")
	}
	os.WriteFile(filepath.Join(dir, "real", "history.jsonl"), line("kernel"), 0o644)
	os.WriteFile(filepath.Join(dir, "data", "history.jsonl"), line("lexical"), 0o644)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := filepath.Join(dir, "data", "link") + "/../history.jsonl"
	if err := runImport(db, "", p, "", "", "", "test"); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "select count(*) from event where text like '%kernel%'") != 1 || count(t, db, "select count(*) from event where text like '%lexical%'") != 0 {
		t.Error("the import read the lexical file, not the one the kernel opens")
	}
	// stored under the name the kernel gives it (task 262); a row an older build stored with the ".." is left by the mend
	if _, err := db.Exec("insert into source_file(host, path) values ('prompt-log', ?)", p); err != nil {
		t.Fatal(err)
	}
	reopen(t, db)
	if n := count(t, db, "select count(*) from source_file where path = ?", p); n != 1 {
		t.Error("the mend changed a path with .. in it")
	}
	if n := count(t, db, "select count(*) from source_file where path = ?", filepath.Join(dir, "real", "history.jsonl")); n != 1 {
		t.Error("the log is not stored under the kernel's name")
	}
}

// Review 01d27666b80272ce: the live prompt log is read alone; a set-aside copy beside it (someone put one there) is
// neither read nor copied unfiltered by a normal import.
func TestLiveLogReadAlone(t *testing.T) {
	dir, db, run := setup(t)
	os.WriteFile(filepath.Join(dir, "history.jsonl.replaced-20261201T000000.gz"), nil, 0o644)
	run()
	// a gzipped log outside restore is read alone too (review 9ba4e894c58f6d4d)
	gzdir := filepath.Join(dir, "gz")
	os.MkdirAll(gzdir, 0o755)
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Write([]byte(`{"display":"x","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"x"}` + "\n"))
	zw.Close()
	os.WriteFile(filepath.Join(gzdir, "history.jsonl.gz"), b.Bytes(), 0o644)
	os.WriteFile(filepath.Join(gzdir, "history.jsonl.replaced-20261201T000000.gz"), b.Bytes(), 0o644)
	for _, trigger := range []string{"import", "restore"} { // -trigger restore on a copying import is no restore (advise trace-258-f)
		if err := runImport(db, "", filepath.Join(gzdir, "history.jsonl.gz"), "", filepath.Join(dir, "raw2"), "acme", trigger); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, db, "select count(*) from source_file where path like '%replaced-%'"); n != 0 {
		t.Errorf("%d set-aside copies beside the live log were read", n)
	}
}

// Review 01d27666b80272ce: off Windows the copies set aside are looked for in the folder the kernel opens for a
// prompt log spelled with "..", not in the lexical one.
func TestPromptLogsBesideADotDotPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Win32 removes .. before following links")
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "real", "sub"), 0o755)
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	if err := os.Symlink(filepath.Join(dir, "real", "sub"), filepath.Join(dir, "data", "link")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "real", "history.jsonl.replaced-20261201T000000.gz"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "data", "history.jsonl.replaced-20261202T000000.gz"), nil, 0o644)
	prefix := filepath.Join(dir, "data", "link") + "/../"
	got, err := promptLogs(prefix + "history.jsonl.gz")
	want := []string{prefix + "history.jsonl.replaced-20261201T000000.gz", prefix + "history.jsonl.gz"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("promptLogs %v (%v), want %v", got, err, want)
	}
}

// Advise trace-258-f: with a scope, a prompt log keepLine cannot filter (not named history.jsonl) is not copied at all,
// even when its copy of unknown length would be rebuilt with nothing new in it.
func TestScopedGzipLogNotCopied(t *testing.T) {
	dir := t.TempDir()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Write([]byte(`{"display":"ajeno","timestamp":1762768800000,"project":"D:\\Work\\other","sessionId":"x"}` + "\n"))
	zw.Close()
	log := filepath.Join(dir, "history.jsonl.gz")
	os.WriteFile(log, b.Bytes(), 0o644)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw := filepath.Join(dir, "raw")
	if err := runImport(db, "", log, "", "", "acme", "import"); err != nil { // read without copies
		t.Fatal(err)
	}
	// a copy recorded, its length unknown; and stored as a transcript by an older import (review 1b1a1536e5d74b79)
	db.Exec("update source_file set archive_bytes = -1, archived_as = 'x', host = 'claude-code'")
	if err := runImport(db, "", log, "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	var found []string
	filepath.WalkDir(raw, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = append(found, p)
		}
		return nil
	})
	if len(found) != 0 {
		t.Errorf("an out-of-scope prompt log was copied: %v", found)
	}
}

// Advise trace-258-f: restore leaves out only the prompt log's own set-aside copies; a transcript's copy elsewhere
// with that name is still read.
func TestRestoreReadsATranscriptNamedLikeASetAsideLog(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "raw", "p")
	os.MkdirAll(proj, 0o755)
	os.MkdirAll(filepath.Join(dir, "raw", ".claude"), 0o755)
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Write([]byte(`{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"hola"}}` + "\n"))
	zw.Close()
	os.WriteFile(filepath.Join(proj, "history.jsonl.replaced-20261201T000000.gz"), b.Bytes(), 0o644)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := runImport(db, filepath.Join(dir, "raw"), filepath.Join(dir, "raw", ".claude", "history.jsonl.gz"), "", "", "", "restore"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where host = 'claude-code' and path like '%replaced-%'"); n != 1 {
		t.Errorf("the transcript's copy was read %d times as a transcript, want 1", n)
	}
}

// Advise trace-258-g: the prompt log under another name in the walked folder (here a hard link) is no transcript: no
// row is made for it and nothing of it is copied unfiltered, told by the identity of the handle the import opens.
func TestPromptLogAliasInTheWalkIsNoTranscript(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "p")
	os.MkdirAll(proj, 0o755)
	log := filepath.Join(dir, "prompts.jsonl")
	os.WriteFile(log, []byte(`{"display":"ajeno","timestamp":1762768800000,"project":"D:\\Work\\other","sessionId":"x"}`+"\n"), 0o644)
	if err := os.Link(log, filepath.Join(proj, "x.jsonl")); err != nil {
		t.Skip("no hard links here:", err)
	}
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := runImport(db, filepath.Join(dir, "projects"), log, "", filepath.Join(dir, "raw"), "", "import"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where host = 'claude-code'"); n != 0 {
		t.Errorf("the prompt log was read as a transcript too (%d rows)", n)
	}
}

// Review b3d260e994789d62: a set-aside copy beside a prompt log that sits inside the walked folder is read in no
// import as a transcript (only restore reads it, as a prompt log). Review trace-189c48083f8f-ffc35a5c412b: also when
// the log is given in other letter case (Windows and macOS find it all the same).
func TestSetAsideBesideALogInTheWalkIsNoTranscript(t *testing.T) {
	for _, name := range []string{"history.jsonl", "HISTORY.jsonl"} {
		t.Run(name, func(t *testing.T) { setAsideBesideALog(t, name) })
	}
}

func setAsideBesideALog(t *testing.T, logName string) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "acme")
	os.MkdirAll(proj, 0o755)
	os.WriteFile(filepath.Join(proj, "history.jsonl"), nil, 0o644)
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Write([]byte(`{"display":"ajeno","timestamp":1762768800000,"project":"D:\\Work\\other","sessionId":"x"}` + "\n"))
	zw.Close()
	os.WriteFile(filepath.Join(proj, "history.jsonl.replaced-20261201T000000.gz"), b.Bytes(), 0o644)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	log := filepath.Join(proj, logName)
	if err := runImport(db, filepath.Join(dir, "projects"), log, "", filepath.Join(dir, "raw"), "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where path like '%replaced-%'"); n != 0 {
		t.Errorf("the set-aside copy beside the log was read (%d rows)", n)
	}
}

// Review 9297eead7914ac79: the set-aside copies left out of the walk are named after the log given, not only
// history.jsonl: -history projects/acme/prompts.jsonl leaves out prompts.jsonl.replaced-<time>.gz.
func TestSetAsideOfACustomLogIsNoTranscript(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "acme")
	os.MkdirAll(proj, 0o755)
	log := filepath.Join(proj, "prompts.jsonl")
	os.WriteFile(log, nil, 0o644)
	os.WriteFile(filepath.Join(proj, "prompts.jsonl.replaced-20261201T000000.gz"), nil, 0o644)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := runImport(db, filepath.Join(dir, "projects"), log, "", filepath.Join(dir, "raw"), "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where path like '%replaced-%'"); n != 0 {
		t.Errorf("the custom log's set-aside copy was read (%d rows)", n)
	}
}

// Review 6dbb750226cd19ad, task 264: with a scope, a prompt log by another name is copied to its own place in raw/,
// .claude/prompt-logs, filtered like history.jsonl.
func TestScopedCustomLogCopiedFiltered(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "logs", "prompts.jsonl")
	os.MkdirAll(filepath.Dir(log), 0o755)
	os.WriteFile(log, []byte(`{"display":"propio","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"a"}`+"\n"+
		`{"display":"ajeno","timestamp":1762768900000,"project":"D:\\Work\\other","sessionId":"b"}`+"\n"), 0o644)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw := filepath.Join(dir, "raw")
	if err := runImport(db, "", log, "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from event where text like '%propio%'"); n != 1 {
		t.Errorf("the in-scope prompt was stored %d times, want 1", n)
	}
	copies, _ := filepath.Glob(filepath.Join(raw, ".claude", promptLogsDir, "*.gz"))
	if len(copies) != 1 {
		t.Fatalf("copies %v, want one", copies)
	}
	if copied := gunzipAll(t, copies[0]); !strings.Contains(copied, "propio") || strings.Contains(copied, "ajeno") {
		t.Errorf("want only the in-scope line in the copy, got %q", copied)
	}
}

// Review trace-189c48083f8f-d84c75ffaf0a: a store's Windows paths are told as set-aside prompt logs on any system,
// so a Windows store first opened elsewhere does not spend the one-time mend missing them.
func TestMendKnowsWindowsSetAsidePathsAnywhere(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := `C:\raw\.claude\history.jsonl.replaced-20261201T000000.gz`
	db.Exec("insert into source_file(host, path) values ('claude-code', ?)", p)
	reopen(t, db)
	if n := count(t, db, "select count(*) from source_file where path = ? and host = 'prompt-log'", p); n != 1 {
		t.Error("the Windows set-aside path was not made a prompt log")
	}
}

// Review 42e3537832aa928c, task 264: a file named history.jsonl that the walk reads as a transcript keeps a
// transcript's copy in its project's place, never the prompt log's.
func TestScopedHistoryNamedTranscriptKeptApart(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "acme")
	os.MkdirAll(proj, 0o755)
	os.WriteFile(filepath.Join(proj, "history.jsonl"), []byte(`{"display":"propio","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"a"}`+"\n"+
		`{"display":"ajeno","timestamp":1762768900000,"project":"D:\\Work\\other","sessionId":"b"}`+"\n"), 0o644)
	db, err := openDB(filepath.Join(dir, "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	raw := filepath.Join(dir, "raw")
	if err := runImport(db, filepath.Join(dir, "projects"), filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if copied := gunzipAll(t, filepath.Join(raw, "acme", "history.jsonl.gz")); !strings.Contains(copied, "propio") || strings.Contains(copied, "ajeno") {
		t.Errorf("the transcript's copy holds %q", copied)
	}
	if _, err := os.Stat(filepath.Join(raw, ".claude")); !os.IsNotExist(err) {
		t.Errorf("the transcript reached the prompt log's copy: %v", err)
	}
}

// Reviews b5dbc465f3911d05 and 87bc30a111665284: a \ in a Unix path (from a single /) is part of a name on any
// system, so a transcript under a folder named `project\.claude` is no set-aside prompt log, a Unix store first
// opened on Windows included.
func TestMendKeepsUnixBackslashNames(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	p := `/raw/project\.claude/history.jsonl.replaced-20261201T000000.gz`
	db.Exec("insert into source_file(host, path) values ('claude-code', ?)", p)
	reopen(t, db)
	if n := count(t, db, "select count(*) from source_file where path = ? and host = 'claude-code'", p); n != 1 {
		t.Error("a transcript under a folder with a \\ in its name was made a prompt log")
	}
}

// Reviews ca52f22f0394f577 and a0e2a5441b58f0a0: a relative Windows path (no /, a \) and one with mixed separators
// after its drive are told as set-aside prompt logs on any system.
func TestMendKnowsRelativeWindowsSetAsidePaths(t *testing.T) {
	for _, p := range []string{`raw\.claude\history.jsonl.replaced-20261201T000000.gz`,
		`C:/raw\.claude\history.jsonl.replaced-20261201T000000.gz`} {
		db, err := openDB(filepath.Join(t.TempDir(), "m.db"))
		if err != nil {
			t.Fatal(err)
		}
		db.Exec("insert into source_file(host, path) values ('claude-code', ?)", p)
		reopen(t, db)
		if n := count(t, db, "select count(*) from source_file where host = 'prompt-log'"); n != 1 {
			t.Errorf("%s was not made a prompt log", p)
		}
		db.Close()
	}
}
