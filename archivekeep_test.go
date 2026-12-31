package main

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// SPEC I7a: a raw copy whose length the store does not know (recorded 0, as the archive_bytes backfill leaves a copy
// that was missing then, on a drive not plugged in) is set aside whole when a later read appends: neither cut nor
// appended to, so its history stays and a killed append cannot damage it; a new copy takes the new lines. A copy
// never recorded is set aside too (task 265).
func TestCopyOfUnknownLengthKeepsItsHistory(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "s1.jsonl")
	if err := os.WriteFile(src, []byte("{\"a\":1}\n{\"b\":2}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "raw", "s1.jsonl.gz")
	keep := func(l []byte) []byte { return l }
	raw, rel := rawAt(t, dst)
	if _, err := archive(raw, rel, src, span{from: 0, end: 8}, 0, keep); err != nil { // the first line, archived long ago
		t.Fatal(err)
	}
	if _, err := archive(raw, rel, src, span{from: 8, end: 16}, -1, keep); err != nil { // the next read, its length unknown
		t.Fatal(err)
	}
	if got := gunzipAll(t, dst); got != "{\"b\":2}\n" {
		t.Errorf("the new copy holds %q, want the new line", got)
	}
	olds, _ := filepath.Glob(filepath.Join(dir, "raw", "s1.jsonl.replaced-*.gz"))
	if len(olds) != 1 || gunzipAll(t, olds[0]) != "{\"a\":1}\n" {
		t.Fatalf("the copy of unknown length was not set aside whole: %v", olds)
	}
	// a copy never recorded (archiving turned on later, or another row's) is set aside too, the new copy only the new
	// line (task 265)
	if err := os.WriteFile(dst, []byte("half a gzip member"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := archive(raw, rel, src, span{from: 8, end: 16}, 0, keep); err != nil {
		t.Fatal(err)
	}
	if got := gunzipAll(t, dst); got != "{\"b\":2}\n" {
		t.Errorf("a copy of known length 0 holds %q, want only the new line", got)
	}
}

// SPEC I7a, through an import: the backfill left a recorded copy at 0 bytes (it was missing then); when the copy is
// back and the transcript grows, the next import keeps the copy whole beside the new one, which holds the whole file
// (advise trace-258-d: a line only the lost copy held is in neither otherwise).
func TestImportKeepsACopyTheBackfillFoundMissing(t *testing.T) {
	f := newMutFix(t)
	f.write(t, "k1.jsonl", mutLine(mutUser("k1", 0, "uno")))
	f.importAll(t)
	if _, err := f.db.Exec("update source_file set archive_bytes = 0"); err != nil { // as the backfill left it
		t.Fatal(err)
	}
	mutAppend(t, f.path("k1.jsonl"), mutLine(mutUser("k2", 1, "dos")))
	f.importAll(t)
	olds := f.replaced("k1.jsonl")
	if len(olds) != 1 || mutGunzip(t, olds[0]) != mutLine(mutUser("k1", 0, "uno")) {
		t.Fatalf("the copy's history was not kept: %v", olds)
	}
	if got, want := mutGunzip(t, f.raw("k1.jsonl")), mutLine(mutUser("k1", 0, "uno"))+mutLine(mutUser("k2", 1, "dos")); got != want {
		t.Errorf("new raw copy:\n%s\nwant\n%s", got, want)
	}
	if got := count(t, f.db, "select archive_bytes from source_file where path = ?", f.path("k1.jsonl")); int64(got) != mutSize(t, f.raw("k1.jsonl")) {
		t.Errorf("archive_bytes %d after the import, want the new copy's size", got)
	}
}

// SPEC I7, I7a: two copies set aside in the same second keep both (a rename would replace the first), and restore
// still reads the second one as a transcript's copy.
func TestSetAsideTwiceInOneSecondKeepsBoth(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "s1.jsonl.gz")
	raw, rel := rawAt(t, dst)
	for _, b := range []string{"first", "second"} { // gzip copies: a remnant that does not open goes elsewhere (task 265)
		var z bytes.Buffer
		zw := gzip.NewWriter(&z)
		zw.Write([]byte(b))
		zw.Close()
		if err := os.WriteFile(dst, z.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := keepReplaced(raw, rel); err != nil {
			t.Fatal(err)
		}
	}
	olds, _ := filepath.Glob(filepath.Join(dir, "s1.jsonl.replaced-*.gz"))
	kept := map[string]bool{}
	for _, o := range olds {
		kept[gunzipAll(t, o)] = true
		if !rawCopy.MatchString(filepath.Base(o)) {
			t.Errorf("%s is not read back as a raw copy", filepath.Base(o))
		}
	}
	if !kept["first"] || !kept["second"] {
		t.Errorf("copies set aside: %v (%d files), want both", kept, len(olds))
	}
}

// SPEC I7a, I8: a folder where a raw copy goes is never moved aside; the import fails instead.
func TestFolderWhereACopyGoesIsNotMoved(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "s1.jsonl.gz")
	if err := os.MkdirAll(filepath.Join(dst, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := keepReplaced(rawAt(t, dst)); err == nil {
		t.Error("a folder was taken for a raw copy")
	}
	if _, err := os.Stat(filepath.Join(dst, "inside")); err != nil {
		t.Errorf("the folder was moved: %v", err)
	}
}

// SPEC I7a, I8: a link where a raw copy goes, even a broken one, is never followed: the copy is not written through
// it to another place.
func TestLinkWhereACopyGoesIsNotFollowed(t *testing.T) {
	dir := t.TempDir()
	dst, target := filepath.Join(dir, "s1.jsonl.gz"), filepath.Join(dir, "elsewhere.gz")
	if err := os.Symlink(target, dst); err != nil {
		t.Skip("no symlinks here:", err)
	}
	src := filepath.Join(dir, "s1.jsonl")
	if err := os.WriteFile(src, []byte("{\"a\":1}\n{\"b\":2}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, rel := rawAt(t, dst)
	if _, err := archive(raw, rel, src, span{from: 8, end: 16}, -1, func(l []byte) []byte { return l }); err == nil {
		t.Error("a broken link was taken for a raw copy")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("the copy was written through the link: %v", err)
	}
}
