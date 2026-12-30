package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Task 250, criterion 1: a link where a copy goes at a folder destination is refused, named, and never written through.
func TestBackupDestLinkAtTheCopy(t *testing.T) {
	to := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim.txt")
	os.WriteFile(victim, []byte("keep these bytes"), 0o644)
	dst := filepath.Join(to, "host", "raw", "s.jsonl.gz")
	os.MkdirAll(filepath.Dir(dst), 0o755)
	if err := os.Symlink(victim, dst); err != nil {
		t.Skip("no file symlinks here:", err)
	}
	err := folderDest{to, "host"}.put("raw/s.jsonl.gz", strings.NewReader("a copy"), 6)
	if !errors.Is(err, errLink) || !strings.Contains(err.Error(), "s.jsonl.gz") {
		t.Errorf("%v, want the link refused and named", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep these bytes" {
		t.Errorf("written through the link: %q", b)
	}
}

// Task 250, criterion 1: a folder at the destination (raw/, or the staging folder) swapped for a link out of it is not
// followed out: nothing lands outside.
func TestBackupDestFolderLinkedOut(t *testing.T) {
	for _, folder := range []string{"raw", stagingDir} {
		to, out := t.TempDir(), outsideFolder(t)
		os.MkdirAll(filepath.Join(to, "host"), 0o755)
		folderLink(t, out, filepath.Join(to, "host", folder))
		if err := (folderDest{to, "host"}).put("raw/s.jsonl.gz", strings.NewReader("a copy"), 6); err == nil {
			t.Errorf("%s linked out: the copy was written", folder)
		}
		if es, _ := os.ReadDir(out); len(es) != 1 { // outsideFolder holds secret.txt only
			t.Errorf("%s linked out: %d files outside", folder, len(es))
		}
	}
}

// failingReader gives n bytes, then an error: a transfer cut halfway.
type failingReader struct{ n int }

func (r *failingReader) Read(p []byte) (int, error) {
	if r.n == 0 {
		return 0, errors.New("cut")
	}
	k := min(len(p), r.n)
	for i := range k {
		p[i] = 'x'
	}
	r.n -= k
	return k, nil
}

// Task 250, criterion 5: a transfer cut halfway, or short, leaves the copy already there as it was and nothing in the
// staging folder, at a folder destination and over ssh.
func TestBackupCutTransferKeepsTheCopy(t *testing.T) {
	check := func(t *testing.T, d dest, hostDir string) {
		if err := d.put("raw/s.jsonl.gz", strings.NewReader("complete"), 8); err != nil {
			t.Fatal(err)
		}
		for name, r := range map[string]io.Reader{"cut": &failingReader{3}, "short": strings.NewReader("abc")} {
			if err := d.put("raw/s.jsonl.gz", r, 100); err == nil {
				t.Errorf("%s: a transfer of fewer bytes than its size succeeded", name)
			}
		}
		if b, _ := os.ReadFile(filepath.Join(hostDir, "raw", "s.jsonl.gz")); string(b) != "complete" {
			t.Errorf("the copy became %q", b)
		}
		bkNoStaging(t, hostDir)
	}
	t.Run("folder", func(t *testing.T) {
		to := t.TempDir()
		check(t, folderDest{to, "host"}, filepath.Join(to, "host"))
	})
	t.Run("ssh", func(t *testing.T) {
		remote, _ := bkFake(t)
		check(t, sshDest{"backup.invalid", "b/host"}, filepath.Join(remote, "b", "host"))
	})
}

// Task 250, criterion 4: a raw copy replaced by a rewrite between the listing and the send goes whole, larger or
// smaller, with the stamp of what was sent, at a folder destination and over ssh.
func TestBackupReplacedAfterListing(t *testing.T) {
	check := func(t *testing.T, d dest, hostDir string) {
		for _, now := range []string{"a longer replacement", "short"} {
			src := t.TempDir()
			p := filepath.Join(src, "s.jsonl.gz")
			os.WriteFile(p, []byte("the listed copy"), 0o600)
			list, err := listFiles(src, "raw")
			if err != nil {
				t.Fatal(err)
			}
			os.WriteFile(p+".new", []byte(now), 0o600)
			if err := os.Rename(p+".new", p); err != nil {
				t.Fatal(err)
			}
			sent := map[string]sentStamp{}
			if _, err := sendChanged(d, list, sent); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(filepath.Join(hostDir, "raw", "s.jsonl.gz")); string(b) != now {
				t.Errorf("sent %q, want the replacement %q whole", b, now)
			}
			if sent["raw/s.jsonl.gz"].Size != int64(len(now)) {
				t.Errorf("recorded %v for %q", sent, now)
			}
		}
	}
	t.Run("folder", func(t *testing.T) {
		to := t.TempDir()
		check(t, folderDest{to, "host"}, filepath.Join(to, "host"))
	})
	t.Run("ssh", func(t *testing.T) {
		remote, _ := bkFake(t)
		check(t, sshDest{"backup.invalid", "b/host"}, filepath.Join(remote, "b", "host"))
	})
}

// Task 250, criterion 3: a copy x and a file x.part, both the user's, are both mirrored and both stay after two backups.
func TestBackupKeepsAFileEndingInPart(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	raw := filepath.Join(home, "raw")
	mmWrite(t, filepath.Join(raw, "p", "output"), "x")
	mmWrite(t, filepath.Join(raw, "p", "output.part"), "x.part")
	bkBackup(t, home)
	bkBackup(t, home)
	hostDir := filepath.Join(to, backupHost())
	for name, want := range map[string]string{"output": "x", "output.part": "x.part"} {
		if b, _ := os.ReadFile(filepath.Join(hostDir, "raw", "p", name)); string(b) != want {
			t.Errorf("%s at the destination holds %q", name, b)
		}
	}
}

// Task 250, criterion 2: restore -from a backup folder whose raw/ holds a link or a hard link to another file does not
// copy it: it fails naming it, before the store.
func TestRestoreRefusesALinkInTheBackup(t *testing.T) {
	for _, kind := range []string{"link", "hard link"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			secret := filepath.Join(dir, "secret.txt")
			os.WriteFile(secret, []byte("never restored"), 0o600)
			from := filepath.Join(dir, "backup", "host")
			f := filepath.Join(from, "raw", "p", "s.jsonl.gz")
			os.MkdirAll(filepath.Dir(f), 0o755)
			link := map[string]func(string, string) error{"link": os.Symlink, "hard link": os.Link}[kind]
			if err := link(secret, f); err != nil {
				t.Skip("no", kind, "here:", err)
			}
			os.MkdirAll(filepath.Join(from, "store"), 0o755)
			os.WriteFile(filepath.Join(from, "store", "trace-2026-12-27-1200.db.gz"), []byte("unread"), 0o644)
			home := filepath.Join(dir, "home")
			raw, db := filepath.Join(home, "raw"), filepath.Join(home, "trace.db")
			err := restoreFrom(opts{from: from, home: home, archive: raw, dbPath: db})
			if !errors.Is(err, errLink) && !strings.Contains(fmt.Sprint(err), "not a regular file") {
				t.Errorf("%v, want the %s refused", err, kind)
			}
			if b, _ := os.ReadFile(filepath.Join(raw, "p", "s.jsonl.gz")); len(b) != 0 {
				t.Errorf("restored %q", b)
			}
			if _, err := os.Stat(db); !os.IsNotExist(err) {
				t.Errorf("a store was written: %v", err)
			}
		})
	}
}

// Review 2d03f0d4: a folder backup whose raw/ is itself a link is named by restore, not restored as no copies at all;
// the probe of a destination leaves a file named probe there alone.
func TestRestoreRawFolderLinkAndProbe(t *testing.T) {
	dir := t.TempDir()
	from := filepath.Join(dir, "backup", "host")
	os.MkdirAll(from, 0o755)
	out := outsideFolder(t)
	folderLink(t, out, filepath.Join(from, "raw"))
	os.MkdirAll(filepath.Join(from, "store"), 0o755)
	os.WriteFile(filepath.Join(from, "store", "trace-2026-12-27-1200.db.gz"), []byte("unread"), 0o644)
	home := filepath.Join(dir, "home")
	db := filepath.Join(home, "trace.db")
	if err := restoreFrom(opts{from: from, home: home, archive: filepath.Join(home, "raw"), dbPath: db}); !errors.Is(err, errLink) {
		t.Errorf("%v, want the linked raw folder named", err)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("a store was written: %v", err)
	}

	to := t.TempDir()
	os.WriteFile(filepath.Join(to, "probe"), []byte("mine"), 0o644)
	if err := probeDest(folderDest{dir: to}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(to, "probe")); string(b) != "mine" {
		t.Errorf("the file named probe became %q", b)
	}
	bkNoStaging(t, to)
}

// Review 48f6527c: a backup_also file reached by a link is sent once, not every run; a file named raw in a backup
// stops a restore before the store; a name that climbs out of .staging/ is not cleaned.
func TestBackupAlsoLinkAndRawFile(t *testing.T) {
	src := t.TempDir()
	target := filepath.Join(t.TempDir(), "notes.md")
	os.WriteFile(target, []byte("some notes"), 0o644)
	if err := os.Symlink(target, filepath.Join(src, "notes.md")); err != nil {
		t.Skip("no file symlinks here:", err)
	}
	list, err := listFiles(src, "also/0")
	if err != nil {
		t.Fatal(err)
	}
	to := t.TempDir()
	sent := map[string]sentStamp{}
	if _, err := sendChanged(folderDest{dir: to}, list, sent); err != nil {
		t.Fatal(err)
	}
	if n, err := sendChanged(folderDest{dir: to}, list, sent); err != nil || n != 0 {
		t.Errorf("sent again: %d bytes, %v", n, err)
	}

	dir := t.TempDir()
	from := filepath.Join(dir, "backup", "host")
	os.MkdirAll(filepath.Join(from, "store"), 0o755)
	os.WriteFile(filepath.Join(from, "raw"), []byte("not a folder"), 0o644)
	os.WriteFile(filepath.Join(from, "store", "trace-2026-12-27-1200.db.gz"), []byte("unread"), 0o644)
	db := filepath.Join(dir, "home", "trace.db")
	if err := restoreFrom(opts{from: from, home: filepath.Join(dir, "home"), archive: filepath.Join(dir, "home", "raw"), dbPath: db}); err == nil || !strings.Contains(err.Error(), "raw is a file") {
		t.Errorf("%v, want the file named raw named", err) // the specific error: a bad store copy fails too (review e0571e8e)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("a store was written: %v", err)
	}
}

// Review e0571e8e: a file recorded as sent but missing at the destination (an older TRACE removed a .part of the
// user's) is sent again.
func TestBackupResendsWhatTheDestinationLacks(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "output.part"), "the user's")
	bkBackup(t, home)
	copy := filepath.Join(to, backupHost(), "raw", "p", "output.part")
	if err := os.Remove(copy); err != nil {
		t.Fatal(err)
	}
	bkBackup(t, home)
	if b, _ := os.ReadFile(copy); string(b) != "the user's" {
		t.Errorf("not sent again: %q", b)
	}
}

// Review eebed089: an empty file dated 1970 is sent on the first backup: its stamp is zero, but it was never sent.
func TestBackupSendsAnEmptyFileOf1970(t *testing.T) {
	src := t.TempDir()
	p := filepath.Join(src, "empty")
	os.WriteFile(p, nil, 0o600)
	if err := os.Chtimes(p, time.Unix(0, 0), time.Unix(0, 0)); err != nil {
		t.Skip("cannot date a file 1970 here:", err)
	}
	list, err := listFiles(src, "raw")
	if err != nil {
		t.Fatal(err)
	}
	if list["raw/empty"].stamp != (sentStamp{}) {
		t.Skip("this file system does not keep the 1970 date")
	}
	to := t.TempDir()
	sent := map[string]sentStamp{}
	if _, err := sendChanged(folderDest{dir: to}, list, sent); err != nil {
		t.Fatal(err)
	}
	if _, ok := sent["raw/empty"]; !ok {
		t.Error("the empty file was skipped")
	}
	if _, err := os.Stat(filepath.Join(to, "raw", "empty")); err != nil {
		t.Errorf("not at the destination: %v", err)
	}
}

// Review eebed089 (advise trace-250-r2): a mirrored copy replaced at the destination by a hard link of the same size
// is named by backup -check, which opens each one as restore would.
func TestBackupCheckNamesAHardLinkAtTheDestination(t *testing.T) {
	to := t.TempDir()
	d := folderDest{to, "host"}
	if err := d.put("raw/s.jsonl.gz", strings.NewReader("a copy"), 6); err != nil {
		t.Fatal(err)
	}
	if err := d.plain([]string{"raw/s.jsonl.gz"}); err != nil {
		t.Fatalf("a plain copy: %v", err)
	}
	if err := d.plain([]string{"raw/gone"}); err == nil { // listed, then gone: restore would miss it (review 223d2f0d)
		t.Error("a copy gone since the listing passed")
	}
	other := filepath.Join(t.TempDir(), "other")
	os.WriteFile(other, []byte("6bytes"), 0o600)
	copy := filepath.Join(to, "host", "raw", "s.jsonl.gz")
	os.Remove(copy)
	if err := os.Link(other, copy); err != nil {
		t.Skip("no hard links here:", err)
	}
	if err := d.plain([]string{"raw/s.jsonl.gz"}); !errors.Is(err, errLink) {
		t.Errorf("%v, want the hard link named", err)
	}
}

// Review c07483d3: a copy missing at the destination whose resend fails keeps a stamp that backup -check names, not
// none at all.
func TestBackupMissingCopyStaysNamedAfterAFailedRun(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s.jsonl.gz"), "a copy")
	bkBackup(t, home)
	hostDir := filepath.Join(to, backupHost())
	os.Remove(filepath.Join(hostDir, "raw", "p", "s.jsonl.gz"))
	os.RemoveAll(filepath.Join(hostDir, stagingDir))
	os.WriteFile(filepath.Join(hostDir, stagingDir), []byte("a file"), 0o644) // every send now fails
	icRun(t, false, "", "backup", "-home", home)
	if s, ok := bkState(t, home).Files["raw/p/s.jsonl.gz"]; !ok || s.Size != -1 {
		t.Errorf("after the failed run: %v %v, want the copy marked missing", s, ok)
	}
}

// Review 0f126810: only TRACE's own temporary files in .staging/ are cleaned; a file named raw fails backup -check's
// shared rule as it fails restore.
func TestStagingCleanupOnlyOwnNames(t *testing.T) {
	for p, want := range map[string]bool{
		".staging/0123456789abcdef.tmp": true, ".staging/notes.txt": false, ".staging/project/data.db": false,
		".staging/../raw/keep": false, "raw/0123456789abcdef.tmp": false, ".staging/0123456789ABCDEF.tmp": false,
		"raw/p/.trace-0123456789abcdef.lnk": false, "raw/p/report.trace-0123456789abcdef.lnk": false,
		"raw/p/.trace-0123456789abcdef.lnk.gz": false,
	} {
		if got := leftover(p); got != want {
			t.Errorf("%s cleaned: %v, want %v", p, got, want)
		}
	}
	if err := rawNotAFolder(map[string]int64{"raw": 3}, "b"); err == nil {
		t.Error("a file named raw passed")
	}
	if err := rawNotAFolder(map[string]int64{"raw/x": 3}, "b"); err != nil {
		t.Error(err)
	}
}

// Review 8d714db2: over ssh, a second put over a copy already there goes through the same-file-system probe and
// leaves nothing in staging; a link in the remote backup is named by the listing, so a restore cannot end without the
// copies behind it.
func TestBackupSSHProbeAndLinkedRaw(t *testing.T) {
	remote, _ := bkFake(t)
	d := sshDest{"backup.invalid", "b/host"}
	hostDir := filepath.Join(remote, "b", "host")
	for _, s := range []string{"first", "second copy"} {
		if err := d.put("raw/s.jsonl.gz", strings.NewReader(s), int64(len(s))); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(hostDir, "raw", "s.jsonl.gz")); string(b) != "second copy" {
		t.Errorf("the copy holds %q", b)
	}
	bkNoStaging(t, hostDir)
	real := filepath.Join(remote, "elsewhere")
	os.MkdirAll(real, 0o755)
	os.Rename(filepath.Join(hostDir, "raw"), filepath.Join(real, "raw"))
	if err := os.Symlink(filepath.Join(real, "raw"), filepath.Join(hostDir, "raw")); err != nil {
		t.Skip("no folder symlinks here:", err)
	}
	if _, err := d.files(""); !errors.Is(err, errLink) {
		t.Errorf("%v, want the linked raw named", err)
	}
}

// Advise trace-250-close: restore -from a host folder that is a link is refused with or without a trailing separator.
func TestRestoreFromALinkedHostFolder(t *testing.T) {
	for _, tail := range []string{"", string(filepath.Separator)} {
		dir := t.TempDir()
		real := filepath.Join(dir, "elsewhere")
		os.MkdirAll(filepath.Join(real, "raw", "p"), 0o755)
		os.WriteFile(filepath.Join(real, "raw", "p", "s.jsonl.gz"), []byte("a copy"), 0o600)
		os.MkdirAll(filepath.Join(dir, "backup"), 0o755)
		from := filepath.Join(dir, "backup", "host")
		folderLink(t, real, from)
		home := filepath.Join(dir, "home")
		err := restoreFrom(opts{from: from + tail, home: home, archive: filepath.Join(home, "raw"), dbPath: filepath.Join(home, "trace.db")})
		if !errors.Is(err, errLink) {
			t.Errorf("from %q: %v, want the linked host folder refused", from+tail, err)
		}
	}
	sep := string(filepath.Separator)
	root := filepath.VolumeName(os.TempDir()) + sep // a file system root keeps itself (review 61602bec)
	for from, want := range map[string][2]string{
		filepath.Join(root, "backup", "host") + sep: {filepath.Join(root, "backup"), "host"},
		root + "host" + sep:                         {root, "host"},
		"mac:copies/host/":                          {"mac:copies", "host"},
		"mac:host":                                  {"mac:host", ""},
		"mac:/host/":                                {"mac:/", "host"}, // the remote root, not the remote home (review 8ea862b8)
	} {
		if dir, sub := splitFrom(from); dir != want[0] || sub != want[1] {
			t.Errorf("split %q: %q %q, want %q", from, dir, sub, want)
		}
	}
	if dir, _ := splitFrom("./server:copies/host"); remoteDest(dir) { // stays a folder (review 146eb81f)
		t.Errorf("./server:copies/host became the ssh destination %q", dir)
	}
}

// Review 8ea862b8: a remote listing keeps a name's own spaces (report and "report " stay two files). Task 251: a record
// cut short, outside the folder, of no size or a negative one, or naming a link fails the whole listing (advise
// trace-251).
func TestSSHListingSpacesAndFIFO(t *testing.T) {
	m, err := nulFiles("       5\nb/host/raw/report\x007\nb/host/raw/report \x00", "b/host")
	if err != nil || m["raw/report"] != 5 || m["raw/report "] != 7 || len(m) != 2 {
		t.Errorf("listed %v, %v", m, err)
	}
	for _, out := range []string{"5\nb/host/raw/a", "5\nelsewhere/a\x00", "x\nb/host/raw/a\x00", "-1\nb/host/raw/a\x00", "5\x00", "L\nb/host/raw/l\x00"} {
		if _, err := nulFiles(out, "b/host"); err == nil {
			t.Errorf("%q: taken", out)
		}
	}
	for _, out := range []string{"L\nb/host/raw/l\x00", "L\nb/host\x00"} { // the host folder a link too (review efd9fd80124336da)
		if _, err := nulFiles(out, "b/host"); !errors.Is(err, errLink) {
			t.Errorf("%q: %v, want errLink", out, err)
		}
	}
}

// Review 146eb81f: a destination holding a file named raw fails the backup, which restore would refuse.
func TestBackupFailsOnAFileNamedRaw(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(to, backupHost(), "raw"), "not a folder")
	if _, err := icRun(t, false, "", "backup", "-home", home); err == nil {
		t.Error("a backup to a destination with a file named raw succeeded")
	}
	if st := bkState(t, home); st.LastSuccess != "" {
		t.Errorf("recorded a success: %+v", st)
	}
}

// Advise trace-250-close2: restore -from host: or host:/ names no host folder and is refused before anything is read;
// host:name stays a folder in the remote home.
func TestRestoreFromNoHostFolder(t *testing.T) {
	home := t.TempDir()
	for _, from := range []string{"mac:", "mac:/", "mac://", "mac:~", "mac:~/", "mac:.", "mac:/./", "mac:a/.."} { // review 10ac9d08
		err := restoreFrom(opts{from: from, home: home, archive: filepath.Join(home, "raw"), dbPath: filepath.Join(home, "trace.db")})
		if err == nil || !strings.Contains(err.Error(), "names no host folder") {
			t.Errorf("-from %q: %v", from, err)
		}
	}
	if d, err := openDestAt(splitFrom("mac:host")); err != nil || d.(sshDest).base != "host" {
		t.Errorf("mac:host: %v %v", d, err)
	}
}

// Publish review of v0.3.124: stamps belong to the place they were sent to; another destination, or back at an
// earlier one, starts over, while a backup.json from before (no place kept) is taken as this one.
func TestBackupStampsBelongToTheirDestination(t *testing.T) {
	bkNoSSH(t)
	a, b := t.TempDir(), t.TempDir()
	_, home := bkHome(t, a, "")
	p := filepath.Join(home, "raw", "p", "s")
	mmWrite(t, p, "abc")
	bkBackup(t, home)
	when := time.Now().Add(-time.Hour)
	mmWrite(t, p, "xyz")
	os.Chtimes(p, when, when)
	bkConfig(t, home, b, "")
	bkBackup(t, home)
	bkConfig(t, home, a, "")
	bkBackup(t, home)
	if got, _ := os.ReadFile(filepath.Join(a, backupHost(), "raw", "p", "s")); string(got) != "xyz" {
		t.Errorf("back at the first destination it holds %q", got)
	}
}

// Publish review of v0.3.124: backup -check refuses stamps of another destination instead of checking against them.
func TestBackupCheckOtherDestination(t *testing.T) {
	bkNoSSH(t)
	a, b := t.TempDir(), t.TempDir()
	_, home := bkHome(t, a, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	bkConfig(t, home, b, "")
	if _, err := icRun(t, false, "", "backup", "-check", "-home", home); err == nil || !strings.Contains(err.Error(), "run trace backup first") || strings.Contains(err.Error(), "-adopt") {
		t.Errorf("-check against another destination's stamps (no -adopt offered, it would refuse): %v", err)
	}
}

// Advise trace-250-legacy (option B): a backup.json from before stamps kept their place sends the
// mirror again whole, once; trace backup -adopt binds those stamps to the current destination without sending, and
// backup -check refuses them until one of the two ran.
func TestBackupLegacyStampsAndAdopt(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	legacy := func() {
		st := bkState(t, home)
		st.FilesTo = ""
		b, _ := json.Marshal(st)
		mmWrite(t, filepath.Join(home, "backup.json"), string(b))
	}
	legacy()
	if _, err := icRun(t, false, "", "backup", "-check", "-home", home); err == nil || !strings.Contains(err.Error(), "backup -adopt") {
		t.Errorf("-check on stamps that name no place: %v", err)
	}
	bkBackup(t, home)
	if st := bkState(t, home); st.SentBytes < 3 || st.FilesTo != localDir(to)+"/"+backupHost() {
		t.Errorf("legacy stamps were taken as sent: %+v", st)
	}
	legacy()
	before := bkState(t, home)
	if out := bkBackup(t, home, "-adopt"); !strings.Contains(out, "adopted") {
		t.Errorf("-adopt said %q", out)
	}
	if st := bkState(t, home); st.FilesTo != localDir(to)+"/"+backupHost() || st.LastAttempt != before.LastAttempt || len(st.Files) != len(before.Files) {
		t.Errorf("-adopt: %+v", st)
	}
	bkBackup(t, home)
	if st := bkState(t, home); st.SentBytes != 0 {
		t.Errorf("after -adopt the mirror was sent again: %+v", st)
	}
	if _, err := icRun(t, false, "", "backup", "-check", "-home", home); err != nil {
		t.Errorf("-check after -adopt: %v", err)
	}
}

// Review 0bc905bb: stamps of another place, or of none, are marked unsent, not dropped, so a run that fails before
// sending them leaves backup -check naming them; -adopt refuses a backup.json it cannot read rather than overwrite it.
func TestBackupNewPlaceFailedRunKeepsNames(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	st := bkState(t, home)
	st.FilesTo = ""
	b, _ := json.Marshal(st)
	mmWrite(t, filepath.Join(home, "backup.json"), string(b))
	hostDir := filepath.Join(to, backupHost())
	os.RemoveAll(filepath.Join(hostDir, stagingDir))
	os.WriteFile(filepath.Join(hostDir, stagingDir), []byte("a file"), 0o644) // every send now fails
	icRun(t, false, "", "backup", "-home", home)
	if s, ok := bkState(t, home).Files["raw/p/s"]; !ok || s.Size != -1 {
		t.Errorf("after the failed run: %v %v, want the copy marked unsent", s, ok)
	}
	mmWrite(t, filepath.Join(home, "backup.json"), "{not json")
	if _, err := icRun(t, false, "", "backup", "-adopt", "-home", home); err == nil {
		t.Error("-adopt over an unreadable backup.json succeeded")
	}
	if got, _ := os.ReadFile(filepath.Join(home, "backup.json")); string(got) != "{not json" {
		t.Errorf("-adopt rewrote an unreadable backup.json: %q", got)
	}
}

// Review bb399a74: "files": null in backup.json does not crash a backup, and backup -check refuses a backup.json it
// cannot read rather than check against nothing.
func TestBackupStateNullFilesAndUnreadable(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	mmWrite(t, filepath.Join(home, "backup.json"), `{"files": null}`)
	bkBackup(t, home)
	if s, ok := bkState(t, home).Files["raw/p/s"]; !ok || s.Size != 3 {
		t.Errorf("after a backup over files: null: %v %v", s, ok)
	}
	mmWrite(t, filepath.Join(home, "backup.json"), "{trunc")
	if _, err := icRun(t, false, "", "backup", "-check", "-home", home); err == nil {
		t.Error("-check over an unreadable backup.json succeeded")
	}
}

// Advise trace-250-r3: a backup.json that cannot be read is set aside as backup.json.unreadable, not overwritten; the
// run sends everything again and its warning stays in last_error even when the copy succeeds. If it cannot be set
// aside, nothing is written and the start block says backup.json cannot be read.
func TestBackupUnreadableStateSetAside(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	state := filepath.Join(home, "backup.json")
	mmWrite(t, state, "{trunc")
	bkBackup(t, home)
	if got, _ := os.ReadFile(state + ".unreadable"); string(got) != "{trunc" {
		t.Errorf("backup.json.unreadable holds %q", got)
	}
	st := bkState(t, home)
	if st.LastSuccess == "" || !strings.Contains(st.LastError, "could not be read") || st.Files["raw/p/s"].Size != 3 {
		t.Errorf("after setting it aside: %+v", st)
	}
	mmWrite(t, state, "{trunc")
	os.Remove(state + ".unreadable")
	mmWrite(t, filepath.Join(state+".unreadable", "x"), "a folder in the way") // so it cannot be set aside
	if _, err := icRun(t, false, "", "backup", "-home", home); err == nil {
		t.Error("a backup that could not set backup.json aside succeeded")
	}
	if got, _ := os.ReadFile(state); string(got) != "{trunc" {
		t.Errorf("backup.json was overwritten: %q", got)
	}
	smKeepCfg(t)
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome, cfg.BackupTo = home, to
	if w := backupWarning(time.Now()); !strings.Contains(w, "cannot be read") {
		t.Errorf("start block line: %q", w)
	}
}

// Review 33cdb189: the place recorded and printed for backup_to host: is host:<host>, the folder backup wrote in the
// remote home, so restore -from given that text reads the same folder, not one at the remote root.
func TestBackupPlaceOfAnSSHHome(t *testing.T) {
	smKeepCfg(t)
	for to, want := range map[string]string{"mac:": "mac:" + backupHost(), "mac:b": "mac:b/" + backupHost(), "mac:/b/": "mac:/b/" + backupHost()} {
		cfg.BackupTo = to
		got := backupPlace()
		if got != want {
			t.Errorf("backup_to %q: place %q, want %q", to, got, want)
		}
		wrote, _ := openDest(to)
		read, err := openDestAt(splitFrom(got))
		if err != nil || read.(sshDest).base != wrote.(sshDest).base {
			t.Errorf("backup_to %q: backup writes %v, restore -from %q reads %v (%v)", to, wrote, got, read, err)
		}
	}
}

// Review 33cdb189: a backup the hook could not start records so only while it holds the lock again; a backup that
// took the lock in between keeps backup.json as it writes it.
func TestBackupSpawnFailureLeavesARunningBackupAlone(t *testing.T) {
	bkNoSSH(t)
	smKeepCfg(t)
	home := t.TempDir()
	oldHome, oldSpawn, oldImport := activeHome, spawnBackup, spawnImport
	t.Cleanup(func() { activeHome, spawnBackup, spawnImport = oldHome, oldSpawn, oldImport })
	activeHome = home
	dbPath := filepath.Join(home, "trace.db")
	cfg.BackupTo, cfg.Scope = t.TempDir(), ""
	var other *os.File
	spawnBackup = func([]string) error { // another backup takes the lock before this one reports its failure
		other, _ = tryLock(dbPath + ".backup.lock")
		return errors.New("no such file")
	}
	spawnImport = func([]string, string) error { return nil }
	hook(hookInput{Event: "SessionStart", Source: "startup", Cwd: home, SessionID: "s"}, []string{"-home", home}, dbPath, "claude-code", "",
		func(*sql.DB, string) error { return nil }, io.Discard)
	if other == nil {
		t.Fatal("the stand-in backup could not take the lock")
	}
	other.Close()
	if _, err := os.Stat(filepath.Join(home, "backup.json")); err == nil {
		t.Errorf("the failed start wrote backup.json while another backup held the lock: %+v", bkState(t, home))
	}
}

// Review 8d0f52dc: backup.json is replaced whole (a temporary file renamed over it), so a write that fails leaves the
// old one as it was, and -adopt says it adopted only once that is written; backup_to host:~/.. records the folder
// backup writes in.
func TestBackupStateReplacedWholeAndAdoptSaysSoAfter(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	before, _ := os.ReadFile(filepath.Join(home, "backup.json"))
	old := renameFile
	t.Cleanup(func() { renameFile = old })
	renameFile = func(string, string) error { return errors.New("disk full") }
	out, err := icRun(t, false, "", "backup", "-adopt", "-home", home)
	renameFile = old
	if err == nil || strings.Contains(out, "adopted") {
		t.Errorf("-adopt whose write failed: %v %q", err, out)
	}
	if got, _ := os.ReadFile(filepath.Join(home, "backup.json")); string(got) != string(before) {
		t.Errorf("backup.json changed by a failed write: %q", got)
	}
	smKeepCfg(t)
	cfg.BackupTo = "mac:~/../copies"
	wrote, _ := openDest(cfg.BackupTo)
	if read, err := openDestAt(splitFrom(backupPlace())); err != nil || read.(sshDest).base != wrote.(sshDest).base {
		t.Errorf("place %q reads %v, backup writes %v (%v)", backupPlace(), read, wrote, err)
	}
}

// Review eace2114: a relative backup_to is recorded as the absolute folder it names from where backup ran, so the
// same text run from two folders names two destinations.
func TestBackupPlaceOfARelativeFolder(t *testing.T) {
	smKeepCfg(t)
	cfg.BackupTo = "copies"
	abs, _ := filepath.Abs("copies")
	if got := backupPlace(); got != abs+"/"+backupHost() {
		t.Errorf("place of a relative backup_to: %q, want %q", got, abs+"/"+backupHost())
	}
}

// Codex review after 34908b6d0: restore -from <host folder>/. or /.. names no host folder of its own and is refused
// before anything is read, so a linked host folder is not reached through a trailing dot.
func TestRestoreFromATrailingDot(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "elsewhere")
	os.MkdirAll(filepath.Join(real, "raw", "p"), 0o755)
	os.WriteFile(filepath.Join(real, "raw", "p", "s.jsonl.gz"), []byte("a copy"), 0o600)
	os.MkdirAll(filepath.Join(dir, "backup"), 0o755)
	from := filepath.Join(dir, "backup", "host")
	folderLink(t, real, from)
	home := filepath.Join(dir, "home")
	for _, tail := range []string{"/.", "/./", "/.."} {
		err := restoreFrom(opts{from: from + tail, home: home, archive: filepath.Join(home, "raw"), dbPath: filepath.Join(home, "trace.db")})
		if err == nil || !strings.Contains(err.Error(), "names no host folder") {
			t.Errorf("from %q: %v", from+tail, err)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "raw")); err == nil {
		t.Error("a restore through a trailing dot placed files")
	}
}

// Codex review after ef57f6967: -adopt binds only stamps that name no place (from before) or this one; stamps of
// another known destination are refused, and backup.json is left as it was: a move needs a normal backup.
func TestBackupAdoptRefusesAnotherDestination(t *testing.T) {
	bkNoSSH(t)
	a, b := t.TempDir(), t.TempDir()
	_, home := bkHome(t, a, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	before, _ := os.ReadFile(filepath.Join(home, "backup.json"))
	bkConfig(t, home, b, "")
	if _, err := icRun(t, false, "", "backup", "-adopt", "-home", home); err == nil || !strings.Contains(err.Error(), "another destination") {
		t.Errorf("-adopt of another destination's stamps: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(home, "backup.json")); string(got) != string(before) {
		t.Errorf("backup.json changed: %q", got)
	}
}

// Publish review of v0.3.124: every listed file not yet recorded is marked unsent before any is sent, so a first run
// that fails halfway leaves backup -check naming the files it did not send.
func TestBackupFirstRunFailureNamesUnsentFiles(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	mmWrite(t, filepath.Join(raw, "a"), "sent")
	mmWrite(t, filepath.Join(dir, "private"), "never sent")
	if err := os.Link(filepath.Join(dir, "private"), filepath.Join(raw, "b")); err != nil {
		t.Skip("no hard links here:", err)
	}
	mmWrite(t, filepath.Join(raw, "c"), "after the failure")
	list, err := listFiles(raw, "raw")
	if err != nil {
		t.Fatal(err)
	}
	to := t.TempDir()
	sent := map[string]sentStamp{}
	if _, err := sendChanged(folderDest{to, "h"}, list, sent); err == nil {
		t.Fatal("a hard link in raw was sent")
	}
	if sent["raw/a"].Size != 4 || sent["raw/b"].Size != -1 || sent["raw/c"].Size != -1 {
		t.Errorf("stamps after the failed run: %v", sent)
	}
}

// Codex review after 1ee0c06cd: a file changed since it was sent is marked unsent too before any is sent, so a run
// that fails before resending it leaves -check naming it, not passing on the old stamp.
func TestBackupChangedFilesMarkedBeforeSending(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	mmWrite(t, filepath.Join(raw, "a"), "one")
	mmWrite(t, filepath.Join(raw, "b"), "two")
	to := t.TempDir()
	sent := map[string]sentStamp{}
	list, _ := listFiles(raw, "raw")
	if _, err := sendChanged(folderDest{to, "h"}, list, sent); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(raw, "a"))
	mmWrite(t, filepath.Join(dir, "private"), "never sent")
	if err := os.Link(filepath.Join(dir, "private"), filepath.Join(raw, "a")); err != nil {
		t.Skip("no hard links here:", err)
	}
	mmWrite(t, filepath.Join(raw, "b"), "two, changed")
	list, _ = listFiles(raw, "raw")
	if _, err := sendChanged(folderDest{to, "h"}, list, sent); err == nil {
		t.Fatal("a hard link in raw was sent")
	}
	if sent["raw/a"].Size != -1 || sent["raw/b"].Size != -1 {
		t.Errorf("stamps after the failed run: %v", sent)
	}
}

// Publish review of v0.3.124 (second pass): old store copies are pruned only after the mirrors are sent, so a run that
// fails halfway keeps the last complete recovery point even with backup_keep 1.
func TestBackupFailedRunKeepsTheOldStore(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, `, "backup_keep": 1`)
	old := filepath.Join(to, backupHost(), "store", "trace-2020-01-01-0000.db.gz")
	mmWrite(t, old, "the last complete copy")
	raw := filepath.Join(home, "raw", "p")
	mmWrite(t, filepath.Join(home, "private"), "never sent")
	os.MkdirAll(raw, 0o755)
	if err := os.Link(filepath.Join(home, "private"), filepath.Join(raw, "s")); err != nil {
		t.Skip("no hard links here:", err)
	}
	if _, err := icRun(t, false, "", "backup", "-home", home); err == nil {
		t.Fatal("a backup with a hard link in raw succeeded")
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("the old store copy was pruned by a failed run: %v", err)
	}
	// nor does a failed run publish a store copy: one per failed run would pile up past backup_keep, and restore
	// would take it as the newest (codex-review after a9913488a)
	if copies := bkCopies(filepath.Join(to, backupHost())); len(copies) != 1 {
		t.Errorf("store copies after a failed run: %v, want only the old one", copies)
	}
}

// Codex review after c497e9cc2: a backup_also folder holding the data folder does not mirror the store snapshot the
// run itself made there.
func TestBackupAlsoSkipsTheStoreSnapshot(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	q, _ := json.Marshal(home)
	bkConfig(t, home, to, `, "backup_also": [`+string(q)+`]`)
	bkBackup(t, home)
	for rel := range bkState(t, home).Files {
		if strings.Contains(rel, "backup-store") {
			t.Errorf("the run's own store snapshot was mirrored as %s", rel)
		}
	}
}

// Advise trace-250-r8: a transcript's set-aside copy (.replaced-<time>.gz) is sent before the live copy that replaced
// it, so a run that fails between the two never leaves the destination without the old transcript.
func TestBackupSendsReplacedCopiesFirst(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw", "p")
	mmWrite(t, filepath.Join(raw, "s.jsonl.gz"), "old")
	to := t.TempDir()
	sent := map[string]sentStamp{}
	list, _ := listFiles(filepath.Join(dir, "raw"), "raw")
	if _, err := sendChanged(folderDest{to, "h"}, list, sent); err != nil {
		t.Fatal(err)
	}
	os.Rename(filepath.Join(raw, "s.jsonl.gz"), filepath.Join(raw, "s.jsonl.replaced-20261228T000000.gz"))
	mmWrite(t, filepath.Join(dir, "elsewhere"), "the rewritten one")
	if err := os.Link(filepath.Join(dir, "elsewhere"), filepath.Join(raw, "s.jsonl.gz")); err != nil {
		t.Skip("no hard links here:", err)
	}
	list, _ = listFiles(filepath.Join(dir, "raw"), "raw")
	if _, err := sendChanged(folderDest{to, "h"}, list, sent); err == nil {
		t.Fatal("a hard link in raw was sent")
	}
	if got, _ := os.ReadFile(filepath.Join(to, "h", "raw", "p", "s.jsonl.replaced-20261228T000000.gz")); string(got) != "old" {
		t.Errorf("the set-aside copy at the destination: %q, want it sent before the live one", got)
	}
}

// Codex review after 53e6e0039: the set-aside copy is told by its file name, not by a folder above it named like one.
func TestBackupReplacedOrderByFileName(t *testing.T) {
	list := map[string]listed{
		"raw/p.replaced-old/s.jsonl.gz":                          {},
		"raw/p.replaced-old/s.jsonl.replaced-20261228T000000.gz": {},
		"raw/a/t.jsonl.gz":                                       {},
	}
	got := sendOrder(list)
	if got[0] != "raw/p.replaced-old/s.jsonl.replaced-20261228T000000.gz" {
		t.Errorf("send order %v, want the set-aside copy first", got)
	}
}

// Codex review after 53e6e0039: the store snapshot is made in a folder of its own, so a file of the user's named
// backup-store.db.gz in the data folder is left as it is.
func TestBackupSnapshotLeavesTheUsersFiles(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mine := filepath.Join(home, "backup-store.db.gz")
	mmWrite(t, mine, "mine")
	bkBackup(t, home)
	if got, _ := os.ReadFile(mine); string(got) != "mine" {
		t.Errorf("backup-store.db.gz in the data folder: %q", got)
	}
}

// Codex review after f9fee9aad: a snapshot folder left by a killed run is removed at the next run (it holds the
// backup lock, so no other run owns one), and is not mirrored from a backup_also folder holding the data folder; a
// folder of that name holding anything else is the user's and stays.
func TestBackupRemovesAnAbandonedSnapshot(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	q, _ := json.Marshal(home)
	bkConfig(t, home, to, `, "backup_also": [`+string(q)+`]`)
	genuineSnapshot(t, home, "backup-store-123") // task 253: with TRACE's receipt
	mmWrite(t, filepath.Join(home, "backup-store-123", "store.db.gz"), "an abandoned snapshot")
	mmWrite(t, filepath.Join(home, "backup-store-mine", "notes.txt"), "the user's")
	// advise trace-250-r9: one holding only store.db but no mark of TRACE's is the user's too
	mmWrite(t, filepath.Join(home, "backup-store-manual", "store.db"), "the user's own copy")
	bkBackup(t, home)
	if _, err := os.Stat(filepath.Join(home, "backup-store-123")); err == nil {
		t.Error("the abandoned snapshot folder is still there")
	}
	if _, err := os.Stat(filepath.Join(home, "backup-store-mine", "notes.txt")); err != nil {
		t.Errorf("a folder of the user's was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "backup-store-manual", "store.db")); err != nil {
		t.Errorf("a store.db of the user's with no mark was removed: %v", err)
	}
	for rel := range bkState(t, home).Files {
		if strings.Contains(rel, "backup-store-123") || (strings.Contains(rel, "store.db") && !strings.Contains(rel, "backup-store-manual")) {
			t.Errorf("a snapshot was mirrored as %s", rel) // the user's backup-store-manual/store.db is mirrored, as theirs
		}
	}
}

// Codex review after dcc9890b7: abandoned snapshot folders are found by reading the data folder, not by a pattern, so
// a data folder named with [ ] neither misses its own nor reaches another one's.
func TestAbandonedSnapshotsInABracketedDataFolder(t *testing.T) {
	smKeepCfg(t)
	top := t.TempDir()
	home, other := filepath.Join(top, "trace[1]"), filepath.Join(top, "trace1")
	for _, d := range []string{home, other} {
		genuineSnapshot(t, d, "backup-store-9") // task 253: with TRACE's receipt
		mmWrite(t, filepath.Join(d, "backup-store-9", "store.db.gz"), "x")
	}
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome, cfg.Data = home, ""
	removeAbandonedSnapshots()
	if _, err := os.Stat(filepath.Join(home, "backup-store-9")); err == nil {
		t.Error("its own abandoned snapshot was left")
	}
	if _, err := os.Stat(filepath.Join(other, "backup-store-9")); err != nil {
		t.Errorf("another data folder's snapshot was removed: %v", err)
	}
}

// Codex review after 49a385eeb: a snapshot folder whose mark another live run holds locked is not removed; one a run
// killed mid-VACUUM left, with SQLite's journal beside it, is.
func TestAbandonedSnapshotsLockAndJournal(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome, cfg.Data = home, ""
	live := genuineSnapshot(t, home, "backup-store-live") // task 253: both with TRACE's receipt
	held, err := tryLock(filepath.Join(live, snapshotMark))
	if err != nil || held == nil {
		t.Fatal("cannot hold the mark", err)
	}
	mmWrite(t, filepath.Join(live, "store.db"), "in the making")
	killed := genuineSnapshot(t, home, "backup-store-killed")
	mmWrite(t, filepath.Join(killed, "store.db"), "half")
	mmWrite(t, filepath.Join(killed, "store.db-journal"), "journal")
	removeAbandonedSnapshots()
	held.Close()
	if _, err := os.Stat(filepath.Join(live, "store.db")); err != nil {
		t.Errorf("a live run's snapshot was removed: %v", err)
	}
	if _, err := os.Stat(killed); err == nil {
		t.Error("a killed run's snapshot with its journal was left")
	}
}

// Codex review after 87b48f1c7: cleanup takes only the exact names a snapshot holds (a user's store.db.notes stays),
// and only a backup-store-* folder in the data folder with its mark is kept out of the mirror: a backup_also folder
// elsewhere holding a file of the mark's name is mirrored whole.
func TestSnapshotFoldersTakenOnlyWhenTheyAreTRACEs(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	mmWrite(t, filepath.Join(also, snapshotMark), "")
	mmWrite(t, filepath.Join(also, "notes.txt"), "the user's")
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_also": [`+string(q)+`]`)
	kept := filepath.Join(home, "backup-store-kept")
	mmWrite(t, filepath.Join(kept, snapshotMark), "")
	mmWrite(t, filepath.Join(kept, "store.db.notes"), "the user's")
	bkBackup(t, home)
	if _, err := os.Stat(filepath.Join(kept, "store.db.notes")); err != nil {
		t.Errorf("a user's store.db.notes was removed: %v", err)
	}
	if _, ok := bkState(t, home).Files["also/0/notes.txt"]; !ok {
		t.Errorf("a backup_also file beside a file named like the mark was left out: %v", bkState(t, home).Files)
	}
	// codex-review after 6f968caca: with the data folder in backup_also too, the user's store.db.notes in a marked
	// folder is mirrored; only the names a snapshot holds are left out
	qh, _ := json.Marshal(home)
	bkConfig(t, home, to, `, "backup_also": [`+string(q)+`, `+string(qh)+`]`)
	bkBackup(t, home)
	if _, ok := bkState(t, home).Files["also/1/backup-store-kept/store.db.notes"]; !ok {
		t.Errorf("the user's store.db.notes in a marked folder was left out of the copy")
	}
}

// Codex review after 6f968caca: cleanup removes only the files it checked, then the folder only if it is empty, so a
// file put there after the check stays.
func TestAbandonedSnapshotCleanupRemovesOnlyWhatItChecked(t *testing.T) {
	dir := t.TempDir()
	mmWrite(t, filepath.Join(dir, snapshotMark), "")
	mmWrite(t, filepath.Join(dir, "store.db.gz"), "x")
	checked := []string{snapshotMark, "store.db.gz"}
	mmWrite(t, filepath.Join(dir, "late.txt"), "put there after the check")
	cleanSnapshot(openSameDir(dir), dir, nil, checked)
	if _, err := os.Stat(filepath.Join(dir, "late.txt")); err != nil {
		t.Errorf("a file put there after the check was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "store.db.gz")); err == nil {
		t.Error("a checked snapshot file was left")
	}
}

// Codex review after 3be929e07: when a checked file cannot be removed, the mark stays, so the folder is still known
// as a snapshot: kept out of the mirror and cleaned by a later run.
func TestAbandonedSnapshotKeepsItsMarkWhenAFileStays(t *testing.T) {
	dir := t.TempDir()
	mmWrite(t, filepath.Join(dir, snapshotMark), "")
	mmWrite(t, filepath.Join(dir, "store.db.gz", "inside"), "a folder where a file was: it cannot be removed as one")
	cleanSnapshot(openSameDir(dir), dir, nil, []string{snapshotMark, "store.db.gz"})
	if _, err := os.Stat(filepath.Join(dir, snapshotMark)); err != nil {
		t.Errorf("the mark went though a checked file stayed: %v", err)
	}
}

// Publish review of v0.3.124 (third pass): config.json is never in the copy (SPEC V1), even when backup_also holds the
// TRACE home; and a negative backup_keep is taken as the default instead of crashing the run.
func TestBackupAlsoLeavesConfigOutAndNegativeKeep(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	q, _ := json.Marshal(home)
	bkConfig(t, home, to, `, "backup_keep": -1, "backup_also": [`+string(q)+`]`)
	bkBackup(t, home)
	for rel := range bkState(t, home).Files {
		if strings.HasSuffix(rel, "/config.json") {
			t.Errorf("config.json was mirrored as %s", rel)
		}
	}
}

// Codex review after 742ad5e95: config.json is told by identity, not name: a hard link to it named otherwise in a
// backup_also folder is not mirrored either.
func TestBackupAlsoLeavesAConfigAliasOut(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	_, home := bkHome(t, to, "")
	q, _ := json.Marshal(also)
	bkConfig(t, home, to, `, "backup_also": [`+string(q)+`]`)
	if err := os.Link(filepath.Join(home, "config.json"), filepath.Join(also, "settings.json")); err != nil {
		t.Skip("no hard links here:", err)
	}
	bkBackup(t, home)
	if _, ok := bkState(t, home).Files["also/0/settings.json"]; ok {
		t.Error("an alias of config.json was mirrored")
	}
}

// Codex review after 8a69b92e6: a backup_also file that is config.json when opened to be sent (one swapped for a link
// to it after listing) is refused, never sent.
func TestOpenSentRefusesTheConfig(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome = home
	mmWrite(t, filepath.Join(home, "config.json"), `{"user": "Ana"}`)
	t.Cleanup(func() { releaseConfigIdentity() })
	if err := takeConfigIdentity(); err != nil { // as a run does when it starts
		t.Fatal(err)
	}
	if f, err := openSent("also/0/settings.json", filepath.Join(home, "config.json")); err == nil {
		f.Close()
		t.Error("config.json was opened to be sent")
	}
}

// Codex review after 082f60335: the raw side refuses this home's config.json as opened too, by the identity taken
// once when the run starts.
func TestOpenSentRawRefusesTheConfig(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome; releaseConfigIdentity() })
	activeHome = home
	mmWrite(t, filepath.Join(home, "config.json"), `{"user": "Ana"}`)
	if err := takeConfigIdentity(); err != nil {
		t.Fatal(err)
	}
	if f, err := openSent("raw/config.json", filepath.Join(home, "config.json")); err == nil {
		f.Close()
		t.Error("config.json was opened to be sent as a raw copy")
	}
}

// Codex review after 88b72c90f: config.json replaced whole after the run started (an editor's atomic save) is still
// refused when opened to be sent: checked against the file there now as well as the one the run started with.
func TestOpenSentRefusesAConfigReplacedMidRun(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome; releaseConfigIdentity() })
	activeHome = home
	conf := filepath.Join(home, "config.json")
	mmWrite(t, conf, `{"user": "Ana"}`)
	if err := takeConfigIdentity(); err != nil {
		t.Fatal(err)
	}
	mmWrite(t, conf+".new", `{"user": "Ana", "x": 1}`)
	if err := os.Rename(conf+".new", conf); err != nil {
		t.Fatal(err)
	}
	// through a link of another name to the replacement, so the place check does not answer for the identity one
	// (codex-review after dabaa1eea)
	alias := filepath.Join(t.TempDir(), "settings.json")
	if err := os.Link(conf, alias); err != nil {
		t.Skip("no hard links here:", err)
	}
	if f, err := openSent("also/0/settings.json", alias); err == nil {
		f.Close()
		t.Error("a link to a config.json replaced after the run started was opened to be sent")
	}
}

// Codex review after 27bbd1730: config.json's identity is taken from an open handle, so on Windows (where os.Stat
// loads it only when compared) a config replaced before the first comparison still leaves a link to the original
// refused.
func TestOpenSentRefusesALinkToTheOriginalConfig(t *testing.T) {
	smKeepCfg(t)
	home, also := t.TempDir(), t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome; releaseConfigIdentity() })
	activeHome = home
	conf := filepath.Join(home, "config.json")
	mmWrite(t, conf, `{"user": "Ana"}`)
	if err := takeConfigIdentity(); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(also, "settings.json")
	if err := os.Link(conf, alias); err != nil {
		t.Skip("no hard links here:", err)
	}
	mmWrite(t, conf+".new", `{"user": "Ana", "x": 1}`)
	if err := os.Rename(conf+".new", conf); err != nil {
		t.Fatal(err)
	}
	if f, err := openSent("also/0/settings.json", alias); err == nil {
		f.Close()
		t.Error("a link to the config.json the run started with was opened to be sent")
	}
}

// Codex review after 317fff457: the home's config.json is refused by its place too, not only by identity, so one
// saved again and again by an editor during a run never slips between two identities.
func TestOpenSentRefusesTheConfigByItsPlace(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome; releaseConfigIdentity() })
	activeHome = home
	conf := filepath.Join(home, "config.json")
	mmWrite(t, conf, `{"user": "Ana"}`)
	// another file's handle under config.json's place: neither identity matches, so only the place can refuse it
	// (codex-review after 87fe64d30)
	other := filepath.Join(t.TempDir(), "other.json")
	mmWrite(t, other, `{}`)
	f, err := os.Open(other)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := f.Stat()
	if g, err := refuseConfig(f, st, conf); err == nil {
		g.Close()
		t.Error("a file at the home's config.json place was let through")
	}
	if !isConfigFile(conf, nil) {
		t.Error("the listing filter does not know the home's config.json by its place")
	}
}

// Codex review after dabaa1eea: a source folder named <link>/../copies lists the folder this system's own path rules
// reach: on Windows .. comes off first (copies beside the junction), on Unix the link is followed first.
func TestListFilesDotDotAfterALinkByPlatform(t *testing.T) {
	top := t.TempDir()
	for d, text := range map[string]string{"copies": "lexical", filepath.Join("ext", "copies"): "reached"} {
		mmWrite(t, filepath.Join(top, d, "f"), text)
	}
	os.MkdirAll(filepath.Join(top, "ext", "project"), 0o755)
	folderLink(t, filepath.Join(top, "ext", "project"), filepath.Join(top, "link"))
	list, err := listFiles(filepath.Join(top, "link")+string(filepath.Separator)+".."+string(filepath.Separator)+"copies", "also/0")
	f, ok := list["also/0/f"]
	if err != nil || !ok {
		t.Fatalf("listed %v (%v)", list, err)
	}
	want := "reached"
	if runtime.GOOS == "windows" {
		want = "lexical"
	}
	if got, _ := os.ReadFile(f.path); string(got) != want {
		t.Errorf("listed %s holding %q, want %q", f.path, got, want)
	}
}

// Publish review of v0.3.124 (fourth pass): only the store copies TRACE names (store/trace-<yyyy-mm-dd-hhmm>.db.gz)
// are pruned or restored; a user's own file beside them is neither.
func TestStoreCopyNameOnlyTRACEs(t *testing.T) {
	for name, want := range map[string]bool{
		"store/trace-2026-12-28-0615.db.gz":   true,
		"store/trace-manual.db.gz":            false,
		"store/trace-2026-12-28.db.gz":        false,
		"store/x/trace-2026-12-28-0615.db.gz": false,
		"store/trace-2025-02-30-2460.db.gz":   false, // a time TRACE never writes (codex-review after be53c0984)
	} {
		if got := isStoreCopy(name); got != want {
			t.Errorf("%s taken as a store copy: %v, want %v", name, got, want)
		}
	}
}

// Publish review of v0.3.124 (fourth pass): a hook whose backup did not start leaves alone a backup.json that a backup
// started after it has written meanwhile, in the same second too (advise trace-250-r16).
func TestBackupSpawnFailureLeavesANewerBackupsState(t *testing.T) {
	for _, after := range []time.Duration{0, 2 * time.Second} {
		bkNoSSH(t)
		smKeepCfg(t)
		home := t.TempDir()
		oldHome, oldSpawn, oldImport := activeHome, spawnBackup, spawnImport
		t.Cleanup(func() { activeHome, spawnBackup, spawnImport = oldHome, oldSpawn, oldImport })
		activeHome = home
		dbPath := filepath.Join(home, "trace.db")
		cfg.BackupTo, cfg.Scope = t.TempDir(), ""
		spawnBackup = func([]string) error { // another backup starts after this hook, succeeds and writes backup.json
			later := time.Now().Add(after).UTC().Format(time.RFC3339)
			if err := writeBackupState(backupState{LastAttempt: later, LastSuccess: later, Files: map[string]sentStamp{}}); err != nil {
				t.Fatal(err)
			}
			return errors.New("no such file")
		}
		spawnImport = func([]string, string) error { return nil }
		hook(hookInput{Event: "SessionStart", Source: "startup", Cwd: home, SessionID: "s"}, []string{"-home", home}, dbPath, "claude-code", "",
			func(*sql.DB, string) error { return nil }, io.Discard)
		if st := bkState(t, home); st.LastError != "" {
			t.Errorf("+%v: the failed start wrote over a newer backup's state: %+v", after, st)
		}
	}
}

// Codex review after be53c0984: an earlier failed attempt recorded with a time ahead of this hook's (a clock set back
// since) does not hide this hook's own failure to start the backup: only a record changed meanwhile is left alone.
func TestBackupSpawnFailureAfterAClockSetBack(t *testing.T) {
	bkNoSSH(t)
	smKeepCfg(t)
	home := t.TempDir()
	oldHome, oldSpawn, oldImport := activeHome, spawnBackup, spawnImport
	t.Cleanup(func() { activeHome, spawnBackup, spawnImport = oldHome, oldSpawn, oldImport })
	activeHome = home
	dbPath := filepath.Join(home, "trace.db")
	cfg.BackupTo, cfg.Scope = t.TempDir(), ""
	ahead := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if err := writeBackupState(backupState{LastAttempt: ahead, LastError: "an old failure", Files: map[string]sentStamp{}}); err != nil {
		t.Fatal(err)
	}
	spawnBackup = func([]string) error { return errors.New("no such file") }
	spawnImport = func([]string, string) error { return nil }
	hook(hookInput{Event: "SessionStart", Source: "startup", Cwd: home, SessionID: "s"}, []string{"-home", home}, dbPath, "claude-code", "",
		func(*sql.DB, string) error { return nil }, io.Discard)
	if st := bkState(t, home); !strings.Contains(st.LastError, "did not start") {
		t.Errorf("this hook's failure to start was not recorded: %+v", st)
	}
}

// Codex review after 2f5052095: a backup that succeeds meanwhile within the same second as an earlier failed attempt
// (same last_attempt) still keeps its record: the whole backup.json is compared, not one time.
func TestBackupSpawnFailureLeavesASameSecondSuccess(t *testing.T) {
	bkNoSSH(t)
	smKeepCfg(t)
	home := t.TempDir()
	oldHome, oldSpawn, oldImport := activeHome, spawnBackup, spawnImport
	t.Cleanup(func() { activeHome, spawnBackup, spawnImport = oldHome, oldSpawn, oldImport })
	activeHome = home
	dbPath := filepath.Join(home, "trace.db")
	cfg.BackupTo, cfg.Scope = t.TempDir(), ""
	at := time.Now().UTC().Format(time.RFC3339)
	if err := writeBackupState(backupState{LastAttempt: at, LastError: "an old failure", Files: map[string]sentStamp{}}); err != nil {
		t.Fatal(err)
	}
	spawnBackup = func([]string) error {
		if err := writeBackupState(backupState{LastAttempt: at, LastSuccess: at, Files: map[string]sentStamp{}}); err != nil {
			t.Fatal(err)
		}
		return errors.New("no such file")
	}
	spawnImport = func([]string, string) error { return nil }
	hook(hookInput{Event: "SessionStart", Source: "startup", Cwd: home, SessionID: "s"}, []string{"-home", home}, dbPath, "claude-code", "",
		func(*sql.DB, string) error { return nil }, io.Discard)
	if st := bkState(t, home); st.LastError != "" || st.LastSuccess != at {
		t.Errorf("the failed start wrote over a success of the same second: %+v", st)
	}
}

// Publish review of v0.3.124 (fifth pass), advise trace-250-r20, r21: two names to send with the same key under
// ToLower(ToUpper) fail the backup, naming both, whatever the destination (Σ and ς, and a pair in an ancestor folder,
// too); names apart in more than case go.
func TestBackupCaseFoldedPair(t *testing.T) {
	// task 252: folders apart only in case, with other files in each, are one folder at such a destination too
	for _, pair := range [][2]string{{"raw/p/A", "raw/p/a"}, {"also/0/Σ.txt", "also/0/ς.txt"}, {"raw/P/f", "raw/p/f"}, {"raw/P/uno", "raw/p/dos"}} {
		err := refuseBadNames([]string{pair[0], pair[1], "also/0/x"})
		if err == nil || !strings.Contains(err.Error(), pair[0]) || !strings.Contains(err.Error(), pair[1]) {
			t.Errorf("%v: let through or not both named: %v", pair, err)
		}
	}
	if err := refuseBadNames([]string{"raw/p/A", "raw/p/b"}); err != nil {
		t.Errorf("names apart in more than case were refused: %v", err)
	}
}

// Publish review of v0.3.124 (sixth pass), advise trace-250-r23: config.json's identity is taken before the destination
// is opened or listed: with both broken, the run stops on config.json, not on the destination.
func TestBackupTakesTheConfigBeforeTheDestination(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome; releaseConfigIdentity() })
	activeHome = home
	os.MkdirAll(filepath.Join(home, "config.json"), 0o755) // there, but not a regular file
	cfg.BackupTo = filepath.Join(home, "no-such-destination")
	err := copyAll(opts{}, &backupState{Files: map[string]sentStamp{}}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "config.json") {
		t.Errorf("stopped on %v, want config.json first", err)
	}
}

// Publish review of v0.3.124 (seventh pass), advise trace-250-r24, r25: a host folder at a folder destination that
// overlaps a folder the backup copies (inside it, that folder itself, or holding it), there yet or not, fails the run
// before anything is written there: each run would copy the ones before.
func TestBackupRefusesADestinationInsideWhatItCopies(t *testing.T) {
	for _, in := range []string{"also", "raw", "same", "missing", "inner"} {
		t.Run(in, func(t *testing.T) {
			smKeepCfg(t)
			home := t.TempDir()
			oldHome := activeHome
			t.Cleanup(func() { activeHome = oldHome; releaseConfigIdentity() })
			activeHome = home
			os.WriteFile(filepath.Join(home, "config.json"), []byte("{}"), 0o600)
			src := filepath.Join(t.TempDir(), "src")
			os.MkdirAll(filepath.Join(src, "backups"), 0o755)
			os.WriteFile(filepath.Join(src, "notes.md"), []byte("mine"), 0o600)
			o := opts{archive: filepath.Join(home, "raw"), dbPath: filepath.Join(home, "trace.db")}
			cfg.BackupTo, cfg.BackupAlso = filepath.Join(src, "backups"), []string{src}
			switch in {
			case "raw":
				o.archive, cfg.BackupAlso = src, nil
			case "same": // the host folder itself is the backup_also folder
				cfg.BackupTo, cfg.BackupAlso = src, []string{filepath.Join(src, backupHost())}
				os.MkdirAll(cfg.BackupAlso[0], 0o755)
			case "missing": // the same, before the backup has made it (codex-review after 0cf2d1259)
				cfg.BackupTo, cfg.BackupAlso = src, []string{filepath.Join(src, backupHost())}
			case "inner": // a source inside the host folder copies the copies too
				cfg.BackupTo, cfg.BackupAlso = src, []string{filepath.Join(src, backupHost(), "also", "0")}
			}
			err := copyAll(o, &backupState{Files: map[string]sentStamp{}}, time.Now())
			if err == nil || !strings.Contains(err.Error(), "overlap") {
				t.Errorf("%v, want the destination refused", err)
			}
			if _, err := os.Stat(filepath.Join(cfg.BackupTo, backupHost(), "also")); !os.IsNotExist(err) {
				t.Errorf("something was sent: %v", err)
			}
		})
	}
}

// Task 251: the ssh listing frames names with NUL, so a name with a line break is sent like any other (advise
// trace-250-r24 refused it while the listing split lines).
func TestBackupTakesANewlineName(t *testing.T) {
	if err := refuseBadNames([]string{"also/0/x", "also/0/report\nfinal", "raw/p/a\rb"}); err != nil {
		t.Errorf("%v, want line breaks taken", err)
	}
}

// mapDest is a backup held in memory: a destination of any machine, so a test can give names this one could not hold.
type mapDest map[string]string

func (m mapDest) put(string, io.Reader, int64) error { return nil }
func (m mapDest) remove([]string) error              { return nil }
func (m mapDest) files(string) (map[string]int64, error) {
	out := map[string]int64{}
	for k, v := range m {
		out[k] = int64(len(v))
	}
	return out, nil
}
func (m mapDest) get(rel string, w io.Writer) error { _, err := io.WriteString(w, m[rel]); return err }

// Publish review of v0.3.124 (seventh pass), advise trace-250-r24, r25, r26: restore of a backup holding two raw names
// the raw folder may take as one (apart only in case, or a precomposed and a combining accent) restores both where it
// tells them apart, and where it takes them as one fails naming both before the second replaces the first, rather than
// keep one and say done.
func TestRestoreEquivalentNames(t *testing.T) {
	for _, pair := range [][2]string{{"raw/p/A", "raw/p/a"}, {"raw/p/caf\u00e9", "raw/p/cafe\u0301"}} {
		d := mapDest{pair[0]: "one", pair[1]: "two", "raw/p/x": "three"}
		raw := filepath.Join(t.TempDir(), "raw")
		err := restoreRaw(d, []string{pair[0], pair[1], "raw/p/x"}, raw)
		at := func(rel string) string {
			return filepath.Join(raw, filepath.FromSlash(strings.TrimPrefix(rel, "raw/")))
		}
		a, _ := os.Lstat(at(pair[0]))
		b, _ := os.Lstat(at(pair[1]))
		if one := a != nil && b != nil && os.SameFile(a, b); one {
			if err == nil || !strings.Contains(err.Error(), pair[0]) || !strings.Contains(err.Error(), pair[1]) {
				t.Errorf("%q: %v, want both named", pair, err)
			}
			if got, _ := os.ReadFile(at(pair[0])); string(got) != "one" {
				t.Errorf("%q: the first copy was replaced: %q", pair, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q, a folder that tells them apart: %v", pair, err)
			continue
		}
		for rel, want := range d {
			if got, _ := os.ReadFile(at(rel)); string(got) != want {
				t.Errorf("%s holds %q, want %q", rel, got, want)
			}
		}
	}
}
