package main

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC I8b, task 267 (decision #201): a -db naming another store (28/12: a copy of another project's store, read with
// show) imports nothing on its own and never writes the home's raw copies; import asks for -archive, and an -archive
// given, "" included, is where the copies go.
func TestOtherStoreImportsNothingUnasked(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "first words")))
	tkTrace(t, root, "import")
	tkWrite(t, root, "s1.jsonl", mutLines(mutUser("u1", 0, "first words"), mutUser("u2", 1, "second words")))
	home := filepath.Join(root, "trace", "raw", "C--work-acme", "s1.jsonl.gz")
	before, err := os.ReadFile(home)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "other", "trace.db")
	os.MkdirAll(filepath.Dir(other), 0o755)
	// no store there: the search errors (task 277) and imports nothing
	if out, _, code := runTrace(t, root, "", nil, "search", "-db", other, "second"); code == 0 || strings.Contains(out, "second") {
		t.Errorf("a search of a store not there: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Errorf("a search made the store: %v", err) // review c44e35fa13934e09
	}
	_, errOut, code := runTrace(t, root, "", nil, "import", "-db", other)
	if code == 0 || !strings.Contains(errOut, "-archive") {
		t.Errorf("import of another store with no -archive: exit %d\n%s", code, errOut)
	}
	if after, _ := os.ReadFile(home); !bytes.Equal(before, after) {
		t.Errorf("another store rewrote the home's raw copy: %d bytes before, %d after", len(before), len(after))
	}
	if _, err := os.Stat(filepath.Join(root, "other", "raw")); !os.IsNotExist(err) {
		t.Errorf("a raw folder was made beside another store with no -archive: %v", err)
	}
	named := filepath.Join(root, "named")
	tkTrace(t, root, "import", "-db", other, "-archive", named)
	if _, err := os.Stat(filepath.Join(named, "C--work-acme", "s1.jsonl.gz")); err != nil {
		t.Errorf("the copies did not go to the -archive given: %v", err)
	}
	tkTrace(t, root, "import", "-db", filepath.Join(root, "third", "trace.db"), "-archive", "") // none, on purpose
	if _, err := os.Stat(filepath.Join(root, "third", "raw")); !os.IsNotExist(err) {
		t.Errorf("-archive \"\" made a raw folder: %v", err)
	}
	if after, _ := os.ReadFile(home); !bytes.Equal(before, after) { // nor fell back to the home's (review aa2d78427ed1ac7b)
		t.Errorf("-archive \"\" wrote the home's raw copy: %d bytes before, %d after", len(before), len(after))
	}
}

// The home's own store, given with -db in another spelling (/ for \ on Windows), is the home's: its copies stay in
// <data>/raw (the regression of the first try at task 267).
func TestHomeStoreInAnotherSpellingIsTheHome(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "first words")))
	tkTrace(t, root, "import")
	home := filepath.Join(root, "trace", "raw", "C--work-acme", "s1.jsonl.gz")
	before, err := os.ReadFile(home)
	if err != nil {
		t.Fatal(err)
	}
	tkWrite(t, root, "s1.jsonl", mutLines(mutUser("u1", 0, "first words"), mutUser("u2", 1, "second words")))
	tkTrace(t, root, "import", "-db", filepath.ToSlash(filepath.Join(root, "trace"))+"/./trace.db")
	if after, _ := os.ReadFile(home); len(after) <= len(before) || !bytes.Equal(after[:len(before)], before) {
		t.Errorf("the home's store by another spelling did not append to its copy: %d bytes before, %d after", len(before), len(after))
	}
	// a .. may follow a link to another folder (Codex review daea4015e66cde37): never taken for the home's store
	if _, errOut, code := runTrace(t, root, "", nil, "import", "-db", filepath.Join(root, "x")+"/../trace/trace.db"); code == 0 || !strings.Contains(errOut, "-archive") {
		t.Errorf("import -db <x>/../trace/trace.db: exit %d\n%s", code, errOut)
	}
}

// A hook run on another store starts no detached import or backup, which would only be refused (Codex, advise
// trace-267-s2 and review 34f73e5bb55c7320); its install's first import imports nothing either.
func TestOtherStoreHookStartsNoImport(t *testing.T) {
	smKeepCfg(t)
	home := t.TempDir()
	oldHome, oldImport, oldBackup, oldIn := activeHome, spawnImport, spawnBackup, os.Stdin
	t.Cleanup(func() { activeHome, spawnImport, spawnBackup, os.Stdin = oldHome, oldImport, oldBackup, oldIn })
	started := 0
	spawnImport = func([]string, string) error { started++; return nil }
	spawnBackup = func([]string) error { started++; return nil }
	in := filepath.Join(t.TempDir(), "in.json")
	mmWrite(t, in, `{"hook_event_name":"Stop","session_id":"s","cwd":"`+filepath.ToSlash(home)+`"}`)
	f, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	os.Stdin = f
	other := filepath.Join(t.TempDir(), "trace.db")
	o, err := parseArgs("hook", []string{"-home", home, "-db", other})
	if err != nil {
		t.Fatal(err)
	}
	cfg.BackupTo = t.TempDir() // a backup is due: never made
	runHook(o)
	if started != 0 {
		t.Errorf("a hook on another store started %d detached imports or backups", started)
	}
	// task 278: with -archive given too, no backup is woken (its import may run: the archive was chosen)
	backups := 0
	spawnBackup = func([]string) error { backups++; return nil }
	f.Seek(0, 0)
	o2, err := parseArgs("hook", []string{"-home", home, "-db", other, "-archive", t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	cfg.BackupTo = t.TempDir() // parseArgs read config.json again (review 44d13d469c9c56f2)
	runHook(o2)
	if backups != 0 {
		t.Errorf("a hook on another store with -archive started %d backups", backups)
	}
	if _, err := os.Stat(other + ".backup.lock"); !os.IsNotExist(err) {
		t.Errorf("the backup lock was touched: %v", err)
	}
	if err := o.firstImport("", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Errorf("install's first import into another store opened it: %v", err)
	}
}

// Backup and restore of another store ask for -archive before anything is read or sent.
func TestBackupAndRestoreOfAnotherStoreAskForArchive(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	root, home := bkHome(t, to, "")
	other := filepath.Join(root, "shared", "trace.db")
	mmWrite(t, filepath.Join(root, "shared", "raw", "private.txt"), "not TRACE's")
	db, err := os.ReadFile(filepath.Join(home, "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, db, 0o644); err != nil {
		t.Fatal(err)
	}
	// task 278: a backup of another store is refused whatever -archive says, and the home's backup.json and saved
	// copies stay as they were
	bkBackup(t, home)
	state, err := os.ReadFile(filepath.Join(home, "backup.json")) // icRun restores activeHome: name the file (publish review 8816e36bd3d7)
	if err != nil {
		t.Fatal(err)
	}
	sent := bkTree(t, to)
	for _, args := range [][]string{
		{"backup", "-home", home, "-db", other},
		{"backup", "-home", home, "-db", other, "-archive", ""},
		{"backup", "-home", home, "-db", other, "-archive", filepath.Join(root, "shared", "raw")},
		{"backup", "-check", "-home", home, "-db", other, "-archive", ""},
		{"backup", "-adopt", "-home", home, "-db", other},
	} {
		if out, err := icRun(t, false, "", args...); err == nil || !strings.Contains(err.Error(), "home of its own") {
			t.Errorf("%s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	if now, err := os.ReadFile(filepath.Join(home, "backup.json")); err != nil || !bytes.Equal(state, now) {
		t.Errorf("the home's backup.json changed:\n%s\n%s", state, now)
	}
	if now := bkTree(t, to); !maps.Equal(sent, now) {
		t.Errorf("the destination changed: %v, then %v", sent, now)
	}
	for _, args := range [][]string{
		{"restore", "-home", home, "-db", other},
		{"restore", "-home", home, "-db", other, "-from", to},
	} {
		if out, err := icRun(t, false, "", args...); err == nil || !strings.Contains(err.Error(), "-archive") {
			t.Errorf("%s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	filepath.Walk(to, func(p string, i os.FileInfo, err error) error {
		if err == nil && i.Name() == "private.txt" {
			t.Errorf("the raw folder beside another store was sent: %s", p)
		}
		return nil
	})
}
