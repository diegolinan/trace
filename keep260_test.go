package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// Task 260: an import does not open again a tool result whose copy it already made whole; it copies, as before, a new
// one, one whose size changed, one whose copy failed or is gone, and every one into another raw folder.

type keepEnv struct {
	t                 *testing.T
	projects, archive string
	im                *importer
	checked           []string
}

func newKeepEnv(t *testing.T, files map[string]string) *keepEnv {
	dir := t.TempDir()
	db, err := openDB(filepath.Join(dir, "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e := &keepEnv{t: t, projects: filepath.Join(dir, "projects"), archive: filepath.Join(dir, "raw"), im: &importer{db: db}}
	for name, text := range files {
		e.write(name, text)
	}
	old := resultChecked
	resultChecked = func(rel string) { e.checked = append(e.checked, filepath.Base(rel)) }
	t.Cleanup(func() { resultChecked = old })
	return e
}

func (e *keepEnv) rel(name string) string { return filepath.Join("p", "s1", "tool-results", name) }

func (e *keepEnv) write(name, text string) {
	p := filepath.Join(e.projects, e.rel(name))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// run imports into archive and returns the results it opened, sorted, and its errors.
func (e *keepEnv) run(archive string) ([]string, []string) {
	e.checked = nil
	e.im.archiveDir = archive
	_, errs := e.im.importClaude(e.projects, filepath.Join(e.projects, "history.jsonl"), archive, "")
	e.im.closeRaw()
	slices.Sort(e.checked)
	return e.checked, errs
}

func (e *keepEnv) want(archive, name, text string) {
	if b, err := os.ReadFile(filepath.Join(archive, e.rel(name))); err != nil || string(b) != text {
		e.t.Errorf("copy of %s = %q (%v), want %q", name, b, err, text)
	}
}

func TestKeptResultNotOpenedAgain(t *testing.T) {
	e := newKeepEnv(t, map[string]string{"a.txt": "output a", "b.txt": "output of b", "empty.txt": ""})
	if got, errs := e.run(e.archive); len(got) != 3 || len(errs) != 0 {
		t.Fatalf("first import opened %v, errors %v; want all three", got, errs)
	}
	if got, errs := e.run(e.archive); len(got) != 0 || len(errs) != 0 {
		t.Errorf("second import opened %v, errors %v; want none", got, errs)
	}
	e.want(e.archive, "a.txt", "output a")
	e.want(e.archive, "empty.txt", "")
}

func TestNewAndResizedResultsCopied(t *testing.T) {
	e := newKeepEnv(t, map[string]string{"a.txt": "output a", "b.txt": "output of b"})
	e.run(e.archive)
	e.write("a.txt", "output a, longer")
	e.write("c.txt", "output c")
	if got, _ := e.run(e.archive); !slices.Equal(got, []string{"a.txt", "c.txt"}) {
		t.Errorf("opened %v, want the resized and the new one", got)
	}
	e.want(e.archive, "a.txt", "output a, longer")
	e.want(e.archive, "c.txt", "output c")
}

func TestFailedResultCopyTriedAgain(t *testing.T) {
	e := newKeepEnv(t, map[string]string{"a.txt": "output a", "b.txt": "output of b"})
	block := filepath.Join(e.archive, e.rel("b.txt"))
	os.MkdirAll(filepath.Join(block, "x"), 0o755) // a folder where b's copy goes: its copy fails
	if _, errs := e.run(e.archive); len(errs) == 0 {
		t.Fatal("a folder in the copy's place gave no error")
	}
	os.RemoveAll(block)
	if got, errs := e.run(e.archive); !slices.Equal(got, []string{"b.txt"}) || len(errs) != 0 {
		t.Errorf("opened %v, errors %v; want b again", got, errs)
	}
	e.want(e.archive, "b.txt", "output of b")
}

func TestLostOrCutCopyMadeAgain(t *testing.T) {
	e := newKeepEnv(t, map[string]string{"a.txt": "output a", "b.txt": "output of b", "c.txt": "output c"})
	e.run(e.archive)
	os.Remove(filepath.Join(e.archive, e.rel("a.txt")))
	os.WriteFile(filepath.Join(e.archive, e.rel("b.txt")), []byte("out"), 0o600)
	if got, _ := e.run(e.archive); !slices.Equal(got, []string{"a.txt", "b.txt"}) {
		t.Errorf("opened %v, want the deleted and the cut copy", got)
	}
	e.want(e.archive, "a.txt", "output a")
	e.want(e.archive, "b.txt", "output of b")
}

func TestOtherRawFolderGetsEveryResult(t *testing.T) {
	e := newKeepEnv(t, map[string]string{"a.txt": "output a", "b.txt": "output of b"})
	e.run(e.archive)
	other := filepath.Join(t.TempDir(), "raw2")
	os.MkdirAll(filepath.Dir(filepath.Join(other, e.rel("a.txt"))), 0o755)
	// a file of a's size there: the memory of the first raw folder does not vouch for it, so a is opened and checked
	// as before (which takes a plain file of its size for its copy)
	os.WriteFile(filepath.Join(other, e.rel("a.txt")), []byte("8 bytes!"), 0o600)
	if got, _ := e.run(other); len(got) != 2 {
		t.Errorf("opened %v in another raw folder, want both", got)
	}
	e.want(other, "b.txt", "output of b")
}

// A hard link swapped in over a copy already checked, at its size: on Unix the listing shows its link count, so the
// result is opened and the copy made again; on Windows it is the limit SPEC I8a names (#186): the import leaves it
// and the backup refuses it, naming it.
func TestHardLinkSwappedInAfterTheCopy(t *testing.T) {
	e := newKeepEnv(t, map[string]string{"a.txt": "output a"})
	e.run(e.archive)
	copyPath := filepath.Join(e.archive, e.rel("a.txt"))
	other := filepath.Join(t.TempDir(), "other.txt")
	os.WriteFile(other, []byte("other 8b"), 0o600)
	os.Remove(copyPath)
	if err := os.Link(other, copyPath); err != nil {
		t.Skip("no hard links across these folders:", err)
	}
	got, _ := e.run(e.archive)
	if runtime.GOOS != "windows" {
		if !slices.Equal(got, []string{"a.txt"}) {
			t.Errorf("opened %v, want a", got)
		}
		e.want(e.archive, "a.txt", "output a")
		return
	}
	if len(got) != 0 {
		t.Errorf("opened %v", got)
	}
	to := t.TempDir()
	if _, err := sendFile(folderDest{dir: to}, "raw/a.txt", copyPath); !errors.Is(err, errLink) {
		t.Errorf("backup of the hard link: %v, want it refused", err)
	}
}

// Publish review trace-34dff85ff619-25e4434f1aa6: on Unix a copy its owner cannot read is not vouched for by the
// listing: the result is opened and the copy made again, as before.
func TestUnreadableCopyMadeAgain(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("no owner-read bit to take off, or root reads it anyway (review 715c9e58bb78e295)")
	}
	e := newKeepEnv(t, map[string]string{"a.txt": "output a"})
	e.run(e.archive)
	copyPath := filepath.Join(e.archive, e.rel("a.txt"))
	if err := os.Chmod(copyPath, 0o200); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.run(e.archive); !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("opened %v, want a", got)
	}
	if st, err := os.Stat(copyPath); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("copy after the import: %v, %v; want it made again, 0600", st, err)
	}
	e.want(e.archive, "a.txt", "output a")
}

// Codex review 45ab584ca901e595: a raw folder swapped, after the import, for a link to another folder of the raw root
// holding a file of the result's name and size is not taken on its listing: the result is opened and the link named.
func TestRawFolderLinkedAfterTheCopyNotTrusted(t *testing.T) {
	e := newKeepEnv(t, map[string]string{"a.txt": "output a"})
	e.run(e.archive)
	folder := filepath.Dir(filepath.Join(e.archive, e.rel("a.txt")))
	elsewhere := filepath.Join(e.archive, "elsewhere")
	os.MkdirAll(elsewhere, 0o755)
	os.WriteFile(filepath.Join(elsewhere, "a.txt"), []byte("other 8b"), 0o600)
	os.RemoveAll(folder)
	if err := os.Symlink(elsewhere, folder); err != nil {
		t.Skip("no folder symlinks here:", err)
	}
	got, errs := e.run(e.archive)
	if !slices.Equal(got, []string{"a.txt"}) || len(errs) == 0 {
		t.Errorf("opened %v, errors %v; want a opened and the link refused", got, errs)
	}
}

// Codex review 45ab584ca901e595: a memory that cannot be read is an error of the import, which opens every result as
// before and goes on.
func TestUnreadableMemoryOpensEveryResult(t *testing.T) {
	e := newKeepEnv(t, map[string]string{"a.txt": "output a", "b.txt": "output of b"})
	e.run(e.archive)
	if _, err := e.im.db.Exec("drop table kept_result"); err != nil {
		t.Fatal(err)
	}
	got, errs := e.run(e.archive)
	if len(got) != 2 || len(errs) != 2 { // the memory's read and its write (Codex review 65e0a133a1ec7336)
		t.Errorf("opened %v, errors %v; want both opened, and the read and the write of the memory failed", got, errs)
	}
}
