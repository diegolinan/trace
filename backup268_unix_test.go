//go:build !windows

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Task 268, criterion 1: a link planted at an ssh destination (a folder on the way, the copy itself, the host folder,
// dangling or not) makes put, get, remove and the listing fail naming it (errLink); nothing outside the backup folder
// is written, read or removed. A host folder that is not there lists empty.
func TestSSHDestNeverGoesThroughALink(t *testing.T) {
	remote, _ := bkFake(t)
	outside := filepath.Join(remote, "outside")
	mmWrite(t, filepath.Join(outside, "x.gz"), "not the backup's")
	d := sshDest{"backup.invalid", "b/host"}
	if m, err := d.files(""); err != nil || len(m) != 0 {
		t.Fatalf("an absent host folder: %v, %v", m, err)
	}
	host := filepath.Join(remote, "b", "host")
	os.MkdirAll(filepath.Join(host, "raw"), 0o755)
	if err := os.Symlink(outside, filepath.Join(host, "raw", "p")); err != nil {
		t.Fatal(err)
	}
	if err := d.put("raw/p/x.gz", strings.NewReader("new"), 3); !errors.Is(err, errLink) {
		t.Errorf("put through a linked folder: %v", err)
	}
	var got bytes.Buffer
	if err := d.get("raw/p/x.gz", &got); !errors.Is(err, errLink) || got.Len() != 0 {
		t.Errorf("get through a linked folder: %v, read %q", err, got.String())
	}
	if err := d.remove([]string{"raw/p/x.gz"}); !errors.Is(err, errLink) {
		t.Errorf("remove through a linked folder: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "x.gz")); string(b) != "not the backup's" {
		t.Errorf("the file outside became %q", b)
	}
	// the copy itself a link, and a plain file with a second hard link: never read
	os.Remove(filepath.Join(host, "raw", "p"))
	os.MkdirAll(filepath.Join(host, "raw", "p"), 0o755)
	os.Symlink(filepath.Join(outside, "x.gz"), filepath.Join(host, "raw", "p", "l.gz"))
	os.Link(filepath.Join(outside, "x.gz"), filepath.Join(host, "raw", "p", "h.gz"))
	for _, rel := range []string{"raw/p/l.gz", "raw/p/h.gz"} {
		got.Reset()
		if err := d.get(rel, &got); !errors.Is(err, errLink) || got.Len() != 0 {
			t.Errorf("get %s: %v, read %q", rel, err, got.String())
		}
	}
	// the host folder a dangling link: errLink, not an empty listing (advise trace-251-p3)
	os.RemoveAll(host)
	os.Symlink(filepath.Join(remote, "gone"), host)
	if _, err := d.files(""); !errors.Is(err, errLink) {
		t.Errorf("a dangling host folder: %v", err)
	}
}

// Task 268, criterion 2: a destination path starting with - is a path, never an option, for every remote command.
func TestSSHDestPathStartingWithADash(t *testing.T) {
	remote, _ := bkFake(t)
	d := sshDest{"backup.invalid", "-copies/host"}
	if err := d.put("raw/p/x.gz", strings.NewReader("abc"), 3); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(remote, "-copies", "host", "raw", "p", "x.gz")); string(b) != "abc" {
		t.Errorf("put wrote %q", b)
	}
	if m, err := d.files(""); err != nil || m["raw/p/x.gz"] != 3 || len(m) != 1 {
		t.Errorf("listed %v, %v", m, err)
	}
	var got bytes.Buffer
	if err := d.get("raw/p/x.gz", &got); err != nil || got.String() != "abc" {
		t.Errorf("get: %q, %v", got.String(), err)
	}
	if err := d.remove([]string{"raw/p/x.gz"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(remote, "-copies", "host", "raw", "p", "x.gz")); !os.IsNotExist(err) {
		t.Errorf("not removed: %v", err)
	}
}

// Review 03217283d6f4355b: linkChk finds a linked folder on the way in every login shell an ssh host may run it in
// (zsh does not split a variable on IFS), and passes a path with none.
func TestLinkChkInEveryShell(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "b", "host", "raw"), 0o755)
	os.Symlink(t.TempDir(), filepath.Join(dir, "b", "host", "raw", "p"))
	os.MkdirAll(filepath.Join(dir, "b", "host", "raw", "q r"), 0o755)
	ran := 0
	for _, sh := range []string{"sh", "bash", "zsh"} {
		p, err := exec.LookPath(sh)
		if err != nil {
			continue
		}
		ran++
		for path, want := range map[string]int{"b/host/raw/p/x.gz": 3, "b/host/raw/q r/x*.gz": 0} {
			c := exec.Command(p, "-c", linkChk+"linkChk b/host "+shq(path))
			c.Dir = dir
			err := c.Run()
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			}
			if code != want {
				t.Errorf("%s, %s: exit %d (%v), want %d", sh, path, code, err, want)
			}
		}
	}
	if ran == 0 {
		t.Skip("no shell here")
	}
}

// Review e8422ab425310a62: a put cut between its ln and its rm leaves the copy a second name in the staging folder;
// that copy is still read (a restore right after works), while a second name anywhere else is refused.
func TestSSHGetTakesACopyWithAStagedName(t *testing.T) {
	remote, _ := bkFake(t)
	d := sshDest{"backup.invalid", "b/host"}
	if err := d.put("raw/p/x.gz", strings.NewReader("abc"), 3); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(remote, "b", "host")
	if err := os.Link(filepath.Join(host, "raw", "p", "x.gz"), filepath.Join(host, stagingDir, "0123456789abcdef.tmp")); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := d.get("raw/p/x.gz", &got); err != nil || got.String() != "abc" {
		t.Errorf("a copy with a staged second name: %q, %v", got.String(), err)
	}
	os.Link(filepath.Join(host, "raw", "p", "x.gz"), filepath.Join(remote, "elsewhere"))
	got.Reset()
	if err := d.get("raw/p/x.gz", &got); !errors.Is(err, errLink) || got.Len() != 0 {
		t.Errorf("a third name outside the staging folder: %v, read %q", err, got.String())
	}
	// a staged name with a newline counts once, not twice (review of 8f6323a31)
	os.Remove(filepath.Join(host, stagingDir, "0123456789abcdef.tmp"))
	os.Link(filepath.Join(host, "raw", "p", "x.gz"), filepath.Join(host, stagingDir, "a\nb.tmp"))
	got.Reset()
	if err := d.get("raw/p/x.gz", &got); !errors.Is(err, errLink) || got.Len() != 0 {
		t.Errorf("a staged name with a newline and one outside: %v, read %q", err, got.String())
	}
}
