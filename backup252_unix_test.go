//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Codex review 5d7e89b5: -archive given as <link>/.. is the link's target's parent for the system, not the folder the
// name shows; the check against config.json and the restore use one folder, resolved once, so raw/config.json is
// refused there.
func TestRestoreArchiveThroughALinkUp(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	mmWrite(t, filepath.Join(from, "raw", "config.json"), `{"backup_to": "elsewhere"}`)
	fresh := filepath.Join(t.TempDir(), "h")
	os.MkdirAll(filepath.Join(fresh, "child"), 0o755)
	work := t.TempDir()
	if err := os.Symlink(filepath.Join(fresh, "child"), filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(work, "link") + "/.."
	if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh, "-archive", archive); err == nil || !strings.Contains(err.Error(), "config.json") {
		t.Errorf("archive %s: %v", archive, err)
	}
	if _, err := os.Stat(filepath.Join(fresh, "config.json")); err == nil {
		t.Error("the backup's config.json was restored into the home")
	}
}

// Codex review ac82462c: -db given as <link>/../trace.db lands where the system puts it, inside the backup's host
// folder here: refused before anything is written.
func TestRestoreStoreThroughALinkUpIntoTheBackup(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	os.MkdirAll(filepath.Join(from, "child"), 0o755)
	work := t.TempDir()
	if err := os.Symlink(filepath.Join(from, "child"), filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(work, "link") + "/../trace.db"
	h := filepath.Join(t.TempDir(), "h") // -archive: another store's restore asks for it (SPEC I8b)
	if _, err := icRun(t, false, "", "restore", "-from", from, "-home", h, "-db", db, "-archive", filepath.Join(h, "raw")); err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Errorf("-db %s: %v", db, err)
	}
	if _, err := os.Stat(filepath.Join(from, "trace.db")); err == nil {
		t.Error("the store was restored into the backup")
	}
}

// Codex review ac82462c: -archive <link>/../new, new not made yet, is <link's target's parent>/new for the system: the
// raw copies go there, where the system puts them, not to <link's folder>/new.
func TestRestoreArchiveMissingBelowALinkUp(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	private := t.TempDir()
	os.MkdirAll(filepath.Join(private, "child"), 0o755)
	work := t.TempDir()
	if err := os.Symlink(filepath.Join(private, "child"), filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(work, "link") + "/../new"
	if _, err := icRun(t, false, "", "restore", "-from", from, "-home", filepath.Join(t.TempDir(), "h"), "-archive", archive); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(private, "new", "p", "s")); err != nil {
		t.Errorf("raw copies not where the system puts %s: %v", archive, err)
	}
	if _, err := os.Stat(filepath.Join(work, "new")); err == nil {
		t.Errorf("raw copies went to %s", filepath.Join(work, "new"))
	}
}

// Codex review 2ea5fc15: a .. right after a folder not there yet has no folder to climb from; resolving would drop
// both, so -db and -archive with one are refused instead of restoring elsewhere than the path says.
func TestRestoreRefusesDotDotAfterAMissingFolder(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	work := t.TempDir()
	for _, args := range [][]string{
		{"-db", work + "/missing/../trace.db"},
		{"-archive", work + "/missing/../raw"},
	} {
		if _, err := icRun(t, false, "", append([]string{"restore", "-from", from, "-home", filepath.Join(t.TempDir(), "h")}, args...)...); err == nil || !strings.Contains(err.Error(), "..") {
			t.Errorf("%v: %v", args, err)
		}
		if _, err := os.Stat(filepath.Join(work, "trace.db")); err == nil {
			t.Fatalf("%v: restored at %s", args, filepath.Join(work, "trace.db"))
		}
	}
}
