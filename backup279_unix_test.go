//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lnLog is where xdevRemote's ln writes each call's arguments.
var lnLog string

// xdevRemote makes the fake ssh's remote see raw/mnt as another file system: df names it apart, and ln into or out of
// it fails, as across two disks.
func xdevRemote(t *testing.T) (remote string) {
	t.Helper()
	remote, _ = bkFake(t)
	find := func(name string) string { // on the suite's own PATH: bkFake leaves only the fake ssh on PATH
		for _, dir := range filepath.SplitList(bkPath) {
			if p := filepath.Join(dir, name); exists(p) {
				return p
			}
		}
		t.Skip("no " + name + " here")
		return ""
	}
	ln, df := find("ln"), find("df")
	shim := t.TempDir()
	lnLog = filepath.Join(shim, "ln.log")
	mmWrite(t, filepath.Join(shim, "ln"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+lnLog+"'\ncase \"$*\" in *raw/mnt*) echo 'ln: cross-device link' >&2; exit 1;; esac\nexec "+ln+" \"$@\"\n")
	mmWrite(t, filepath.Join(shim, "df"), "#!/bin/sh\ncase \"$*\" in *raw/mnt*) printf 'Filesystem\\n/dev/a 1 1 1 1%% /\\n/dev/b 1 1 1 1%% /mnt\\n'; exit 0;; esac\nexec "+df+" \"$@\"\n")
	os.Chmod(filepath.Join(shim, "ln"), 0o755)
	os.Chmod(filepath.Join(shim, "df"), 0o755)
	t.Setenv("FAKE_SSH_PATH", shim+string(os.PathListSeparator)+os.Getenv("FAKE_SSH_PATH"))
	return remote
}

// Task 279, criterion 1: a copy whose folder is on another file system than the staging folder is sent, new and
// replaced, and nothing of TRACE's is left beside it.
func TestSSHPutAcrossFileSystems(t *testing.T) {
	remote := xdevRemote(t)
	d := sshDest{"backup.invalid", "b/host"}
	for _, body := range []string{"first", "second, longer"} {
		if err := d.put("raw/mnt/x.gz", strings.NewReader(body), int64(len(body))); err != nil {
			t.Fatalf("put %q: %v", body, err)
		}
		if b, _ := os.ReadFile(filepath.Join(remote, "b", "host", "raw", "mnt", "x.gz")); string(b) != body {
			t.Errorf("the copy holds %q, want %q", b, body)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(remote, "b", "host", "raw", "mnt"))
	if len(entries) != 1 {
		t.Errorf("left beside the copy: %v", entries)
	}
	// the copy on the staging folder's file system still goes through .staging: its ln names both (review
	// 16cc9c8d5da84236), and nothing of the copy's goes beside it
	os.Remove(lnLog)
	if err := d.put("raw/p/y.gz", strings.NewReader("y"), 1); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(lnLog)
	if !strings.Contains(string(calls), "/.staging/") || !strings.Contains(string(calls), "raw/p/y.gz") {
		t.Errorf("the same-file-system put did not go through .staging: ln calls %q", calls)
	}
}

// Task 279, criterion 2: a file of the user's with the very name TRACE picks for its temporary beside the copy is
// neither written over nor removed; the put fails instead.
func TestSSHPutNeverTakesAUsersFile(t *testing.T) {
	remote := xdevRemote(t)
	old := randomName
	t.Cleanup(func() { randomName = old })
	randomName = func() string { return "0123456789abcdef" }
	mine := filepath.Join(remote, "b", "host", "raw", "mnt", ".trace-0123456789abcdef.tmp")
	mmWrite(t, mine, "the user's")
	d := sshDest{"backup.invalid", "b/host"}
	if err := d.put("raw/mnt/x.gz", strings.NewReader("abc"), 3); err == nil {
		t.Error("put took the user's file as its temporary")
	}
	if b, err := os.ReadFile(mine); string(b) != "the user's" {
		t.Errorf("the user's file holds %q (%v)", b, err)
	}
	// a size that does not match removes only the temporary it made
	randomName = old
	if err := d.put("raw/mnt/y.gz", strings.NewReader("ab"), 3); err == nil {
		t.Error("a short put succeeded")
	}
	entries, _ := os.ReadDir(filepath.Dir(mine))
	if len(entries) != 1 {
		t.Errorf("after a failed put: %v", entries)
	}
}
