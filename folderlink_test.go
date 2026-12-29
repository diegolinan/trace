package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 227: a folder under the raw root that is a link (a junction on Windows) is never written through: the copies
// that would go there fail, naming the folder, and nothing lands outside the archive; a sibling session's copies are
// still made, and a raw root linked elsewhere on purpose keeps working.
func TestCopyBelowALinkedFolderIsRefused(t *testing.T) {
	for _, c := range []struct {
		name, linked  string // linked: the folder under raw/ made a link, "" for raw/ itself
		refused, kept []string
	}{
		{"session folder", filepath.Join(proj, "s1"),
			[]string{filepath.Join(proj, "s1", "subagents", "agent-x1.jsonl.gz"), filepath.Join(proj, "s1", "tool-results", "r.txt")},
			[]string{filepath.Join(proj, "s1.jsonl.gz"), filepath.Join(proj, "s2", "tool-results", "r.txt")}},
		{"project folder", proj,
			[]string{filepath.Join(proj, "s1.jsonl.gz"), filepath.Join(proj, "s1", "subagents", "agent-x1.jsonl.gz"), filepath.Join(proj, "s1", "tool-results", "r.txt"), filepath.Join(proj, "s2", "tool-results", "r.txt")},
			[]string{filepath.Join(".claude", "history.jsonl.gz")}},
		{"raw root", "", nil,
			[]string{filepath.Join(proj, "s1.jsonl.gz"), filepath.Join(proj, "s1", "subagents", "agent-x1.jsonl.gz"), filepath.Join(proj, "s1", "tool-results", "r.txt"), filepath.Join(proj, "s2", "tool-results", "r.txt")}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, db, _ := setup(t)
			for _, s := range []string{"s1", "s2"} {
				r := filepath.Join(dir, "projects", proj, s, "tool-results", "r.txt")
				os.MkdirAll(filepath.Dir(r), 0o755)
				os.WriteFile(r, []byte("output of "+s), 0o644)
			}
			raw, outside := filepath.Join(dir, "raw"), filepath.Join(dir, "outside")
			os.MkdirAll(outside, 0o755)
			linked := filepath.Join(raw, c.linked)
			os.MkdirAll(filepath.Dir(linked), 0o755)
			folderLink(t, outside, linked)
			err := runImport(db, filepath.Join(dir, "projects"), filepath.Join(dir, "history.jsonl"), filepath.Join(dir, "codex"), raw, "acme", "test")
			if c.refused == nil {
				if err != nil {
					t.Fatalf("a linked raw root: %v", err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), linked) || !strings.Contains(err.Error(), errLink.Error()) {
					t.Errorf("%v, want the linked folder %s refused", err, linked)
				} else if want := fmt.Sprintf("%d file(s) failed", len(c.refused)); !strings.Contains(err.Error(), want) {
					t.Errorf("%v, want %q: one failure per copy", err, want)
				}
				if es, _ := os.ReadDir(outside); len(es) != 0 {
					t.Errorf("written outside the archive: %v", es)
				}
			}
			for _, rel := range c.kept {
				if _, err := os.Stat(filepath.Join(raw, rel)); err != nil {
					t.Errorf("%s not kept: %v", rel, err)
				}
			}
		})
	}
}

// Task 227 (Codex review): a link of the result's size where its copy goes is not taken for the copy; the copy is made.
func TestResultCopyNotSkippedForALinkOfItsSize(t *testing.T) {
	dir := t.TempDir()
	src, other, dst := filepath.Join(dir, "r.txt"), filepath.Join(dir, "other.txt"), filepath.Join(dir, "raw", "r.txt")
	os.WriteFile(src, []byte("the result"), 0o644)
	os.WriteFile(other, []byte("other text"), 0o644)
	os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := os.Symlink(other, dst); err != nil {
		t.Skip("no file symlinks here:", err)
	}
	srcRoot, rel := rawAt(t, src)
	raw, _ := rawAt(t, dst)
	if _, err := keepResult(srcRoot, raw, rel); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(dst); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("still a link: %v", err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "the result" {
		t.Errorf("the copy holds %q", b)
	}
	if b, _ := os.ReadFile(other); string(b) != "other text" {
		t.Errorf("written through the link: %q", b)
	}
}

// Task 227 (Codex review): a tool result that is a link to another file is refused, not copied, and the next
// result is still kept.
func TestResultSourceLinkRefused(t *testing.T) {
	projects, archive := t.TempDir(), t.TempDir()
	private := filepath.Join(t.TempDir(), "private.txt")
	os.WriteFile(private, []byte("not a tool result"), 0o644)
	a, b := filepath.Join("p", "s1", "tool-results", "a.txt"), filepath.Join("p", "s1", "tool-results", "b.txt")
	os.MkdirAll(filepath.Join(projects, "p", "s1", "tool-results"), 0o755)
	if err := os.Symlink(private, filepath.Join(projects, a)); err != nil {
		t.Skip("no file symlinks here:", err)
	}
	os.WriteFile(filepath.Join(projects, b), []byte("output of b"), 0o644)
	if _, err := keepResults(projects, archive, []string{a, b}); !errors.Is(err, errLink) {
		t.Errorf("%v, want the linked result refused", err)
	}
	if _, err := os.Lstat(filepath.Join(archive, a)); !os.IsNotExist(err) {
		t.Errorf("the link's target was copied: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(archive, b)); string(got) != "output of b" {
		t.Errorf("the next result kept %q", got)
	}
}

// Task 227 (Codex advice): restore -from writes a raw copy through a temporary file of a new name, so a link left at
// the old dst.part name is never written through, and refuses a linked folder under the raw root.
func TestRestoreRawNeverWritesThroughALink(t *testing.T) {
	t.Run("old part name", func(t *testing.T) {
		dir := t.TempDir()
		victim := filepath.Join(dir, "victim.txt")
		os.WriteFile(victim, []byte("keep these bytes"), 0o644)
		dst := filepath.Join(dir, "raw", "p", "s1.jsonl.gz")
		os.MkdirAll(filepath.Dir(dst), 0o755)
		if err := os.Symlink(victim, dst+".part"); err != nil {
			t.Skip("no file symlinks here:", err)
		}
		if err := writeVia(dst, bytes.NewReader([]byte("the copy"))); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(victim); string(b) != "keep these bytes" {
			t.Errorf("written through the link: %q", b)
		}
		if b, _ := os.ReadFile(dst); string(b) != "the copy" {
			t.Errorf("the copy holds %q", b)
		}
	})
	t.Run("linked folder", func(t *testing.T) {
		dir := t.TempDir()
		from := filepath.Join(dir, "backup", "host")
		for _, rel := range []string{"p/s1.jsonl.gz", "q/s2.jsonl.gz"} {
			f := filepath.Join(from, "raw", filepath.FromSlash(rel))
			os.MkdirAll(filepath.Dir(f), 0o755)
			os.WriteFile(f, []byte("a copy"), 0o644)
		}
		home := filepath.Join(dir, "home")
		raw, outside := filepath.Join(home, "raw"), filepath.Join(dir, "outside")
		os.MkdirAll(raw, 0o755)
		os.MkdirAll(outside, 0o755)
		folderLink(t, outside, filepath.Join(raw, "q"))
		err := restoreFrom(opts{from: from, home: home, archive: raw, dbPath: filepath.Join(home, "trace.db")})
		if !errors.Is(err, errLink) {
			t.Errorf("%v, want the linked folder refused", err)
		}
		if es, _ := os.ReadDir(outside); len(es) != 0 {
			t.Errorf("written outside the archive: %v", es)
		}
	})
}
