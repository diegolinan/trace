package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 253, criterion 4: backup -check of a store-only backup refuses a destination other than the one backup.json
// records, files recorded or not.
func TestBackupCheckStoreOnlyOtherDestination(t *testing.T) {
	bkNoSSH(t)
	a, b := t.TempDir(), t.TempDir()
	_, home := bkHome(t, b, "")
	bkBackup(t, home, "-archive", "") // B holds a valid store copy
	bkConfig(t, home, a, "")
	bkBackup(t, home, "-archive", "") // the record now names A
	if st := bkState(t, home); len(st.Files) != 0 || st.FilesTo == "" {
		t.Fatalf("not a store-only record: %+v", st)
	}
	bkConfig(t, home, b, "")
	if _, err := icRun(t, false, "", "backup", "-check", "-home", home); err == nil || !strings.Contains(err.Error(), "run trace backup first") {
		t.Errorf("-check of B against A's store-only record: %v", err)
	}
}

// Task 253, criterion 6: a name that is not valid UTF-8 cannot be kept in backup.json as it is, so -check would look
// for another name: the backup refuses it before sending anything, naming it.
func TestBackupRefusesInvalidUTF8Names(t *testing.T) {
	err := refuseBadNames([]string{"raw/p/ok", "raw/p/bad\xffname"})
	if err == nil || !strings.Contains(err.Error(), "UTF-8") || !strings.Contains(err.Error(), `bad\xffname`) {
		t.Errorf("invalid UTF-8 name: %v", err)
	}
}

// genuineSnapshot makes, in data, a snapshot folder as a run killed mid-backup leaves it: the mark holding a token and
// TRACE's receipt for it naming the same token (task 253).
func genuineSnapshot(t *testing.T, data, name string) string {
	t.Helper()
	dir := filepath.Join(data, name)
	token := "0123456789abcdef0123456789abcdef"
	mmWrite(t, filepath.Join(dir, snapshotMark), token)
	mmWrite(t, filepath.Join(data, receiptsDir, name), token)
	return dir
}

// Task 253, criterion 1: a backup deletes only a snapshot folder TRACE's receipt names with the token its mark holds; a
// mark planted with no receipt, an empty one (as a version before 253 left), or one whose token differs leaves the
// folder and the user's store.db in it.
func TestBackupDeletesOnlyReceiptedSnapshots(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome, cfg.Data = home, ""
	ours := genuineSnapshot(t, home, "backup-store-ours")
	mmWrite(t, filepath.Join(ours, "store.db.gz"), "an abandoned snapshot")
	planted := filepath.Join(home, "backup-store-planted")
	mmWrite(t, filepath.Join(planted, snapshotMark), "0123456789abcdef0123456789abcdef")
	mmWrite(t, filepath.Join(planted, "store.db"), "the user's")
	legacy := filepath.Join(home, "backup-store-legacy")
	mmWrite(t, filepath.Join(legacy, snapshotMark), "")
	mmWrite(t, filepath.Join(legacy, "store.db"), "the user's")
	other := genuineSnapshot(t, home, "backup-store-other")
	mmWrite(t, filepath.Join(other, snapshotMark), "fedcba9876543210fedcba9876543210")
	mmWrite(t, filepath.Join(other, "store.db"), "the user's")
	removeAbandonedSnapshots()
	if _, err := os.Stat(ours); err == nil {
		t.Error("a receipted abandoned snapshot was left")
	}
	if _, err := os.Stat(filepath.Join(home, receiptsDir, "backup-store-ours")); err == nil {
		t.Error("the removed snapshot's receipt was left")
	}
	for _, d := range []string{planted, legacy, other} {
		if b, err := os.ReadFile(filepath.Join(d, "store.db")); err != nil || string(b) != "the user's" {
			t.Errorf("%s: the user's store.db is %q %v", filepath.Base(d), b, err)
		}
	}
}

// Task 253, criterion 1: restore refuses, before writing, a raw copy that lands inside a backup-store-* folder of the
// data folder, so a crafted backup cannot plant a mark there; nor one on TRACE's receipts.
func TestRestoreRefusesARawCopyInASnapshotFolder(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	for _, name := range []string{"backup-store-x/" + snapshotMark, "BACKUP-STORE-y/store.db", receiptsDir + "/backup-store-z"} {
		mmWrite(t, filepath.Join(from, "raw", filepath.FromSlash(name)), "planted")
		fresh := filepath.Join(t.TempDir(), "h")
		if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh, "-archive", fresh); err == nil {
			t.Errorf("raw/%s: restored", name)
		}
		if _, err := os.Stat(filepath.Join(fresh, filepath.FromSlash(name))); err == nil {
			t.Errorf("raw/%s was written", name)
		}
		os.RemoveAll(filepath.Join(from, "raw", strings.Split(name, "/")[0]))
	}
}

// Task 253, criterion 2: cleanup never creates a missing mark (a receipted folder whose mark is gone stays as it is),
// and a run's own snapshot leaves neither its folder nor its receipt behind.
func TestSnapshotCleanupTakesOnlyAnExistingMark(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	gone := genuineSnapshot(t, home, "backup-store-gone")
	os.Remove(filepath.Join(gone, snapshotMark))
	mmWrite(t, filepath.Join(gone, "store.db"), "the user's")
	bkBackup(t, home)
	if _, err := os.Stat(filepath.Join(gone, snapshotMark)); err == nil {
		t.Error("cleanup made a mark that was not there")
	}
	if _, err := os.Stat(filepath.Join(gone, "store.db")); err != nil {
		t.Errorf("the folder whose mark was gone lost its store.db: %v", err)
	}
	found, _ := os.ReadDir(home)
	for _, f := range found {
		if strings.HasPrefix(f.Name(), "backup-store-") && f.Name() != "backup-store-gone" {
			t.Errorf("the run left its snapshot folder %s", f.Name())
		}
	}
	if left, _ := os.ReadDir(filepath.Join(home, receiptsDir)); len(left) != 1 {
		t.Errorf("receipts left: %v, want only backup-store-gone's", left)
	}
}

// Task 253, criterion 2: the folder is removed last as a folder only: a file put at its path stays.
func TestRemoveFolderOnlyKeepsAFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "backup-store-x")
	mmWrite(t, p, "a file put where the folder was")
	if err := removeFolderOnly(p); err == nil {
		t.Error("a file was removed as a folder")
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "a file put where the folder was" {
		t.Errorf("the file: %q %v", b, err)
	}
	os.Remove(p)
	os.Mkdir(p, 0o755)
	if err := removeFolderOnly(p); err != nil {
		t.Errorf("an empty folder: %v", err)
	}
}

// Task 253, criterion 3: names to send are checked against the copies already at the destination too: one apart from a
// kept copy only in case (or by a folder on the way) fails naming both; the same name passes; two old copies apart only
// in case, with nothing new among them, do not stop a backup that sends other names.
func TestBackupRefusesNamesApartInCaseFromKeptCopies(t *testing.T) {
	for _, c := range []struct {
		send, kept []string
		bad        bool
	}{
		{[]string{"raw/p/dos"}, []string{"raw/P/uno"}, true},
		{[]string{"raw/p/A"}, []string{"raw/p/a"}, true},
		{[]string{"raw/p/a"}, []string{"raw/p/a"}, false},
		{[]string{"raw/q/new"}, []string{"raw/X/1", "raw/x/2"}, false},
		{[]string{"raw/x/3"}, []string{"raw/X/1"}, true},
	} {
		err := refuseKeptCase(c.send, c.kept)
		if c.bad && (err == nil || !strings.Contains(err.Error(), c.send[0]) || !strings.Contains(err.Error(), c.kept[0])) {
			t.Errorf("send %v beside %v: %v, want both named", c.send, c.kept, err)
		}
		if !c.bad && err != nil {
			t.Errorf("send %v beside %v: %v", c.send, c.kept, err)
		}
	}
}

// Codex review 5530814e: a receipt that is not a token TRACE makes (empty, or anything but 32 hex digits) proves
// nothing: an empty receipt beside an empty legacy mark deletes nothing.
func TestSnapshotReceiptMustBeAToken(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome, cfg.Data = home, ""
	for _, token := range []string{"", "short", "0123456789ABCDEF0123456789ABCDEF"} {
		dir := filepath.Join(home, "backup-store-manual")
		mmWrite(t, filepath.Join(dir, snapshotMark), token)
		mmWrite(t, filepath.Join(dir, "store.db"), "the user's")
		mmWrite(t, filepath.Join(home, receiptsDir, "backup-store-manual"), token)
		removeAbandonedSnapshots()
		if _, err := os.Stat(filepath.Join(dir, "store.db")); err != nil {
			t.Errorf("receipt %q: the user's store.db went: %v", token, err)
		}
	}
}

// Codex review 5530814e: restore refuses only a snapshot's own names right in a backup-store-* folder of the data
// folder; a user's notes.txt there, or a file named backup-store-notes, restores as it was backed up.
func TestRestoreKeepsUserFilesNamedLikeSnapshots(t *testing.T) {
	keep := []string{"raw/backup-store-manual/notes.txt", "raw/backup-store-notes", "raw/backup-store-x/sub/store.db"}
	refuse := []string{"raw/backup-store-x/" + snapshotMark, "raw/BACKUP-STORE-y/STORE.DB.GZ"}
	data := t.TempDir()
	for _, rel := range keep {
		if err := rawInSnapshotFolders([]string{rel}, data, data); err != nil {
			t.Errorf("%s refused: %v", rel, err)
		}
	}
	for _, rel := range refuse {
		if err := rawInSnapshotFolders([]string{rel}, data, data); err == nil {
			t.Errorf("%s let through", rel)
		}
	}
}

// advise trace-253: with the folders there (a snapshot folder holding a folder named store.db), a user's file below
// that folder restores; the snapshot's own names right in an existing backup-store-* folder are still refused.
func TestRestoreKeepsUserFilesBelowExistingSnapshotFolders(t *testing.T) {
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, "backup-store-x", "store.db"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := rawInSnapshotFolders([]string{"raw/backup-store-x/store.db/notes.txt"}, data, data); err != nil {
		t.Errorf("a file below a folder named store.db refused: %v", err)
	}
	for _, rel := range []string{"raw/backup-store-x/" + snapshotMark, "raw/backup-store-x/store.db-wal"} {
		if err := rawInSnapshotFolders([]string{rel}, data, data); err == nil {
			t.Errorf("%s let through", rel)
		}
	}
}

// advise trace-253, Codex review f3697b3b: a failed snapshot removes only the files it made, as it made them: a
// store.db.gz that was there before it wrote stays, a store.db it made goes, and one that replaced its own stays.
func TestFailedSnapshotKeepsWhatWasThere(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "backup-store-x")
	mmWrite(t, filepath.Join(dir, "store.db.gz"), "was there")
	s := &snapshot{dir: dir, name: "backup-store-x", root: openSameDir(dir)}
	if s.root == nil {
		t.Fatal("cannot open the folder")
	}
	if _, err := s.create("store.db.gz", os.O_WRONLY); err == nil {
		t.Fatal("create took a file that was there")
	}
	for _, name := range []string{"store.db", "store.db-wal"} {
		f, err := s.create(name, os.O_WRONLY)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	// renamed aside, not removed: a freed file id could come back for the replacement
	if err := os.Rename(filepath.Join(dir, "store.db-wal"), filepath.Join(t.TempDir(), "aside")); err != nil {
		t.Fatal(err)
	}
	mmWrite(t, filepath.Join(dir, "store.db-wal"), "another writer's")
	removeSnapshot(s)
	for name, want := range map[string]string{"store.db.gz": "was there", "store.db-wal": "another writer's"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "store.db")); err == nil {
		t.Error("the run's own store.db was left")
	}
}

// Codex advise trace-253: a mark the run did not make (it was there, so markWith failed) is never removed by the
// run's cleanup, and neither is a store.db.gz that appears before the run makes its own.
func TestFailedSnapshotKeepsAMarkItDidNotMake(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "backup-store-x")
	mmWrite(t, filepath.Join(dir, snapshotMark), "someone's")
	s := &snapshot{dir: dir, name: "backup-store-x", root: openSameDir(dir)}
	if s.root == nil {
		t.Fatal("cannot open the folder")
	}
	if err := s.markWith("0123456789abcdef0123456789abcdef"); err == nil {
		t.Fatal("markWith took a mark that was there")
	}
	db, err := s.create("store.db", os.O_WRONLY) // the run's own, so gzip gets as far as making the gz (Codex review fce0ca15)
	if err != nil {
		t.Fatal(err)
	}
	db.WriteString("copy")
	db.Close()
	mmWrite(t, filepath.Join(dir, "store.db.gz"), "appeared")
	if err := s.gzip(); !errors.Is(err, fs.ErrExist) {
		t.Errorf("gzip over a store.db.gz that was there: %v, want it refused as there", err)
	}
	removeSnapshot(s)
	for name, want := range map[string]string{snapshotMark: "someone's", "store.db.gz": "appeared"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
}

// Codex review f3697b3b: a receipt that is the mark itself, by a hard link, proves nothing: the user's store.db stays.
func TestSnapshotReceiptMustBeItsOwnFile(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome, cfg.Data = home, ""
	dir := filepath.Join(home, "backup-store-manual")
	mmWrite(t, filepath.Join(dir, snapshotMark), "0123456789abcdef0123456789abcdef")
	mmWrite(t, filepath.Join(dir, "store.db"), "the user's")
	os.MkdirAll(filepath.Join(home, receiptsDir), 0o700)
	if err := os.Link(filepath.Join(dir, snapshotMark), filepath.Join(home, receiptsDir, "backup-store-manual")); err != nil {
		t.Skip("no hard links here:", err)
	}
	removeAbandonedSnapshots()
	if _, err := os.Stat(filepath.Join(dir, "store.db")); err != nil {
		t.Errorf("the user's store.db went: %v", err)
	}
}

// advise trace-253: a run's own store.db left empty (the folder swapped during the vacuum and put back) is never
// compressed, and a store.db.gz replaced since it was made is never sent.
func TestSnapshotUsesOnlyItsOwnNonEmptyFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "backup-store-x")
	os.MkdirAll(dir, 0o700)
	s := &snapshot{dir: dir, name: "backup-store-x", root: openSameDir(dir)}
	f, err := s.create("store.db", os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := s.gzip(); err == nil {
		t.Error("an empty store.db was compressed")
	}
	if f, err = s.create("store.db.gz", os.O_WRONLY); err != nil {
		t.Fatal(err)
	}
	f.WriteString("ours")
	f.Close()
	if err := os.Rename(filepath.Join(dir, "store.db.gz"), filepath.Join(t.TempDir(), "aside")); err != nil {
		t.Fatal(err)
	}
	mmWrite(t, filepath.Join(dir, "store.db.gz"), "another's")
	if _, err := s.openOwn("store.db.gz", true); err == nil {
		t.Error("a replaced store.db.gz was taken as the run's")
	}
	s.root.Close()
}

// Codex advise trace-253: a name that is not valid UTF-8 is never recorded as unsent; a valid one beside it is.
func TestMarkUnsentSkipsInvalidUTF8(t *testing.T) {
	sent := map[string]sentStamp{}
	markUnsent(map[string]listed{"raw/bad\xffname": {}, "raw/ok": {}}, sent)
	if _, ok := sent["raw/ok"]; !ok || len(sent) != 1 {
		t.Errorf("sent: %v", sent)
	}
}

// Codex review fce0ca15: a receipt put in place of the one written is not removed by the cleanup; the one written is.
func TestDropReceiptOnlyTheOneWritten(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome, cfg.Data = home, ""
	id, err := writeReceipt("backup-store-x", "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	p := receiptPath("backup-store-x")
	if err := os.Rename(p, filepath.Join(t.TempDir(), "aside")); err != nil {
		t.Fatal(err)
	}
	mmWrite(t, p, "another's")
	dropReceipt("backup-store-x", id)
	if b, err := os.ReadFile(p); err != nil || string(b) != "another's" {
		t.Errorf("the receipt put in place: %q %v", b, err)
	}
	os.Remove(p)
	id, _ = writeReceipt("backup-store-x", "0123456789abcdef0123456789abcdef")
	dropReceipt("backup-store-x", id)
	if _, err := os.Stat(p); err == nil {
		t.Error("the receipt written was left")
	}
}

// publish review of v0.3.127: a kept copy whose first folder differs only in case (RAW/p/A, ALSO/0/x) is still checked
// against the names to send.
func TestKeptCopiesWithTheirFirstFolderInAnotherCase(t *testing.T) {
	for _, c := range [][2]string{{"raw/p/a", "RAW/p/A"}, {"also/0/x", "ALSO/0/X"}} {
		kept := matching(map[string]int64{c[1]: 1, "store/trace-2026-12-28-1200.db.gz": 1}, keptCopy)
		if err := refuseKeptCase([]string{c[0]}, kept); err == nil {
			t.Errorf("%s beside %s: not refused (kept %v)", c[0], c[1], kept)
		}
	}
}
