//go:build unix

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 253, criterion 5 (publish review of v0.3.126): a raw folder renamed away once it is opened and put back before
// the last look is listed as it was, through the folder opened first: its files go as raw/, never as also/ copies of
// a backup_also folder holding it.
func TestBackupRawMovedAwayAndBack(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_also": [`+string(q)+`]`)
	raw := filepath.Join(also, "raw")
	mmWrite(t, filepath.Join(raw, "p", "s"), "abc")
	old := rawStep
	t.Cleanup(func() { rawStep = old })
	rawStep = func(stage string) {
		switch stage {
		case "opened":
			if err := os.Rename(raw, raw+".old"); err != nil {
				t.Fatal(err)
			}
		case "recheck":
			if err := os.Rename(raw+".old", raw); err != nil {
				t.Fatal(err)
			}
		}
	}
	bkBackup(t, home, "-archive", raw)
	files := bkState(t, home).Files
	if _, ok := files["raw/p/s"]; !ok {
		t.Errorf("raw/p/s not sent as raw/: %v", files)
	}
	for rel := range files {
		if strings.Contains(rel, "raw.old") {
			t.Errorf("a raw file went as %s", rel)
		}
	}
}

// Codex review 5530814e: a raw folder that cannot be reached (a folder on its way without search permission) fails the
// backup; only a missing one lists nothing.
func TestBackupFailsOnAnUnreachableRawFolder(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	locked := filepath.Join(t.TempDir(), "locked")
	mmWrite(t, filepath.Join(locked, "raw", "p", "s"), "abc")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	if _, err := os.Stat(filepath.Join(locked, "raw")); err == nil {
		t.Skip("running with permissions that pass a 000 folder")
	}
	if _, err := icRun(t, false, "", "backup", "-home", home, "-archive", filepath.Join(locked, "raw")); err == nil {
		t.Error("a backup that could not reach the raw folder succeeded")
	}
}

// Codex review f3697b3b: a receipt that is a symlink to the mark proves nothing.
func TestSnapshotReceiptIsNotALink(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome, cfg.Data = home, ""
	dir := filepath.Join(home, "backup-store-manual")
	mmWrite(t, filepath.Join(dir, snapshotMark), "0123456789abcdef0123456789abcdef")
	mmWrite(t, filepath.Join(dir, "store.db"), "the user's")
	os.MkdirAll(filepath.Join(home, receiptsDir), 0o700)
	if err := os.Symlink(filepath.Join(dir, snapshotMark), filepath.Join(home, receiptsDir, "backup-store-manual")); err != nil {
		t.Fatal(err)
	}
	removeAbandonedSnapshots()
	if _, err := os.Stat(filepath.Join(dir, "store.db")); err != nil {
		t.Errorf("the user's store.db went: %v", err)
	}
}

// Codex review f3697b3b: a refused name that is not valid UTF-8 is not recorded in backup.json, where it would be
// kept as another name.
func TestBackupDoesNotRecordInvalidUTF8Names(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	raw := filepath.Join(t.TempDir(), "raw")
	os.MkdirAll(filepath.Join(raw, "p"), 0o755)
	if err := os.WriteFile(filepath.Join(raw, "p", "bad\xffname"), []byte("x"), 0o644); err != nil {
		t.Skip("this filesystem refuses such names (APFS):", err)
	}
	if _, err := icRun(t, false, "", "backup", "-home", home, "-archive", raw); err == nil {
		t.Fatal("backed up an invalid UTF-8 name")
	}
	for rel := range bkState(t, home).Files { // the error text may name it; the files recorded must not
		if strings.Contains(rel, "bad") {
			t.Errorf("backup.json recorded %q", rel)
		}
	}
}

// Codex review f3697b3b: -archive a link to folder A, pointed at B once A is opened and back before the last look:
// the files listed in A are sent from A, never B's of the same name.
func TestBackupRawLinkRetargetedMidListing(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	base := t.TempDir()
	a, b, link := filepath.Join(base, "a"), filepath.Join(base, "b"), filepath.Join(base, "raw")
	mmWrite(t, filepath.Join(a, "p", "s"), "A's")
	mmWrite(t, filepath.Join(b, "p", "s"), "B's, never to leave")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	point := func(target string) {
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	old := rawStep
	t.Cleanup(func() { rawStep = old })
	rawStep = func(stage string) {
		switch stage {
		case "opened":
			point(b)
		case "recheck":
			point(a)
		}
	}
	bkBackup(t, home, "-archive", link)
	got, err := os.ReadFile(filepath.Join(to, backupHost(), "raw", "p", "s"))
	if err != nil || string(got) != "A's" {
		t.Errorf("sent raw/p/s: %q %v", got, err)
	}
}

// Codex advise trace-253: a receipts folder replaced by a link elsewhere gets no receipt written through it: the
// backup fails and nothing lands where the link points.
func TestReceiptsFolderIsNotALink(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(home, receiptsDir)); err != nil {
		t.Fatal(err)
	}
	if _, err := icRun(t, false, "", "backup", "-home", home); err == nil {
		t.Error("backed up with the receipts folder a link")
	}
	if left, _ := os.ReadDir(elsewhere); len(left) != 0 {
		t.Errorf("written through the link: %v", left)
	}
}

// Codex review fce0ca15: a mark renamed away while held, and another file put at its name, is not removed by the
// cleanup.
func TestCleanupKeepsAMarkPutInPlace(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "backup-store-x")
	mmWrite(t, filepath.Join(dir, snapshotMark), "0123456789abcdef0123456789abcdef")
	mark, err := os.Open(filepath.Join(dir, snapshotMark))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, snapshotMark), filepath.Join(t.TempDir(), "aside")); err != nil {
		t.Fatal(err)
	}
	mmWrite(t, filepath.Join(dir, snapshotMark), "another's")
	mmWrite(t, filepath.Join(dir, "store.db"), "the user's")
	cleanSnapshot(openSameDir(dir), dir, mark, []string{"store.db"})
	for name, want := range map[string]string{snapshotMark: "another's", "store.db": "the user's"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
}

// publish review a437d5cf: the raw folder moved away with another put in its place during the listing, and put back
// before the last look: its files go once, as raw/, never also as also/ copies by the path the other one had.
func TestBackupRawReplacedAndBack(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_also": [`+string(q)+`]`)
	raw := filepath.Join(also, "raw")
	mmWrite(t, filepath.Join(raw, "p", "s"), "abc")
	mmWrite(t, filepath.Join(also, "own.txt"), "the user's")
	old := rawStep
	t.Cleanup(func() { rawStep = old })
	rawStep = func(stage string) {
		switch stage {
		case "opened":
			if err := os.Rename(raw, raw+".old"); err != nil {
				t.Fatal(err)
			}
			mmWrite(t, filepath.Join(raw, "p", "s"), "xyz")
		case "recheck":
			if err := os.RemoveAll(raw); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(raw+".old", raw); err != nil {
				t.Fatal(err)
			}
		}
	}
	bkBackup(t, home, "-archive", raw)
	files := bkState(t, home).Files
	for _, rel := range []string{"raw/p/s", "also/0/own.txt"} {
		if _, ok := files[rel]; !ok {
			t.Errorf("%s not sent: %v", rel, files)
		}
	}
	if _, ok := files["also/0/raw/p/s"]; ok {
		t.Errorf("a raw file went as an also/ copy too: %v", files)
	}
}

// publish review a437d5cf: a link in a backup_also folder to one of TRACE's receipts is not sent; a link to a file of
// the user's still is.
func TestBackupAlsoLinkToAReceipt(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_also": [`+string(q)+`]`)
	gone := genuineSnapshot(t, home, "backup-store-gone")
	if err := os.Remove(filepath.Join(gone, snapshotMark)); err != nil { // so the run leaves the receipt
		t.Fatal(err)
	}
	mine := filepath.Join(t.TempDir(), "mine.txt")
	mmWrite(t, mine, "the user's")
	for name, target := range map[string]string{"receipt": filepath.Join(home, receiptsDir, "backup-store-gone"), "mine": mine} {
		if err := os.Symlink(target, filepath.Join(also, name)); err != nil {
			t.Fatal(err)
		}
	}
	bkBackup(t, home)
	files := bkState(t, home).Files
	if _, ok := files["also/0/receipt"]; ok {
		t.Errorf("a receipt was sent through a link: %v", files)
	}
	if _, ok := files["also/0/mine"]; !ok {
		t.Errorf("the user's linked file was not sent: %v", files)
	}
}

// Codex review 8d994912: with the data folder in backup_also, a link in the receipts folder to a file elsewhere is not
// sent (the folder is TRACE's, whatever its entries name); and a link in a backup_also folder to a raw file is not sent
// again as an also/ copy.
func TestBackupAlsoLinksIntoAndOutOfTRACEsFolders(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	hq, _ := json.Marshal(home)
	bkConfig(t, home, to, `, "backup_also": [`+string(hq)+`]`) // the home, with the data folder in it
	raw := filepath.Join(t.TempDir(), "raw")
	mmWrite(t, filepath.Join(raw, "p", "s"), "abc")
	secret := filepath.Join(t.TempDir(), "secret.txt")
	mmWrite(t, secret, "never to leave")
	os.MkdirAll(filepath.Join(home, receiptsDir), 0o700)
	if err := os.Symlink(secret, filepath.Join(home, receiptsDir, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(raw, "p", "s"), filepath.Join(home, "transcript")); err != nil {
		t.Fatal(err)
	}
	bkBackup(t, home, "-archive", raw)
	files := bkState(t, home).Files
	for rel := range files {
		if strings.Contains(rel, receiptsDir) || rel == "also/0/transcript" {
			t.Errorf("sent %s: %v", rel, files)
		}
	}
	if _, ok := files["raw/p/s"]; !ok {
		t.Errorf("raw/p/s not sent: %v", files)
	}
}

// publish review ab1516c6: -archive a link to A; during the listing A is moved to B, another folder put at A, and the
// link pointed at B: the backup stops, never sending the other folder's files by A's path.
func TestBackupRawLinkFollowsTheMovedFolder(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	base := t.TempDir()
	a, b, link := filepath.Join(base, "a"), filepath.Join(base, "b"), filepath.Join(base, "raw")
	mmWrite(t, filepath.Join(a, "p", "s"), "A's")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	old := rawStep
	t.Cleanup(func() { rawStep = old })
	rawStep = func(stage string) {
		if stage != "recheck" {
			return
		}
		if err := os.Rename(a, b); err != nil {
			t.Fatal(err)
		}
		mmWrite(t, filepath.Join(a, "p", "s"), "another's, never to leave")
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(b, link); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := icRun(t, false, "", "backup", "-home", home, "-archive", link); err == nil {
		t.Error("the backup went on with the raw folder moved under its link")
	}
	if got, err := os.ReadFile(filepath.Join(to, backupHost(), "raw", "p", "s")); err == nil && string(got) != "A's" {
		t.Errorf("sent raw/p/s: %q", got)
	}
}

// publish review ab1516c6: a backup_also link to an abandoned snapshot's store.db is not sent.
func TestBackupAlsoLinkIntoASnapshot(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_also": [`+string(q)+`]`)
	snap := filepath.Join(home, "backup-store-legacy") // an empty mark: never removed, so it stays for the link
	mmWrite(t, filepath.Join(snap, snapshotMark), "")
	mmWrite(t, filepath.Join(snap, "store.db"), "a snapshot")
	if err := os.Symlink(filepath.Join(snap, "store.db"), filepath.Join(also, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	bkBackup(t, home)
	if _, ok := bkState(t, home).Files["also/0/notes.txt"]; ok {
		t.Error("a snapshot's store.db was sent through a link")
	}
}

// advise trace-253: where case is folded (the Mac), a backup_also link spelling BACKUP-STORE-legacy/STORE.DB reaches an
// abandoned snapshot's store.db: not sent either.
func TestBackupAlsoLinkIntoASnapshotInAnotherCase(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_also": [`+string(q)+`]`)
	snap := filepath.Join(home, "backup-store-legacy")
	mmWrite(t, filepath.Join(snap, snapshotMark), "")
	mmWrite(t, filepath.Join(snap, "store.db"), "a snapshot")
	upper := filepath.Join(home, "BACKUP-STORE-legacy", "STORE.DB")
	if _, err := os.Stat(upper); err != nil {
		t.Skip("this filesystem tells case apart")
	}
	if err := os.Symlink(upper, filepath.Join(also, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	bkBackup(t, home)
	if _, ok := bkState(t, home).Files["also/0/notes.txt"]; ok {
		t.Error("a snapshot's store.db was sent through a link in another case")
	}
}

// Codex review d508727e: where case is told apart, a user's STORE.DB beside a marked snapshot's store.db is another
// file, and is mirrored.
func TestBackupMirrorsAnotherCaseBesideASnapshot(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_also": [`+string(q)+`]`)
	snap := filepath.Join(home, "backup-store-legacy")
	mmWrite(t, filepath.Join(snap, snapshotMark), "")
	mmWrite(t, filepath.Join(snap, "store.db"), "a snapshot")
	mmWrite(t, filepath.Join(snap, "STORE.DB"), "the user's")
	if b, _ := os.ReadFile(filepath.Join(snap, "store.db")); string(b) != "a snapshot" {
		t.Skip("this filesystem folds case")
	}
	if err := os.Symlink(filepath.Join(snap, "STORE.DB"), filepath.Join(also, "mine.db")); err != nil {
		t.Fatal(err)
	}
	bkBackup(t, home)
	if _, ok := bkState(t, home).Files["also/0/mine.db"]; !ok {
		t.Error("the user's STORE.DB was left out")
	}
}

// publish review ac0eb7d0: a <data>/backup-store-* link to an unrelated folder is no snapshot folder (cleanup never
// takes one): a raw copy landing in that folder by its own path restores.
func TestRestoreIntoAFolderALinkedSnapshotNameNames(t *testing.T) {
	data, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(data, "backup-store-link")); err != nil {
		t.Fatal(err)
	}
	if err := rawInSnapshotFolders([]string{"raw/store.db"}, elsewhere, data); err != nil {
		t.Errorf("refused: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(data, "backup-store-real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rawInSnapshotFolders([]string{"raw/store.db"}, filepath.Join(data, "backup-store-real"), data); err == nil {
		t.Error("a real snapshot folder's store.db let through")
	}
}
