package main

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Task 265 (review trace-189c48083f8f-c70935a08715, finding 2): a prompt log rewritten empty and imported with copying
// off, then appended to and imported with it on, sets its old raw copy aside before starting the new one: the old
// prompt is not lost.
func TestPromptLogRewrittenWithCopyingOffKeepsItsCopy(t *testing.T) {
	f := newMutFix(t)
	noon := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC).UnixMilli()
	line := func(text string, at int64) string { // a prompt log's line is known by its time and session
		return mutLine(mutObj{"display": text, "timestamp": noon + at, "project": `D:\Work\acme`, "sessionId": "s9"})
	}
	os.WriteFile(f.history(), []byte(line("the old prompt", 0)), 0o644)
	f.importAll(t)
	os.WriteFile(f.history(), nil, 0o644)
	f.importTo(t, "")
	mutAppend(t, f.history(), line("the new prompt", 60000))
	f.importAll(t)
	copyAt := filepath.Join(f.dir, "raw", ".claude", "history.jsonl.gz")
	olds, _ := filepath.Glob(filepath.Join(f.dir, "raw", ".claude", "history.jsonl.replaced-*.gz"))
	if len(olds) != 1 || !strings.Contains(mutGunzip(t, olds[0]), "the old prompt") {
		t.Fatalf("the old copy was not set aside: %v", olds)
	}
	if got := mutGunzip(t, copyAt); !strings.Contains(got, "the new prompt") || strings.Contains(got, "the old prompt") {
		t.Errorf("the new copy holds %q", got)
	}
	db2, err := openDB(filepath.Join(f.dir, "restored.db")) // trace restore reads both prompts back
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	if err := runImport(db2, filepath.Join(f.dir, "raw"), copyAt, "", "", "", "restore"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"the old prompt", "the new prompt"} {
		if n := count(t, db2, "select count(*) from event where text = ?", p); n != 1 {
			t.Errorf("restore holds %q %d times, want 1", p, n)
		}
	}
}

// Task 265: a copy started from nothing (a new row, or one that never copied) never writes over a copy already at
// its place: that copy is set aside whole, from byte 0 or not.
func TestNewCopyNeverWritesOverAnother(t *testing.T) {
	for _, s := range []span{{from: 0, end: 8}, {from: 8, end: 16}} {
		dir := t.TempDir()
		src := filepath.Join(dir, "s1.jsonl")
		os.WriteFile(src, []byte("{\"a\":1}\n{\"b\":2}\n"), 0o644)
		other := filepath.Join(dir, "o.jsonl")
		os.WriteFile(other, []byte("{\"o\":1}\n"), 0o644)
		dst := filepath.Join(dir, "raw", "s1.jsonl.gz")
		raw, rel := rawAt(t, dst)
		keep := func(l []byte) []byte { return l }
		if _, err := archive(raw, rel, other, span{from: 0, end: 8}, 0, keep); err != nil { // another row's copy
			t.Fatal(err)
		}
		if _, err := archive(raw, rel, src, s, 0, keep); err != nil {
			t.Fatal(err)
		}
		if want := "{\"a\":1}\n{\"b\":2}\n"[s.from:s.end]; gunzipAll(t, dst) != want {
			t.Errorf("span %v: the new copy holds %q, want %q", s, gunzipAll(t, dst), want)
		}
		olds, _ := filepath.Glob(filepath.Join(dir, "raw", "s1.jsonl.replaced-*.gz"))
		if len(olds) != 1 || gunzipAll(t, olds[0]) != "{\"o\":1}\n" {
			t.Errorf("span %v: the other copy was not set aside whole: %v", s, olds)
		}
	}
}

// Branch review e58efd171dfc9e60 (advise trace-265): what lies where a new copy starts is kept, bytes intact; a remnant
// whose gzip header does not open is kept as .invalid-<time>, which restore does not read, so restore still succeeds
// and finds the new line; a member cut short keeps its .replaced name, which restore reads to its cut.
func TestRemnantWhereACopyStartsIsKeptOutOfRestore(t *testing.T) {
	var cut bytes.Buffer
	zw := gzip.NewWriter(&cut)
	zw.Write([]byte(mutLine(mutUser("k0", 0, "cero"))))
	zw.Close()
	for _, c := range []struct {
		name, aside string
		bytes       []byte
	}{
		{"junk", ".invalid-*", []byte("half a gzip member")},
		{"optional header cut", ".invalid-*", []byte{0x1f, 0x8b, 8, 8, 0, 0, 0, 0, 0, 0xff, 'a', 'b'}},
		{"member cut short", ".replaced-*.gz", cut.Bytes()[:cut.Len()-6]},
		{"checksum damaged", ".invalid-*", append(append([]byte{}, cut.Bytes()[:cut.Len()-8]...), 0, 0, 0, 0, 0, 0, 0, 0)},
	} {
		f := newMutFix(t)
		os.MkdirAll(filepath.Dir(f.raw("k1.jsonl")), 0o755)
		os.WriteFile(f.raw("k1.jsonl"), c.bytes, 0o644)
		f.write(t, "k1.jsonl", mutLine(mutUser("k1", 1, "uno")))
		f.importAll(t)
		olds, _ := filepath.Glob(strings.TrimSuffix(f.raw("k1.jsonl"), ".gz") + c.aside)
		if len(olds) != 1 {
			t.Fatalf("%s: kept as %v, want one %s", c.name, olds, c.aside)
		}
		if b, _ := os.ReadFile(olds[0]); !bytes.Equal(b, c.bytes) {
			t.Errorf("%s: the remnant's bytes changed", c.name)
		}
		db2, err := openDB(filepath.Join(f.dir, "restored.db"))
		if err != nil {
			t.Fatal(err)
		}
		raw := filepath.Join(f.dir, "raw")
		if err := runImport(db2, raw, filepath.Join(raw, ".claude", "history.jsonl.gz"), "", "", "", "restore"); err != nil {
			t.Errorf("%s: restore failed: %v", c.name, err)
		} else if n := count(t, db2, "select count(*) from event where text like '%uno%'"); n != 1 {
			t.Errorf("%s: restore holds the new line %d times", c.name, n)
		}
		db2.Close()
	}
}

// Publish review trace-3278edddfb60-8d037a1d46f3: a store an import before task 265 left at offset 0 with the copy's
// length still known (a rewrite recorded with copies off) keeps that copy too: read from byte 0 again, a copy that
// holds lines is set aside, not started over; an empty one (a rewrite caught mid-line) still is (TestRewriteCaught...).
func TestStoreLeftAtZeroBeforeTheFixKeepsItsCopy(t *testing.T) {
	f := newMutFix(t)
	noon := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC).UnixMilli()
	line := func(text string, at int64) string {
		return mutLine(mutObj{"display": text, "timestamp": noon + at, "project": `D:\Work\acme`, "sessionId": "s9"})
	}
	os.WriteFile(f.history(), []byte(line("the old prompt", 0)), 0o644)
	f.importAll(t)
	copyAt := filepath.Join(f.dir, "raw", ".claude", "history.jsonl.gz")
	os.WriteFile(f.history(), nil, 0o644)
	f.importTo(t, "")
	res, err := f.db.Exec("update source_file set archive_bytes = ? where path = ?", mutSize(t, copyAt), f.history())
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 { // as the code before task 265 left it: the length kept, not -1
		t.Fatalf("%d rows set back to a known length, want 1", n)
	}
	mutAppend(t, f.history(), line("the new prompt", 60000))
	f.importAll(t)
	olds, _ := filepath.Glob(filepath.Join(f.dir, "raw", ".claude", "history.jsonl.replaced-*.gz"))
	if len(olds) != 1 || !strings.Contains(mutGunzip(t, olds[0]), "the old prompt") {
		t.Fatalf("the old copy was not set aside: %v", olds)
	}
	if got := mutGunzip(t, copyAt); !strings.Contains(got, "the new prompt") || strings.Contains(got, "the old prompt") {
		t.Errorf("the new copy holds %q", got)
	}
}
