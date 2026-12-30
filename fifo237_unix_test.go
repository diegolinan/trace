//go:build !windows

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// SPEC I8a (task 237, criterion 2; task 234): a FIFO where a copy goes, or as a tool result, is refused at once,
// with or without a reader: an import never waits on it.
func TestFIFONeverWaitedOn(t *testing.T) {
	for _, reader := range []bool{false, true} {
		dir := t.TempDir()
		fifo := filepath.Join(dir, "s1.jsonl.gz")
		if err := unix.Mkfifo(fifo, 0o644); err != nil {
			t.Skip("no FIFOs here:", err)
		}
		if reader {
			fd, err := unix.Open(fifo, unix.O_RDONLY|unix.O_NONBLOCK, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(fd)
		}
		raw, rel := rawAt(t, fifo)
		for name, open := range map[string]func() error{
			"copy":   func() error { f, err := openLeaf(raw, rel, os.O_WRONLY|os.O_CREATE); closeIf(f); return err },
			"source": func() error { f, err := openLeaf(raw, rel, os.O_RDONLY); closeIf(f); return err },
		} {
			done := make(chan error, 1)
			go func() { done <- open() }()
			select {
			case err := <-done:
				if err == nil {
					t.Errorf("reader %v, %s: a FIFO was opened as a file", reader, name)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("reader %v, %s: waited on a FIFO", reader, name)
			}
		}
	}
}

func closeIf(f *os.File) {
	if f != nil {
		f.Close()
	}
}

// Review 165f8474: a folder swapped for a FIFO where a copy goes is refused at once, not waited on.
func TestFIFOFolderNeverWaitedOn(t *testing.T) {
	dir := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(dir, "p"), 0o644); err != nil {
		t.Skip("no FIFOs here:", err)
	}
	raw, _ := rawAt(t, filepath.Join(dir, "x"))
	done := make(chan error, 1)
	go func() { f, err := openLeaf(raw, filepath.Join("p", "a.txt"), os.O_RDONLY); closeIf(f); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO opened as a folder")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waited on a FIFO folder")
	}
}

// Review 8ea862b8: the ssh listing names a FIFO where raw/ goes, as it names a link, so a restore does not end with
// no copies.
func TestSSHListingNamesAFIFO(t *testing.T) {
	remote, _ := bkFake(t)
	hostDir := filepath.Join(remote, "b", "host")
	os.MkdirAll(hostDir, 0o755)
	if err := unix.Mkfifo(filepath.Join(hostDir, "raw"), 0o644); err != nil {
		t.Skip("no FIFOs here:", err)
	}
	if _, err := (sshDest{"backup.invalid", "b/host"}).files(""); !errors.Is(err, errLink) {
		t.Errorf("%v, want the FIFO named", err)
	}
}

// Task 251: the ssh listing frames names with NUL, so a name holding a newline (one whose second line reads as wc's
// total line too, codex-review after 97ad1d428) or one GNU wc would quote is listed as it is, none lost.
func TestSSHListingKeepsEveryName(t *testing.T) {
	remote, _ := bkFake(t)
	raw := filepath.Join(remote, "b", "host", "raw")
	os.MkdirAll(raw, 0o755)
	names := []string{"report", "report\nfinal", "report\n0 total", "it's a\tname", "back\\slash"}
	for i, name := range names {
		if err := os.WriteFile(filepath.Join(raw, name), []byte(strings.Repeat("x", i+1)), 0o600); err != nil {
			t.Skip("no such names here:", err)
		}
	}
	got, err := (sshDest{"backup.invalid", "b/host"}).files("")
	if err != nil || len(got) != len(names) {
		t.Fatalf("listed %v, %v", got, err)
	}
	for i, name := range names {
		if got["raw/"+name] != int64(i+1) {
			t.Errorf("%q: listed %d bytes, want %d", name, got["raw/"+name], i+1)
		}
	}
}

// Task 251, criterion 2: raw/report\n123 is backed up over ssh and restored.
func TestSSHBackupAndRestoreANewlineName(t *testing.T) {
	bkFake(t)
	_, home := bkHome(t, "backup.invalid:copies", "")
	name := filepath.Join(home, "raw", "report\n123")
	if err := os.WriteFile(name, []byte("kept"), 0o600); err != nil {
		t.Skip("no newline in names here:", err)
	}
	bkBackup(t, home)
	fresh := filepath.Join(t.TempDir(), "h")
	if out, err := icRun(t, false, "", "restore", "-home", fresh, "-from", "backup.invalid:copies/"+backupHost()); err != nil {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(filepath.Join(fresh, "raw", "report\n123")); string(b) != "kept" {
		t.Errorf("restored %q, %v", b, err)
	}
}

// Review 8 of task 250 (codex-review after 7d8d73987): backup_to through a link and .. names the folder the system
// reaches, for writing, listing and the recorded place alike; a second run finds what the first sent.
func TestBackupToThroughALinkAndDotDot(t *testing.T) {
	bkNoSSH(t)
	top := t.TempDir()
	for _, d := range []string{"ext/project", "ext/copies", "copies"} {
		if err := os.MkdirAll(filepath.Join(top, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(top, "ext", "project"), filepath.Join(top, "link")); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(top, "link") + "/../copies"
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	if _, err := os.Stat(filepath.Join(top, "ext", "copies", backupHost(), "raw", "p", "s")); err != nil {
		t.Errorf("the copy is not where the system reaches: %v", err)
	}
	bkBackup(t, home)
	real, _ := filepath.EvalSymlinks(filepath.Join(top, "ext", "copies")) // the temp folder may itself sit behind a link (macOS /var)
	if st := bkState(t, home); st.SentBytes != 0 || st.FilesTo != real+"/"+backupHost() {
		t.Errorf("second run: %+v", st)
	}
}

// Codex review after a06f31f61: restore -from <link>/../copies/<host> reads the host folder the system reaches, as
// backup wrote it, not the one a lexical clean names.
func TestRestoreFromThroughALinkAndDotDot(t *testing.T) {
	top := t.TempDir()
	for _, d := range []string{"ext/project", "ext/copies/h", "copies/h"} {
		if err := os.MkdirAll(filepath.Join(top, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(top, "ext", "project"), filepath.Join(top, "link")); err != nil {
		t.Fatal(err)
	}
	d, err := openDestAt(splitFrom(filepath.Join(top, "link") + "/../copies/h/"))
	real, _ := filepath.EvalSymlinks(filepath.Join(top, "ext", "copies"))
	if f, ok := d.(folderDest); err != nil || !ok || f.dir != real || f.sub != "h" {
		t.Errorf("restore reads %+v (%v), want %s/h", d, err, real)
	}
}

// Codex review after 9240bebd9: install saves the folder it tested, so <link>/../copies is saved as the folder the
// system reaches, not the one a lexical clean names.
func TestInstallSavesTheTestedBackupFolder(t *testing.T) {
	top := t.TempDir()
	for _, d := range []string{"ext/project", "ext/copies", "copies"} {
		if err := os.MkdirAll(filepath.Join(top, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(top, "ext", "project"), filepath.Join(top, "link")); err != nil {
		t.Fatal(err)
	}
	got, err := checkedDest(filepath.Join(top, "link") + "/../copies")
	real, _ := filepath.EvalSymlinks(filepath.Join(top, "ext", "copies"))
	if err != nil || got != real {
		t.Errorf("saved %q (%v), want the tested %q", got, err, real)
	}
}

// Publish review of v0.3.124: a FIFO in a backup_also folder, or a link to one, is not listed, so a backup never
// opens it and waits for a writer.
func TestBackupAlsoSkipsAFIFO(t *testing.T) {
	src := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(src, "pipe"), 0o600); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(src, "pipe"), filepath.Join(src, "link")); err != nil {
		t.Fatal(err) // the link to a FIFO is half of what this checks (codex-review after 1ee0c06cd)
	}
	os.WriteFile(filepath.Join(src, "notes"), []byte("x"), 0o600)
	list, err := listFiles(src, "also/0")
	if _, pipe := list["also/0/pipe"]; err != nil || pipe || len(list) != 1 {
		t.Errorf("listed %v (%v), want only notes", list, err)
	}
}

// Codex review after e64c1cfe5: a backup_also file swapped for a FIFO after listing is refused at once when it is
// opened to be sent, never waited on.
func TestOpenSentRefusesAFIFOAtOnce(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() {
		f, err := openSent("also/0/pipe", fifo)
		if err == nil {
			f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO was opened to be sent")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("openSent waited on a FIFO")
	}
}

// Codex review after 5da48eec4: a listing that fails (a dangling link in backup_also) still marks what it listed as
// unsent, so backup -check names the new raw file that run never sent.
func TestBackupListingFailureMarksUnsent(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	if err := os.Symlink(filepath.Join(also, "gone"), filepath.Join(also, "dangling")); err != nil {
		t.Fatal(err)
	}
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_also": [`+string(q)+`]`)
	mmWrite(t, filepath.Join(home, "raw", "p", "new"), "abc")
	if _, err := icRun(t, false, "", "backup", "-home", home); err == nil {
		t.Fatal("a backup with a dangling link in backup_also succeeded")
	}
	if s, ok := bkState(t, home).Files["raw/p/new"]; !ok || s.Size != -1 {
		t.Errorf("the new raw file after the failed listing: %v %v, want it marked unsent", s, ok)
	}
}

// Publish review of v0.3.124 (third pass): a source folder named through a link and .. lists the folder the system
// reaches, and each listed path is that folder's, so what is opened is what was listed.
func TestListFilesThroughALinkAndDotDot(t *testing.T) {
	top := t.TempDir()
	os.MkdirAll(filepath.Join(top, "ext", "project"), 0o755)
	os.WriteFile(filepath.Join(top, "ext", "copies", "f"), nil, 0o600)
	os.MkdirAll(filepath.Join(top, "ext", "copies"), 0o755)
	os.WriteFile(filepath.Join(top, "ext", "copies", "f"), []byte("reached"), 0o600)
	os.MkdirAll(filepath.Join(top, "copies"), 0o755)
	os.WriteFile(filepath.Join(top, "copies", "f"), []byte("lexical"), 0o600)
	if err := os.Symlink(filepath.Join(top, "ext", "project"), filepath.Join(top, "link")); err != nil {
		t.Fatal(err)
	}
	list, err := listFiles(filepath.Join(top, "link")+"/../copies", "also/0")
	f, ok := list["also/0/f"]
	if err != nil || !ok {
		t.Fatalf("listed %v (%v)", list, err)
	}
	if got, _ := os.ReadFile(f.path); string(got) != "reached" {
		t.Errorf("the listed path %s holds %q, want the folder the system reaches", f.path, got)
	}
}

// Codex review after 186128b63: on Unix config.json is held open while a run lives, so its inode is not freed for
// another file to take and be mistaken for it when config.json is replaced mid-run.
func TestConfigHeldOpenDuringARun(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome; releaseConfigIdentity() })
	activeHome = home
	mmWrite(t, filepath.Join(home, "config.json"), `{"user": "Ana"}`)
	if err := takeConfigIdentity(); err != nil {
		t.Fatal(err)
	}
	if heldConfig == nil {
		t.Fatal("config.json is not held open during the run")
	}
	held, _ := heldConfig.Stat()
	if !os.SameFile(held, sentConfig) {
		t.Error("the held file is not the one the run's identity names")
	}
	releaseConfigIdentity()
	if heldConfig != nil || sentConfig != nil {
		t.Error("the run's hold on config.json was not released")
	}
}
