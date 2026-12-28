package main

import (
	"compress/gzip"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Task 252, criterion 4: backup -check with no backup.json fails and says so, instead of checking the mirror
// against no records and passing.
func TestBackupCheckWithoutState(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	if err := os.Remove(filepath.Join(home, "backup.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := icRun(t, false, "", "backup", "-check", "-home", home); err == nil || !strings.Contains(err.Error(), "backup.json") {
		t.Errorf("-check with no backup.json: %v", err)
	}
}

// Task 252, criterion 1: a clock set back, or a second run in the same minute, still names the copy after the earlier
// ones, so restore -from and backup -check, which take the last by name, take it.
func TestCopyNameAfterClockBack(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse("2006-01-02-1504", s); return v }
	old := []string{"store/trace-2026-12-27-0900.db.gz", "store/trace-2026-12-28-1316.db.gz"}
	for _, c := range []struct{ now, want string }{
		{"2026-12-28-1400", "store/trace-2026-12-28-1400.db.gz"}, // clock right: its own minute
		{"2026-12-28-1316", "store/trace-2026-12-28-1317.db.gz"}, // same minute
		{"2026-01-01-0000", "store/trace-2026-12-28-1317.db.gz"}, // clock set back
		{"2026-12-28-2359", "store/trace-2026-12-28-2359.db.gz"},
	} {
		got, _ := copyName(at(c.now), old)
		if got != c.want {
			t.Errorf("copyName(%s) = %s, want %s", c.now, got, c.want)
		}
		if all := append(slices.Clone(old), got); slices.Max(all) != got || !isStoreCopy(got) {
			t.Errorf("%s does not sort last or is not a store copy", got)
		}
	}
	if got, _ := copyName(at("2026-12-28-1316"), nil); got != "store/trace-2026-12-28-1316.db.gz" {
		t.Errorf("first copy: %s", got)
	}
}

// Task 252, criterion 8: restore -from fails before writing anything when -archive overlaps the backup's host
// folder (is it, lies inside, or holds it) or the store's folder lies inside it; a store beside the host folder is fine.
func TestRestoreIntoTheBackupRefused(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	before := bkTree(t, to)
	for name, args := range map[string][]string{
		"home inside":    {"-home", filepath.Join(from, "h")},
		"archive inside": {"-home", filepath.Join(t.TempDir(), "h"), "-archive", filepath.Join(from, "raw")},
		"archive is it":  {"-home", filepath.Join(t.TempDir(), "h"), "-archive", from},
		"archive holds":  {"-home", filepath.Join(t.TempDir(), "h"), "-archive", to},
	} {
		if _, err := icRun(t, false, "", append([]string{"restore", "-from", from}, args...)...); err == nil || !strings.Contains(err.Error(), "overlap") {
			t.Errorf("%s: %v", name, err)
		}
		if after := bkTree(t, to); !maps.Equal(before, after) {
			t.Fatalf("%s: the backup folder changed", name)
		}
	}
	beside := filepath.Join(t.TempDir(), "raw")
	if out, err := icRun(t, false, "", "restore", "-from", from, "-home", to, "-archive", beside); err != nil {
		t.Errorf("a store beside the host folder: %v\n%s", err, out)
	}
}

// Task 252, criterion 9: restore never replaces a raw file already there. The same bytes are left as they are; other
// bytes fail the restore, naming the file, with no store written; a file that appears between the check and the write
// is not replaced either.
func TestRestoreKeepsRawFilesThere(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	restore := func(fresh string) error {
		_, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh)
		return err
	}
	same := filepath.Join(t.TempDir(), "h")
	mmWrite(t, filepath.Join(same, "raw", "p", "s"), "abc")
	if err := restore(same); err != nil {
		t.Errorf("same bytes there: %v", err)
	}
	for name, setup := range map[string]func(fresh string){
		"other bytes": func(fresh string) { mmWrite(t, filepath.Join(fresh, "raw", "p", "s"), "mine") },
		"appears later": func(fresh string) {
			beforeRawWrite = func(rel string) {
				if filepath.ToSlash(rel) == "p/s" {
					mmWrite(t, filepath.Join(fresh, "raw", "p", "s"), "mine")
				}
			}
		},
	} {
		fresh := filepath.Join(t.TempDir(), "h")
		setup(fresh)
		err := restore(fresh)
		beforeRawWrite = func(string) {}
		if err == nil || !strings.Contains(err.Error(), "raw/p/s") || !strings.Contains(err.Error(), "not replaced") {
			t.Errorf("%s: %v", name, err)
		}
		if b, _ := os.ReadFile(filepath.Join(fresh, "raw", "p", "s")); string(b) != "mine" {
			t.Errorf("%s: the file there became %q", name, b)
		}
		if _, err := os.Stat(filepath.Join(fresh, "trace.db")); err == nil {
			t.Errorf("%s: a store was written", name)
		}
	}
}

// Task 252, criterion 9: the restored store is checked as an intact SQLite database before it lands, not only as gzip:
// a copy that gunzips to garbage, or to nothing, leaves no store.
func TestRestoreRefusesABrokenStoreCopy(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	newest := bkCopies(from)
	last := newest[len(newest)-1]
	for name, body := range map[string]string{"garbage": "not a database, just text long enough", "empty": ""} {
		var b strings.Builder
		zw := gzip.NewWriter(&b)
		zw.Write([]byte(body))
		zw.Close()
		mmWrite(t, last, b.String())
		fresh := filepath.Join(t.TempDir(), "h")
		if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh); err == nil {
			t.Errorf("%s: restore succeeded", name)
		}
		if left, _ := os.ReadDir(fresh); slices.ContainsFunc(left, func(e os.DirEntry) bool { return e.Name() != "raw" }) {
			t.Errorf("%s: left %v", name, left)
		}
	}
}

// Task 252, criterion 2: two hooks that both find the 2-hour cooldown over start one backup: the one that takes the
// lock second sees the cooldown the first set, checked again under the lock.
func TestWakeBackupTwoHooksStartOne(t *testing.T) {
	bkNoSSH(t)
	smKeepCfg(t)
	home := t.TempDir()
	oldSpawn, oldHook := spawnBackup, beforeWakeLock
	t.Cleanup(func() { spawnBackup, beforeWakeLock = oldSpawn, oldHook })
	spawned := 0
	spawnBackup = func([]string) error { spawned++; return nil }
	cfg.BackupTo = t.TempDir()
	dbPath := filepath.Join(home, "trace.db")
	mmWrite(t, dbPath+".backup.lock", "")
	old := time.Now().Add(-3 * time.Hour)
	os.Chtimes(dbPath+".backup.lock", old, old)
	beforeWakeLock = func() { // the second hook runs whole while the first is between its check and the lock
		beforeWakeLock = func() {}
		wakeBackup(dbPath, nil, time.Now())
	}
	wakeBackup(dbPath, nil, time.Now())
	if spawned != 1 {
		t.Errorf("%d backups started, want 1", spawned)
	}
}

// Task 252, criterion 6 (review b0b45fa5): a raw folder missing when the backup looks at it and made before a
// backup_also folder holding it is walked stops the backup, with no success recorded: its files would go as also/ copies,
// past the raw checks.
func TestBackupStopsWhenRawAppearsMidRun(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_also": [`+string(q)+`]`)
	raw := filepath.Join(also, "raw")
	old := rawStep
	t.Cleanup(func() { rawStep = old })
	rawStep = func(stage string) {
		if stage == "listed" {
			mmWrite(t, filepath.Join(raw, "p", "s"), "abc")
		}
	}
	if _, err := icRun(t, false, "", "backup", "-home", home, "-archive", raw); err == nil || !strings.Contains(err.Error(), "raw folder") {
		t.Errorf("raw made mid-run: %v", err)
	}
	if st := bkState(t, home); st.LastSuccess != "" {
		t.Errorf("success recorded: %+v", st)
	}
}

// Codex review c361400b: a SQLite file left beside a missing store (a WAL, a journal) would be applied to the restored
// store when it opens, so restore refuses before writing anything.
func TestRestoreRefusesStoreSidecars(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	for _, side := range []string{"-wal", "-shm", "-journal"} {
		fresh := filepath.Join(t.TempDir(), "h")
		mmWrite(t, filepath.Join(fresh, "trace.db"+side), "old pages")
		if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh); err == nil || !strings.Contains(err.Error(), "trace.db"+side) {
			t.Errorf("%s: %v", side, err)
		}
		if _, err := os.Stat(filepath.Join(fresh, "raw")); err == nil {
			t.Errorf("%s: raw copies were written", side)
		}
	}
}

// Codex review c361400b: backup -check refuses a store copy that gunzips to nothing, as restore does.
func TestBackupCheckRefusesAnEmptyStoreCopy(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	copies := bkCopies(filepath.Join(to, backupHost()))
	var b strings.Builder
	zw := gzip.NewWriter(&b)
	zw.Close()
	mmWrite(t, copies[len(copies)-1], b.String())
	if _, err := icRun(t, false, "", "backup", "-check", "-home", home); err == nil {
		t.Error("-check passed an empty store copy")
	}
}

// Codex review c361400b: a newest copy dated 9999-12-31 23:59 leaves no later name: the backup fails instead of
// publishing a copy restore and -check would not see, or pruning the last one they do.
func TestCopyNameAtTheEndOfTime(t *testing.T) {
	if name, err := copyName(time.Now(), []string{"store/trace-9999-12-31-2359.db.gz"}); err == nil {
		t.Errorf("named %s past the year 9999", name)
	}
}

// Codex review c53026b7: with -archive at the home, a backup holding raw/trace.db-wal would put an unrelated WAL
// beside the restored store; restore refuses a raw copy landing on the store or its SQLite files, and no store lands.
func TestRestoreRefusesARawCopyOnTheStore(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	// Codex review 88df5f46: config.json too, and the store's name apart only in case
	for _, name := range []string{"trace.db-wal", "trace.db", "config.json", "TRACE.DB"} {
		mmWrite(t, filepath.Join(from, "raw", name), "pages")
		fresh := filepath.Join(t.TempDir(), "h")
		if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh, "-archive", fresh); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(fresh, name)); err == nil {
			t.Errorf("%s was written", name)
		}
		os.Remove(filepath.Join(from, "raw", name))
	}
}

// Codex review c53026b7: backup -adopt with no backup.json has nothing to adopt and fails, instead of writing an empty
// one that -check would then pass.
func TestBackupAdoptWithoutState(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	if _, err := icRun(t, false, "", "backup", "-adopt", "-home", home); err == nil {
		t.Error("-adopt with no backup.json succeeded")
	}
	if _, err := os.Stat(filepath.Join(home, "backup.json")); err == nil {
		t.Error("-adopt wrote a backup.json")
	}
}

// Codex review 531cd471: a raw copy below a kept file (raw/config.json/child) would make it a folder: refused too.
func TestRestoreRefusesARawCopyBelowAKeptFile(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	mmWrite(t, filepath.Join(from, "raw", "config.json", "child"), "x")
	fresh := filepath.Join(t.TempDir(), "h")
	if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh, "-archive", fresh); err == nil || !strings.Contains(err.Error(), "config.json") {
		t.Errorf("raw/config.json/child: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fresh, "config.json")); err == nil {
		t.Error("config.json was made")
	}
}

// Codex review 531cd471: a backup.json of {} or null records nothing: -check and -adopt refuse it as they refuse none.
func TestBackupCheckAndAdoptRefuseAnEmptyState(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	for _, body := range []string{"{}", "null"} {
		mmWrite(t, filepath.Join(home, "backup.json"), body)
		for _, flag := range []string{"-check", "-adopt"} {
			if _, err := icRun(t, false, "", "backup", flag, "-home", home); err == nil {
				t.Errorf("%s over %s succeeded", flag, body)
			}
		}
	}
}

// Codex review 386d5310: a raw copy on a folder a kept file lies in (-archive above the home, raw/<home>) would put a
// file where the store's folder goes: refused, and nothing written.
func TestRestoreRefusesARawCopyOnTheHomeFolder(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	mmWrite(t, filepath.Join(from, "raw", "fresh"), "x")
	work := t.TempDir()
	if _, err := icRun(t, false, "", "restore", "-from", from, "-home", filepath.Join(work, "fresh"), "-archive", work); err == nil || !strings.Contains(err.Error(), "raw/fresh") {
		t.Errorf("raw/fresh: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "fresh")); err == nil {
		t.Error("fresh was written")
	}
}

// Codex review 386d5310: a kept file that is a link leading nowhere cannot be told by where it leads: restore refuses.
func TestRestoreRefusesADanglingKeptLink(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	fresh := filepath.Join(t.TempDir(), "h")
	os.MkdirAll(fresh, 0o755)
	if err := os.Symlink(filepath.Join(fresh, "raw", "settings.json"), filepath.Join(fresh, "config.json")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh); err == nil || !strings.Contains(err.Error(), "config.json") {
		t.Errorf("dangling config.json link: %v", err)
	}
}

// Codex review 146b2ca9: a store in a folder whose name holds a URI character (# here; ? on Unix) is opened as that
// file, not as the part before it: restore's check reads the copy it is about to place.
func TestStoreInAFolderWithURICharacters(t *testing.T) {
	src := filepath.Join(t.TempDir(), "trace.db")
	db, err := openDB(src)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	dir := filepath.Join(t.TempDir(), "p#q%25r")
	os.MkdirAll(dir, 0o755)
	b, _ := os.ReadFile(src)
	mmWrite(t, filepath.Join(dir, "trace.db"), string(b))
	if err := integrity(filepath.Join(dir, "trace.db")); err != nil {
		t.Errorf("integrity in %s: %v", dir, err)
	}
	mmWrite(t, filepath.Join(dir, "broken.db"), "not a database, long enough to be read as one")
	if err := integrity(filepath.Join(dir, "broken.db")); err == nil {
		t.Error("a broken copy in that folder passed")
	}
}

// Codex reviews 146b2ca9, 06ea799a: a restore killed between linking a raw copy and removing its staging name leaves the
// copy with a second name. Nothing tells it from the user's own hard link, so the retry removes nothing: it fails
// saying which file to remove, and once removed the retry succeeds.
func TestRestoreRetryAfterAStagingLinkLeft(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	mmWrite(t, filepath.Join(home, "raw", "p", "s"), "abc")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	fresh := filepath.Join(t.TempDir(), "h")
	mmWrite(t, filepath.Join(fresh, "raw", "p", "s"), "abc")
	stale := filepath.Join(fresh, "raw", "p", ".trace-0123456789abcdef.tmp")
	if err := os.Link(filepath.Join(fresh, "raw", "p", "s"), stale); err != nil {
		t.Skip("no hard links here:", err)
	}
	if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh); err == nil || !strings.Contains(err.Error(), ".trace-*.tmp") {
		t.Errorf("retry with a second name: %v", err)
	}
	for _, p := range []string{stale, filepath.Join(fresh, "raw", "p", "s")} {
		if b, err := os.ReadFile(p); err != nil || string(b) != "abc" {
			t.Errorf("%s: %q %v, want it kept", p, b, err)
		}
	}
	os.Remove(stale)
	if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh); err != nil {
		t.Errorf("retry once removed: %v", err)
	}
}

// Codex review 146b2ca9 (advise trace-252): a folder reached by another name that no resolving undoes (a bind mount)
// is told by identity. A link, not resolved here, stands for that alias.
func TestEntryIDsTellAnAliasedFolder(t *testing.T) {
	home, other := t.TempDir(), t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(home, alias); err != nil {
		t.Skip("no symlinks here:", err)
	}
	ids := entryIDs{}
	store := ids.of(filepath.Join(home, "trace.db"))
	for _, c := range []struct {
		p    string
		want bool
	}{
		{filepath.Join(alias, "trace.db"), true},
		{filepath.Join(alias, "TRACE.DB"), true},
		{filepath.Join(alias, "trace.db", "child"), true},
		{filepath.Join(alias, "notes.md"), false},
		{filepath.Join(other, "trace.db"), false},
	} {
		if got := sameOrBelow(ids.of(c.p), store); got != c.want {
			t.Errorf("%s: %v, want %v", c.p, got, c.want)
		}
	}
	// raw/<home> through an alias of the home's parent: the home is that path, so the store lies below it
	up := filepath.Join(t.TempDir(), "up")
	if err := os.Symlink(filepath.Dir(home), up); err != nil {
		t.Fatal(err)
	}
	if !sameOrBelow(store, ids.of(filepath.Join(up, filepath.Base(home)))) {
		t.Error("the store is not below its home reached through an alias of the home's parent")
	}
	// a home not made yet, its config.json reached through that alias (Codex review 06ea799a)
	conf := filepath.Join(filepath.Dir(home), "fresh", "config.json")
	if !sameOrBelow(ids.of(filepath.Join(up, "fresh", "config.json")), ids.of(conf)) {
		t.Error("a missing home's config.json through an alias is not told as it")
	}
	if sameOrBelow(ids.of(filepath.Join(up, "fresh", "notes.md")), ids.of(conf)) {
		t.Error("another name in the missing home is told as its config.json")
	}
}

// Codex review 8d8c18b8: a raw copy whose own name looks like a staging name, already there with the same bytes, is
// kept: the staging cleanup never takes the copy itself for a leftover.
func TestRestoreKeepsACopyNamedLikeStaging(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	from := filepath.Join(to, backupHost())
	name := ".trace-0123456789abcdef.tmp"
	mmWrite(t, filepath.Join(from, "raw", "p", name), "mine")
	fresh := filepath.Join(t.TempDir(), "h")
	mmWrite(t, filepath.Join(fresh, "raw", "p", name), "mine")
	if _, err := icRun(t, false, "", "restore", "-from", from, "-home", fresh); err != nil {
		t.Errorf("restore: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(fresh, "raw", "p", name)); err != nil || string(b) != "mine" {
		t.Errorf("the copy there: %q %v", b, err)
	}
}

// Codex review fab6e7e1: -db ending in a separator names a folder, not a store file: refused before anything is done.
func TestRestoreRefusesADBPathEndingInASeparator(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	db := filepath.Join(t.TempDir(), "new-store") + string(filepath.Separator)
	if _, err := icRun(t, false, "", "restore", "-from", filepath.Join(to, backupHost()), "-home", filepath.Join(t.TempDir(), "h"), "-db", db); err == nil {
		t.Errorf("-db %s: restored", db)
	}
	if _, err := os.Stat(filepath.Clean(db)); err == nil {
		t.Errorf("%s was made", filepath.Clean(db))
	}
}

// Codex review 8fbf0522: -db on or inside the home's config.json, or ending in . or .., is refused before anything is
// done: the store would take the settings' place, or land at a name the path does not say.
func TestRestoreRefusesADBPathOnTheSettings(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	bkBackup(t, home)
	fresh := filepath.Join(t.TempDir(), "h")
	for _, db := range []string{
		filepath.Join(fresh, "config.json"),
		filepath.Join(fresh, "config.json", "store.db"),
		filepath.Join(t.TempDir(), "new-store") + string(filepath.Separator) + ".",
	} {
		if _, err := icRun(t, false, "", "restore", "-from", filepath.Join(to, backupHost()), "-home", fresh, "-db", db); err == nil {
			t.Errorf("-db %s: restored", db)
		}
		if _, err := os.Stat(filepath.Join(fresh, "config.json")); err == nil {
			t.Fatalf("-db %s: config.json was made", db)
		}
	}
}
