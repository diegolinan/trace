package main

import (
	"compress/gzip"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Task 173: a raw copy is never written through a link where it goes, new or appended to: that file's import fails
// and the file the link names keeps its bytes.
func TestCopyNeverWrittenThroughALink(t *testing.T) {
	for _, c := range []struct {
		name string
		s    span
		size int64
	}{{"new copy", span{from: 0, end: 8}, 0}, {"appended", span{from: 8, end: 16}, 20}} {
		dir := t.TempDir()
		victim := filepath.Join(dir, "victim.txt")
		os.WriteFile(victim, []byte("keep these bytes"), 0o644)
		dst := filepath.Join(dir, "raw", "s1.jsonl.gz")
		os.MkdirAll(filepath.Dir(dst), 0o755)
		if err := os.Symlink(victim, dst); err != nil {
			t.Skip("no file symlinks here:", err)
		}
		src := filepath.Join(dir, "s1.jsonl")
		os.WriteFile(src, []byte("{\"a\":1}\n{\"b\":2}\n"), 0o644)
		raw, rel := rawAt(t, dst)
		if _, err := archive(raw, rel, src, c.s, c.size, func(l []byte) []byte { return l }); !errors.Is(err, errLink) {
			t.Errorf("%s: %v, want a link refused", c.name, err)
		}
		if b, _ := os.ReadFile(victim); string(b) != "keep these bytes" {
			t.Errorf("%s: written through the link: %q", c.name, b)
		}
	}
}

// Task 173: a link to a folder where a copy goes (on Windows a junction, which needs no administrator) is refused as
// a link, not opened.
func TestCopyWhereAFolderLinkIsRefused(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "folder")
	os.MkdirAll(folder, 0o755)
	dst := filepath.Join(dir, "s1.jsonl.gz")
	folderLink(t, folder, dst)
	src := filepath.Join(dir, "s1.jsonl")
	os.WriteFile(src, []byte("{\"a\":1}\n"), 0o644)
	raw, rel := rawAt(t, dst)
	if _, err := archive(raw, rel, src, span{from: 0, end: 8}, 0, func(l []byte) []byte { return l }); !errors.Is(err, errLink) {
		t.Errorf("%v, want a link refused", err)
	}
	if es, _ := os.ReadDir(folder); len(es) != 0 {
		t.Errorf("written into the linked folder: %v", es)
	}
}

// Task 173: a tool result's copy goes through a temporary file; a link or anything else left at that name is never
// written through, and the copy is still made.
func TestResultCopyTmpNeverWrittenThroughALink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	os.WriteFile(victim, []byte("keep these bytes"), 0o644)
	dst := filepath.Join(dir, "r1.txt")
	if err := os.Symlink(victim, dst+".tmp"); err != nil {
		folder := filepath.Join(dir, "folder")
		os.MkdirAll(folder, 0o755)
		folderLink(t, folder, dst+".tmp")
		victim = ""
	}
	raw, rel := rawAt(t, dst)
	if err := writeWholeIn(raw, rel, strings.NewReader("the result")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "the result" {
		t.Errorf("the copy holds %q", b)
	}
	if victim != "" {
		if b, _ := os.ReadFile(victim); string(b) != "keep these bytes" {
			t.Errorf("written through the link: %q", b)
		}
	} else if es, _ := os.ReadDir(filepath.Join(dir, "folder")); len(es) != 0 {
		t.Errorf("written into the linked folder: %v", es)
	}
}

// A copy opened past the link check appends its span only, not the file to its end (mutation testing, task 173).
func TestCopyAppendsItsSpanOnly(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "s1.jsonl")
	os.WriteFile(src, []byte("{\"a\":1}\n{\"b\":2}\n{\"c\":3}\n"), 0o644)
	dst := filepath.Join(dir, "raw", "s1.jsonl.gz")
	raw, rel := rawAt(t, dst)
	if _, err := archive(raw, rel, src, span{from: 8, end: 16}, 0, nil); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(zr); string(b) != "{\"b\":2}\n" {
		t.Errorf("the copy holds %q, want the second line only", b)
	}
}

// folderLink makes link name folder: a junction on Windows, a symlink elsewhere.
func folderLink(t *testing.T, folder, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, folder).CombinedOutput(); err != nil {
			t.Fatalf("junction: %v %s", err, out)
		}
		return
	}
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
}
