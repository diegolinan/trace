package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// noneIn fails when folder holds anything: a write landed outside the raw folder.
func noneIn(t *testing.T, folder, what string) {
	t.Helper()
	if es, _ := os.ReadDir(folder); len(es) != 1 || es[0].Name() != "secret.txt" {
		names := []string{}
		for _, e := range es {
			names = append(names, e.Name())
		}
		t.Errorf("%s: written outside the raw folder: %v", what, names)
	}
	if b, _ := os.ReadFile(filepath.Join(folder, "secret.txt")); string(b) != "SECRET" {
		t.Errorf("%s: the outside file became %q", what, b)
	}
}

// outsideFolder is a folder outside the raw folder holding one file the tests must never touch.
func outsideFolder(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "outside")
	os.MkdirAll(out, 0o755)
	os.WriteFile(filepath.Join(out, "secret.txt"), []byte("SECRET"), 0o644)
	return out
}

// SPEC I8a (task 237, criterion 5): a folder under the raw folder swapped for a link to outside it after the check
// and before the write (the race task 227 left) takes no copy, temporary file or folder outside: the write fails.
func TestRawWriteSwapAfterTheCheck(t *testing.T) {
	for _, c := range []struct {
		name  string
		write func(raw *os.Root, rel string) error
	}{
		{"transcript copy", func(raw *os.Root, rel string) error {
			src := filepath.Join(t.TempDir(), "s1.jsonl")
			os.WriteFile(src, []byte("{\"a\":1}\n"), 0o644)
			_, err := archive(raw, rel, src, span{from: 0, end: 8}, 0, nil)
			return err
		}},
		{"tool result", func(raw *os.Root, rel string) error { return writeWholeIn(raw, rel, strings.NewReader("the result")) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			archiveDir, out := filepath.Join(t.TempDir(), "raw"), outsideFolder(t)
			os.MkdirAll(filepath.Join(archiveDir, "p"), 0o755)
			raw, err := openRaw(archiveDir)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			rel := filepath.Join("p", "s1.jsonl.gz")
			if err := linkBelow(archiveDir, filepath.Join(archiveDir, rel)); err != nil { // the check passes: p is a folder
				t.Fatal(err)
			}
			beforeRawWrite = func(string) { // then p becomes a link to outside
				os.Rename(filepath.Join(archiveDir, "p"), filepath.Join(archiveDir, "p.old"))
				folderLink(t, out, filepath.Join(archiveDir, "p"))
			}
			defer func() { beforeRawWrite = func(string) {} }()
			if err := c.write(raw, rel); err == nil {
				t.Error("written through a folder swapped for a link")
			}
			noneIn(t, out, c.name)
		})
	}
}

// SPEC I8a (task 237, criterion 1): a raw folder that does not exist yet is made, then written through.
func TestRawFolderMadeWhenMissing(t *testing.T) {
	projects, archiveDir := t.TempDir(), filepath.Join(t.TempDir(), "not", "yet")
	rel := filepath.Join("p", "s1", "tool-results", "a.txt")
	os.MkdirAll(filepath.Dir(filepath.Join(projects, rel)), 0o755)
	os.WriteFile(filepath.Join(projects, rel), []byte("output of a"), 0o644)
	if _, err := keepResults(projects, archiveDir, []string{rel}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(archiveDir, rel)); string(b) != "output of a" {
		t.Errorf("the copy holds %q", b)
	}
}

// SPEC I8a (task 237, criterion 3): a tool-results folder swapped for a link to a folder outside the projects folder
// is not read: none of its files reach the raw folder, and the other results are still kept.
func TestResultSourceFolderLinkedOutside(t *testing.T) {
	projects, archiveDir, out := t.TempDir(), t.TempDir(), outsideFolder(t)
	os.WriteFile(filepath.Join(out, "a.txt"), []byte("not a tool result"), 0o644)
	os.MkdirAll(filepath.Join(projects, "p", "s1"), 0o755)
	folderLink(t, out, filepath.Join(projects, "p", "s1", "tool-results"))
	good := filepath.Join("p", "s2", "tool-results", "b.txt")
	os.MkdirAll(filepath.Dir(filepath.Join(projects, good)), 0o755)
	os.WriteFile(filepath.Join(projects, good), []byte("output of b"), 0o644)
	a := filepath.Join("p", "s1", "tool-results", "a.txt")
	if _, err := keepResults(projects, archiveDir, []string{a, good}); err == nil {
		t.Error("a result read through a folder linked outside")
	}
	if _, err := os.Lstat(filepath.Join(archiveDir, a)); !os.IsNotExist(err) {
		t.Errorf("the outside file was copied: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(archiveDir, good)); string(b) != "output of b" {
		t.Errorf("the other result kept %q", b)
	}
}

// SPEC I8a (task 237, criterion 4): a hard link of the result's size where its copy goes is not taken for the copy: a
// fresh copy replaces the name, and the other file keeps its bytes.
func TestResultCopyNotSkippedForAHardLinkOfItsSize(t *testing.T) {
	projects, archiveDir := t.TempDir(), t.TempDir()
	rel := filepath.Join("p", "s1", "tool-results", "a.txt")
	for _, d := range []string{projects, archiveDir} {
		os.MkdirAll(filepath.Dir(filepath.Join(d, rel)), 0o755)
	}
	os.WriteFile(filepath.Join(projects, rel), []byte("the result"), 0o644)
	other := filepath.Join(t.TempDir(), "other.txt")
	os.WriteFile(other, []byte("other text"), 0o644) // the result's size
	if err := os.Link(other, filepath.Join(archiveDir, rel)); err != nil {
		t.Skip("no hard links across these folders:", err)
	}
	if _, err := keepResults(projects, archiveDir, []string{rel}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(archiveDir, rel)); string(b) != "the result" {
		t.Errorf("the copy holds %q", b)
	}
	if b, _ := os.ReadFile(other); string(b) != "other text" {
		t.Errorf("the other file became %q", b)
	}
}

// SPEC I8a (task 237): a result's copy already there whole is kept, not written again (tool results never change), and
// a place not under the raw folder is refused (mutation testing, task 237).
func TestResultCopyKeptAndPlaceBelowRaw(t *testing.T) {
	projects, archiveDir := t.TempDir(), t.TempDir()
	rel := filepath.Join("p", "s1", "tool-results", "a.txt")
	for _, d := range []string{projects, archiveDir} {
		os.MkdirAll(filepath.Dir(filepath.Join(d, rel)), 0o755)
	}
	os.WriteFile(filepath.Join(projects, rel), []byte("the result"), 0o644)
	os.WriteFile(filepath.Join(archiveDir, rel), []byte("kept as is"), 0o644) // the result's size
	if _, err := keepResults(projects, archiveDir, []string{rel}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(archiveDir, rel)); string(b) != "kept as is" {
		t.Errorf("a copy already there was written again: %q", b)
	}
	if _, err := rawRel(archiveDir, filepath.Join(filepath.Dir(archiveDir), "elsewhere.gz")); err == nil {
		t.Error("a place outside the raw folder was taken")
	}
}

// SPEC I8a (task 237, criterion 5): restore -from that meets a link where a copy goes stops before the store, so no
// store says the restore is done.
func TestRestoreStopsBeforeTheStore(t *testing.T) {
	dir := t.TempDir()
	from := filepath.Join(dir, "backup", "host")
	f := filepath.Join(from, "raw", "q", "s2.jsonl.gz")
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, []byte("a copy"), 0o644)
	var gz bytes.Buffer // a store copy restore would take, where it looks: else a wrong order passes too (review 1500e706)
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("a store"))
	zw.Close()
	os.MkdirAll(filepath.Join(from, "store"), 0o755)
	os.WriteFile(filepath.Join(from, "store", "trace-2026-12-27-1200.db.gz"), gz.Bytes(), 0o644)
	home := filepath.Join(dir, "home")
	raw, out := filepath.Join(home, "raw"), outsideFolder(t)
	os.MkdirAll(raw, 0o755)
	folderLink(t, out, filepath.Join(raw, "q"))
	db := filepath.Join(home, "trace.db")
	err := restoreFrom(opts{from: from, home: home, archive: raw, dbPath: db})
	if !errors.Is(err, errLink) {
		t.Errorf("%v, want the linked folder refused", err)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("a store was written: %v", err)
	}
	noneIn(t, out, "restore")
}

// Review 165f8474: a copy shorter than the length recorded is not cut (which would pad it with zeros) nor appended to;
// a transcript shorter now than the span read gives no copy; a tool result's copy is private (0600 on Unix).
func TestRawCopyShortAndPrivate(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "s1.jsonl")
	os.WriteFile(src, []byte("{\"a\":1}\n{\"b\":2}\n"), 0o644)
	dst := filepath.Join(dir, "raw", "s1.jsonl.gz")
	os.MkdirAll(filepath.Dir(dst), 0o755)
	os.WriteFile(dst, []byte("short"), 0o644)
	raw, rel := rawAt(t, dst)
	if _, err := archive(raw, rel, src, span{from: 8, end: 16}, 100, nil); err == nil {
		t.Error("appended to a copy shorter than recorded")
	}
	if b, _ := os.ReadFile(dst); string(b) != "short" {
		t.Errorf("the short copy became %q", b)
	}
	os.Remove(dst)
	if _, err := archive(raw, rel, src, span{from: 8, end: 16}, 10, nil); err == nil {
		t.Error("a copy recorded but gone was started anew")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) { // no empty copy a backup would take (review 5306b95d)
		t.Errorf("a copy recorded but gone was made: %v", err)
	}
	if _, err := archive(raw, rel, src, span{from: 8, end: 40}, 0, nil); err == nil {
		t.Error("a span past the transcript's end was taken as copied")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) { // a new copy that failed is gone, not left empty (review 1500e706)
		t.Errorf("after a failed first copy: %v", err)
	}
	var first bytes.Buffer // a copy an older TRACE made 0644, appended to: private once written to (reviews a4ea0c18, c2163d9c)
	zw := gzip.NewWriter(&first)
	zw.Write([]byte("{\"a\":1}\n"))
	zw.Close()
	os.WriteFile(dst, first.Bytes(), 0o644)
	if err := writeWholeIn(raw, "r.txt", strings.NewReader("result")); err != nil {
		t.Fatal(err)
	}
	if _, err := archive(raw, rel, src, span{from: 8, end: 16}, int64(first.Len()), nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(filepath.Dir(dst), "r.txt"), dst} { // a tool result's and a transcript's (review a6380951)
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
			t.Errorf("%s: mode %v, want 0600", p, st.Mode().Perm())
		}
	}
}

// Review a6380951: a raw folder that cannot be opened is one error of the import, not a crash.
func TestImportRawFolderNotAFolder(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "p", "s1", "tool-results"), 0o755)
	os.WriteFile(filepath.Join(projects, "p", "s1", "tool-results", "r.txt"), []byte("result"), 0o644)
	archive := filepath.Join(dir, "raw")
	os.WriteFile(archive, []byte("a file"), 0o644)
	im := &importer{archiveDir: archive}
	_, errs := im.importClaude(projects, filepath.Join(dir, "history.jsonl"), archive, "")
	if len(errs) == 0 {
		t.Error("a raw folder that is a file gave no error")
	}
}

// Review 7bf21e67: a link in the raw folder is never sent, so its target never leaves; since advise trace-250-r7 the
// listing fails naming it, as for a hard link, rather than dropping it from the copy unnoticed.
func TestBackupRefusesALinkInRaw(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	os.MkdirAll(raw, 0o755)
	os.WriteFile(filepath.Join(raw, "s1.jsonl.gz"), []byte("a copy"), 0o600)
	secret := filepath.Join(dir, "private.txt")
	os.WriteFile(secret, []byte("never sent"), 0o600)
	if err := os.Symlink(secret, filepath.Join(raw, "s2.jsonl.gz")); err != nil {
		t.Skip("no file symlinks here:", err)
	}
	m, err := listFiles(raw, "raw")
	if !errors.Is(err, errLink) || !strings.Contains(err.Error(), "s2.jsonl.gz") {
		t.Errorf("listing a link in raw: %v, want it refused by name", err)
	}
	if _, ok := m["raw/s2.jsonl.gz"]; ok {
		t.Errorf("listed the link: %v", m)
	}
}

// Advise trace-250-r7: a raw file sent before and unchanged since is still opened as it would be sent, so a hard
// link made to it later fails the backup instead of passing on its old stamp.
func TestBackupUnchangedRawFileGainsAHardLink(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	os.MkdirAll(raw, 0o755)
	os.WriteFile(filepath.Join(raw, "s1.jsonl.gz"), []byte("a copy"), 0o600)
	to := t.TempDir()
	sent := map[string]sentStamp{}
	list, _ := listFiles(raw, "raw")
	if _, err := sendChanged(folderDest{to, "h"}, list, sent); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(raw, "s1.jsonl.gz"), filepath.Join(dir, "other")); err != nil {
		t.Skip("no hard links here:", err)
	}
	list, _ = listFiles(raw, "raw")
	if _, err := sendChanged(folderDest{to, "h"}, list, sent); !errors.Is(err, errLink) {
		t.Errorf("an unchanged raw file with a new hard link: %v, want it refused", err)
	}
}

// Review f2ebcce7: a raw folder that is itself a link, on purpose, is backed up through it; a folder below it swapped
// for a link out of it after the listing is not opened as a root, so nothing outside is sent.
func TestBackupRawFolderLinkAndSwapBelow(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real-raw")
	os.MkdirAll(filepath.Join(real, "p"), 0o755)
	os.WriteFile(filepath.Join(real, "p", "s1.jsonl.gz"), []byte("a copy"), 0o600)
	raw := filepath.Join(dir, "raw")
	folderLink(t, real, raw)
	m, err := listFiles(raw, "raw")
	if err != nil {
		t.Fatal(err)
	}
	f, ok := m["raw/p/s1.jsonl.gz"]
	if !ok || len(m) != 1 {
		t.Fatalf("listed %v, want the copy through the linked raw folder", m)
	}
	out := outsideFolder(t)
	os.WriteFile(filepath.Join(out, "s1.jsonl.gz"), []byte("never sent"), 0o600)
	os.Rename(filepath.Join(real, "p"), filepath.Join(real, "p-moved"))
	folderLink(t, out, filepath.Join(real, "p"))
	to := filepath.Join(dir, "backup")
	os.MkdirAll(to, 0o755)
	if _, err := sendFile(folderDest{dir: to}, "raw/p/s1.jsonl.gz", f.path); err == nil {
		t.Error("a folder swapped for a link out of the raw folder was read")
	}
	if b, _ := os.ReadFile(filepath.Join(to, "raw", "p", "s1.jsonl.gz")); len(b) != 0 {
		t.Errorf("sent %q", b)
	}
}

// Review d2161504: with no raw folder (-archive ""), backup lists nothing (never the filesystem's root) and a
// store-only restore opens no raw folder.
func TestNoRawFolderBackupAndRestore(t *testing.T) {
	if m, err := listFiles("", "raw"); err != nil || len(m) != 0 {
		t.Errorf("listed %d files, %v; want none", len(m), err)
	}
	if err := restoreRaw(folderDest{dir: t.TempDir()}, nil, ""); err != nil {
		t.Errorf("a store-only restore: %v", err)
	}
}

// Review 8746cfae: with -archive ".", the listed paths have no folder before them; a copy is still sent.
func TestBackupRawFolderIsTheCurrentOne(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "p"), 0o755)
	os.WriteFile(filepath.Join(dir, "p", "s.jsonl.gz"), []byte("a copy"), 0o600)
	t.Chdir(dir)
	m, err := listFiles(".", "raw")
	if err != nil {
		t.Fatal(err)
	}
	f, ok := m["raw/p/s.jsonl.gz"]
	if !ok {
		t.Fatalf("listed %v", m)
	}
	to := t.TempDir()
	if _, err := sendFile(folderDest{dir: to}, "raw/p/s.jsonl.gz", f.path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(to, "raw", "p", "s.jsonl.gz")); string(b) != "a copy" {
		t.Errorf("sent %q", b)
	}
}

// Publish review of v0.3.124 (fifth pass): a backup_also folder holding the raw folder does not list the raw files a
// second time, so they go only by raw/, opened with its checks (a hard link there refused before any byte is sent).
func TestBackupAlsoLeavesTheRawFolderOut(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	raw := filepath.Join(home, "raw")
	os.MkdirAll(filepath.Join(raw, "p"), 0o755)
	os.WriteFile(filepath.Join(raw, "p", "s"), []byte("a copy"), 0o600)
	os.WriteFile(filepath.Join(home, "notes.md"), []byte("mine"), 0o600)
	cfg.BackupAlso = []string{home}
	list, err := mirrorList(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := list["raw/p/s"]; !ok {
		t.Errorf("raw/p/s not listed: %v", list)
	}
	if _, ok := list["also/0/notes.md"]; !ok {
		t.Errorf("also/0/notes.md not listed: %v", list)
	}
	if _, ok := list["also/0/raw/p/s"]; ok {
		t.Error("the raw file is listed again under backup_also, where its checks do not apply")
	}
}
