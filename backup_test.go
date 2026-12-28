package main

import (
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSSH stands in for ssh when this test binary runs under the name ssh (bkFake): it logs its arguments, refuses
// any call without BatchMode, ConnectTimeout and -- before the host, refuses every host but backup.invalid as a
// refused login does, and runs the remote command in a real sh inside FAKE_SSH_HOME, so quoting is the shell's.
func fakeSSH(args []string) int {
	if f, err := os.OpenFile(os.Getenv("FAKE_SSH_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		json.NewEncoder(f).Encode(args)
		f.Close()
	}
	if len(args) != 7 || strings.Join(args[:5], " ") != "-o BatchMode=yes -o ConnectTimeout=15 --" {
		fmt.Fprintln(os.Stderr, "fake ssh: arguments not as required:", args)
		return 255
	}
	if args[5] != "backup.invalid" {
		fmt.Fprintln(os.Stderr, args[5]+": Permission denied (publickey).")
		return 255
	}
	cmd := exec.Command(os.Getenv("FAKE_SSH_SH"), "-c", args[6])
	cmd.Dir = os.Getenv("FAKE_SSH_HOME")
	cmd.Env = append(os.Environ(), "PATH="+os.Getenv("FAKE_SSH_PATH"))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	var ee *exec.ExitError
	if err := cmd.Run(); errors.As(err, &ee) {
		return ee.ExitCode()
	} else if err != nil {
		return 255
	}
	return 0
}

// bkPath is PATH as the suite started, where bkFake finds a real sh for the fake's remote shell.
var bkPath = os.Getenv("PATH")

// bkNoSSH leaves PATH an empty folder, so no backup in the test can reach a real ssh.
func bkNoSSH(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
}

// bkFake puts a fake ssh (this test binary, fakeSSH) alone on PATH. It returns the remote home the fake's commands
// run in and the log of its calls.
func bkFake(t *testing.T) (remote, log string) {
	t.Helper()
	sh := ""
	for _, dir := range filepath.SplitList(bkPath) {
		if p := filepath.Join(dir, "sh"+map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]); sh == "" && exists(p) {
			sh = p
		}
	}
	if sh == "" {
		t.Skip("no sh here to stand in for the remote shell")
	}
	dir := t.TempDir()
	self, _ := os.Executable()
	fake := filepath.Join(dir, "ssh")
	if runtime.GOOS == "windows" {
		fake += ".exe"
	}
	if os.Link(self, fake) != nil {
		b, err := os.ReadFile(self)
		if err != nil || os.WriteFile(fake, b, 0o755) != nil {
			t.Fatal("cannot place the fake ssh", err)
		}
	}
	remote, log = t.TempDir(), filepath.Join(t.TempDir(), "ssh.log")
	t.Setenv("FAKE_SSH_SH", sh)
	t.Setenv("FAKE_SSH_HOME", remote)
	t.Setenv("FAKE_SSH_LOG", log)
	t.Setenv("FAKE_SSH_PATH", filepath.Dir(sh)+string(os.PathListSeparator)+bkPath)
	t.Setenv("PATH", dir)
	return remote, log
}

// bkCalls are the argument lists the fake ssh logged.
func bkCalls(t *testing.T, log string) [][]string {
	t.Helper()
	b, _ := os.ReadFile(log)
	var calls [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var c []string
		if json.Unmarshal([]byte(line), &c) == nil {
			calls = append(calls, c)
		}
	}
	return calls
}

// bkHome is a home whose config.json sets backup_to to `to` (and extra keys), with a store and raw copies made by
// importing one transcript.
func bkHome(t *testing.T, to, extra string) (root, home string) {
	t.Helper()
	root, home, proj := icRoot(t)
	icTranscript(t, root, proj, "s1")
	bkConfig(t, home, to, extra)
	if out, err := icRun(t, false, "", "import", "-home", home); err != nil {
		t.Fatalf("import: %v\n%s", err, out)
	}
	return root, home
}

func bkConfig(t *testing.T, home, to, extra string) {
	t.Helper()
	q, _ := json.Marshal(to)
	mmWrite(t, filepath.Join(home, "config.json"), `{"user": "Ana", "backup_to": `+string(q)+extra+`}`)
}

func bkBackup(t *testing.T, home string, args ...string) string {
	t.Helper()
	out, err := icRun(t, false, "", append([]string{"backup", "-home", home}, args...)...)
	if err != nil {
		t.Fatalf("backup %v: %v\n%s", args, err, out)
	}
	return out
}

func bkState(t *testing.T, home string) backupState {
	t.Helper()
	var s backupState
	b, err := os.ReadFile(filepath.Join(home, "backup.json"))
	if err != nil || json.Unmarshal(b, &s) != nil {
		t.Fatalf("backup.json: %v\n%s", err, b)
	}
	return s
}

// bkTree is every file under dir, by its slash path, with its text.
func bkTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			m[filepath.ToSlash(rel)] = string(b)
		}
		return nil
	})
	return m
}

// bkCopies are the store copies under a host folder, oldest first.
func bkCopies(hostDir string) []string {
	names, _ := filepath.Glob(filepath.Join(hostDir, "store", "trace-*.db.gz"))
	slices.Sort(names)
	return names
}

// bkOpenCopy gunzips a store copy into a temp file and opens it.
func bkOpenCopy(t *testing.T, gz string) *sql.DB {
	t.Helper()
	f, err := os.Open(gz)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "copy.db")
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	mmWrite(t, p, string(b))
	db, err := openReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func bkNoTemp(t *testing.T, home string) {
	t.Helper()
	if left, _ := filepath.Glob(filepath.Join(home, "backup-store*")); len(left) > 0 {
		t.Errorf("temporary store copies left in the data folder: %v", left)
	}
}

// bkNoStaging fails when a file is left in dir's staging folder (task 250).
func bkNoStaging(t *testing.T, dir string) {
	t.Helper()
	for p := range bkTree(t, dir) {
		if strings.HasPrefix(p, stagingDir+"/") {
			t.Errorf("%s left in %s", p, dir)
		}
	}
}

// SPEC V1: a consistent store copy made while a writer runs, the raw and backup_also mirrors with only changed files
// sent again, each up to its listed size, and the newest backup_keep copies kept, nothing else deleted.
func TestBackupContents(t *testing.T) {
	bkNoSSH(t)
	to, also := t.TempDir(), t.TempDir()
	mmWrite(t, filepath.Join(also, "memory", "a.md"), "a\n")
	mmWrite(t, filepath.Join(also, "memory", "b.md"), "b\n")
	q, _ := json.Marshal(also)
	_, home := bkHome(t, to, `, "backup_keep": 2, "backup_also": [`+string(q)+`]`)
	hostDir := filepath.Join(to, backupHost())
	for _, n := range []string{"trace-2020-01-01-0000.db.gz", "trace-2020-01-02-0000.db.gz", "notes.txt"} {
		mmWrite(t, filepath.Join(hostDir, "store", n), "x")
	}
	db, err := openDB(filepath.Join(home, "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	events := count(t, db, "select count(*) from event")
	stop, started, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() { // a hook writing all through the copy
		var once sync.Once
		for i := 0; ; i++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if _, err := db.Exec(`insert into hook_out(ts, session_id, event, chars) values ('t', 'w', 'e', ?)`, i); err != nil {
				done <- err
				return
			}
			once.Do(func() { close(started) })
		}
	}()
	<-started
	_, berr := icRun(t, false, "", "backup", "-home", home)
	close(stop)
	if err := <-done; err != nil || berr != nil {
		t.Fatalf("writer: %v, backup: %v", err, berr)
	}
	copies := bkCopies(hostDir)
	if len(copies) != 2 || !strings.HasSuffix(copies[0], "trace-2020-01-02-0000.db.gz") || !strings.Contains(copies[1], time.Now().UTC().Format("2006-01-02")) {
		t.Fatalf("store copies kept: %v", copies)
	}
	if !exists(filepath.Join(hostDir, "store", "notes.txt")) {
		t.Error("a file that is not a store copy was deleted")
	}
	c := bkOpenCopy(t, copies[1])
	var ok string
	if c.QueryRow("pragma integrity_check").Scan(&ok); ok != "ok" || count(t, c, "select count(*) from event") != events {
		t.Errorf("the copy: integrity %q, %d events, want %d", ok, count(t, c, "select count(*) from event"), events)
	}
	bkNoTemp(t, home)
	raw, mirror := bkTree(t, filepath.Join(home, "raw")), bkTree(t, filepath.Join(hostDir, "raw"))
	if len(raw) == 0 || !maps.Equal(raw, mirror) {
		t.Errorf("raw mirror differs:\n%v\n%v", raw, mirror)
	}
	if m := bkTree(t, filepath.Join(hostDir, "also", "0")); m["memory/a.md"] != "a\n" || m["memory/b.md"] != "b\n" {
		t.Errorf("backup_also mirror: %v", m)
	}
	st := bkState(t, home)
	if st.LastSuccess == "" || st.LastError != "" || len(st.Files) != len(raw)+2 {
		t.Errorf("backup.json after a success: %+v", st)
	}

	// only what changed is sent again
	// a copy changed at the destination at the same size is not sent again (one of another size is: task 250)
	mmWrite(t, filepath.Join(hostDir, "also", "0", "memory", "a.md"), "tampered"[:2])
	f, _ := os.OpenFile(filepath.Join(also, "memory", "b.md"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("more\n")
	f.Close()
	bkBackup(t, home)
	if m := bkTree(t, filepath.Join(hostDir, "also", "0")); m["memory/a.md"] != "ta" || m["memory/b.md"] != "b\nmore\n" {
		t.Errorf("second run: %v", m)
	}

	// a file that grows after it is listed is sent as the handle opened to send it has it, with that stamp (task 250)
	src := t.TempDir()
	mmWrite(t, filepath.Join(src, "s.jsonl.gz"), "first")
	list, err := listFiles(src, "raw")
	if err != nil {
		t.Fatal(err)
	}
	f, _ = os.OpenFile(filepath.Join(src, "s.jsonl.gz"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("second")
	f.Close()
	d, err := openDest(to)
	if err != nil {
		t.Fatal(err)
	}
	sent := map[string]sentStamp{}
	if n, err := sendChanged(d, list, sent); err != nil || n != 11 || sent["raw/s.jsonl.gz"].Size != 11 {
		t.Fatalf("sendChanged: %d bytes, %v, recorded %v", n, err, sent)
	}
	if b, _ := os.ReadFile(filepath.Join(hostDir, "raw", "s.jsonl.gz")); string(b) != "firstsecond" {
		t.Errorf("sent %q, want the file as opened", b)
	}
}

// SPEC V2: a folder (leftover staging files go, a file of the user's ending in .part stays, a missing folder fails
// with nothing left behind) and host:path through ssh with BatchMode, ConnectTimeout and --, every path single-quoted,
// every file through the staging folder.
func TestBackupDestinations(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	hostDir := filepath.Join(to, backupHost())
	mmWrite(t, filepath.Join(hostDir, stagingDir, "0123456789abcdef.tmp"), "half")
	mmWrite(t, filepath.Join(hostDir, "also", "9", "output.part"), "a file of the user's")
	bkBackup(t, home)
	bkNoStaging(t, hostDir)
	if b, _ := os.ReadFile(filepath.Join(hostDir, "also", "9", "output.part")); string(b) != "a file of the user's" {
		t.Errorf("a file ending in .part was removed: %q", b)
	}
	if len(bkCopies(hostDir)) != 1 {
		t.Fatalf("no store copy in %s: %v", hostDir, bkTree(t, hostDir))
	}
	first := bkState(t, home).LastSuccess

	gone := filepath.Join(to, "gone")
	bkConfig(t, home, gone, "")
	if out, err := icRun(t, false, "", "backup", "-home", home); err == nil || !strings.Contains(err.Error(), gone) {
		t.Errorf("a missing folder: %v\n%s", err, out)
	}
	if exists(gone) {
		t.Error("the missing folder was created")
	}
	if st := bkState(t, home); st.LastError == "" || st.LastSuccess != first {
		t.Errorf("a failed run's record: %+v", st)
	}
	bkNoTemp(t, home)

	// a store that cannot be copied records the failure and no size
	_, bare, _ := icRoot(t)
	bkConfig(t, bare, to, "")
	if _, err := icRun(t, false, "", "backup", "-home", bare); err == nil {
		t.Error("a backup with no store succeeded")
	}
	if st := bkState(t, bare); st.LastError == "" || st.StoreBytes != 0 || st.LastSuccess != "" {
		t.Errorf("a failed store copy's record: %+v", st)
	}
	bkNoTemp(t, bare)

	// a remote path is quoted, so ~ is taken as the home folder, where ssh starts
	for p, want := range map[string]string{"~": "", "~/a b": "a b", "~x": "~x", "/abs": "/abs", "a/~": "a/~"} {
		if got := homeRelative(p); got != want {
			t.Errorf("homeRelative(%q) = %q, want %q", p, got, want)
		}
	}
	remote, log := bkFake(t)
	_, home = bkHome(t, "backup.invalid:~/my copies/it's", "")
	hostDir = filepath.Join(remote, "my copies", "it's", backupHost())
	mmWrite(t, filepath.Join(hostDir, stagingDir, "0123456789abcdef.tmp"), "half")
	bkBackup(t, home)
	bkNoStaging(t, hostDir)
	if len(bkCopies(hostDir)) != 1 || !maps.Equal(bkTree(t, filepath.Join(home, "raw")), bkTree(t, filepath.Join(hostDir, "raw"))) {
		t.Fatalf("over ssh: %v", bkTree(t, hostDir))
	}
	calls := bkCalls(t, log)
	puts := 0
	for _, c := range calls {
		if strings.Contains(strings.Join(c, " "), "StrictHostKeyChecking") {
			t.Errorf("host-key checks touched: %v", c)
		}
		if cmd := c[len(c)-1]; strings.Contains(cmd, "cat >") {
			puts++
			ln, mv := strings.Index(cmd, "then ln '"), strings.Index(cmd, "&& mv '")
			if !strings.Contains(cmd, "/"+stagingDir+"/") || !strings.Contains(cmd, ".tmp' && [") || ln < 0 || mv < ln ||
				!strings.Contains(cmd, "else ln '") {
				t.Errorf("a file not written through the staging folder and a checked rename: %s", cmd)
			}
		}
	}
	if puts < 2 {
		t.Errorf("%d files sent over ssh", puts)
	}
	bkBackup(t, home)
	again := 0
	for _, c := range bkCalls(t, log)[len(calls):] {
		if strings.Contains(c[len(c)-1], "cat >") {
			again++
		}
	}
	if again != 1 {
		t.Errorf("second run sent %d files, want the store copy only", again)
	}
	if out := bkBackup(t, home, "-check"); !strings.Contains(out, "ok") {
		t.Errorf("-check over ssh: %s", out)
	}

	bkConfig(t, home, "other.invalid:x", "")
	if _, err := icRun(t, false, "", "backup", "-home", home); err == nil || !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("a refused login: %v", err)
	}
}

// SPEC V3: SessionStart and Stop start one detached backup when the last success is older than 24 hours and the
// lock is free and older than 2 hours; nothing else starts one, and trace backup by hand skips while one runs.
func TestBackupTrigger(t *testing.T) {
	bkNoSSH(t)
	smKeepCfg(t)
	home := t.TempDir()
	oldHome, oldSpawn, oldImport := activeHome, spawnBackup, spawnImport
	t.Cleanup(func() { activeHome, spawnBackup, spawnImport = oldHome, oldSpawn, oldImport })
	activeHome = home
	var spawned [][]string
	spawnBackup = func(f []string) error { spawned = append(spawned, f); return nil }
	spawnImport = func([]string, string) error { return nil }
	dbPath, lock := filepath.Join(home, "trace.db"), filepath.Join(home, "trace.db.backup.lock")
	cfg.BackupTo, cfg.Scope = t.TempDir(), ""
	fire := func(event, cwd string) int {
		n := len(spawned)
		hook(hookInput{Event: event, Source: "startup", Cwd: cwd, SessionID: "s"}, []string{"-home", home}, dbPath, "claude-code", "",
			func(*sql.DB, string) error { return nil }, io.Discard)
		return len(spawned) - n
	}
	success := func(ago time.Duration) {
		b, _ := json.Marshal(backupState{LastAttempt: time.Now().UTC().Format(time.RFC3339), LastSuccess: time.Now().Add(-ago).UTC().Format(time.RFC3339)})
		mmWrite(t, filepath.Join(home, "backup.json"), string(b))
	}
	oldLock := func() { os.Chtimes(lock, time.Now().Add(-3*time.Hour), time.Now().Add(-3*time.Hour)) }

	if n := fire("SessionStart", home); n != 1 || strings.Join(spawned[0], " ") != "-home "+home {
		t.Fatalf("no backup yet: %d started, %v", n, spawned)
	}
	if fire("Stop", home) != 0 {
		t.Error("a lock younger than 2 hours started another")
	}
	oldLock()
	success(time.Hour)
	if fire("Stop", home) != 0 {
		t.Error("a success an hour old started one")
	}
	success(25 * time.Hour)
	if fire("Stop", home) != 1 {
		t.Error("a success 25 hours old started none at Stop")
	}
	oldLock()
	for _, e := range []string{"PostToolUse", "UserPromptSubmit", "PreCompact", "SessionEnd"} {
		if fire(e, home) != 0 {
			t.Errorf("%s started one", e)
		}
	}
	if fire("Stop", "relative") != 0 {
		t.Error("a call the memory does not admit started one")
	}
	held, err := tryLock(lock)
	if err != nil || held == nil {
		t.Fatal("cannot take the lock", err)
	}
	oldLock()
	if fire("SessionStart", home) != 0 {
		t.Error("a running backup (lock held) did not stop another")
	}
	mmWrite(t, filepath.Join(home, "config.json"), `{"backup_to": `+jsonQ(cfg.BackupTo)+`}`)
	if out, err := icRun(t, false, "", "backup", "-home", home); err != nil || !strings.Contains(out, "running") || len(bkCopies(filepath.Join(cfg.BackupTo, backupHost()))) != 0 {
		t.Errorf("trace backup while one runs: %v\n%s", err, out)
	}
	held.Close()
	oldLock()
	// a backup that cannot start is recorded, so the start block says so
	spawnBackup = func([]string) error { return errors.New("no such file") }
	os.Remove(filepath.Join(home, "backup.json"))
	if fire("Stop", home); !strings.Contains(bkState(t, home).LastError, "did not start: no such file") || backupWarning(time.Now()) == "" {
		t.Errorf("a backup that did not start: %+v", bkState(t, home))
	}
	oldLock()
	for _, to := range []string{"none", ""} {
		cfg.BackupTo = to
		if fire("SessionStart", home) != 0 {
			t.Errorf("backup_to %q started one", to)
		}
	}
}

func jsonQ(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// SPEC V4: a success older than 48 hours, or a failed last attempt, gives the start block one line of at most 200
// characters, kept when the block is shortened; nothing before the first run; trace stats shows the last success.
func TestBackupVisible(t *testing.T) {
	bkNoSSH(t)
	smKeepCfg(t)
	rzNoRoles(t)
	oldHome := activeHome
	t.Cleanup(func() { activeHome = oldHome })
	activeHome = t.TempDir()
	cfg.BackupTo, cfg.Scope = "backup.invalid:copies", ""
	cwd := t.TempDir()
	db := bgBigStore(t, cwd)
	state := func(attempt, success time.Duration, failed string) {
		b, _ := json.Marshal(backupState{LastAttempt: time.Now().Add(-attempt).UTC().Format(time.RFC3339),
			LastSuccess: time.Now().Add(-success).UTC().Format(time.RFC3339), LastError: failed})
		mmWrite(t, filepath.Join(activeHome, "backup.json"), string(b))
	}
	line := func(block string) string {
		for _, l := range strings.Split(block, "\n") {
			if strings.Contains(l, "daily copy") {
				return l
			}
		}
		return ""
	}
	if l := line(bgHook(t, db, cwd)); l != "" {
		t.Errorf("before the first run: %s", l)
	}
	state(time.Hour, time.Hour, "")
	if l := line(bgHook(t, db, cwd)); l != "" {
		t.Errorf("a recent success: %s", l)
	}
	state(time.Hour, 49*time.Hour, "")
	if l := line(bgHook(t, db, cwd)); !strings.Contains(l, "backup.invalid:copies") || !strings.Contains(l, "trace backup") {
		t.Errorf("a success 49 hours old: %q", l)
	}
	state(0, time.Hour, strings.Repeat("ssh: connect to host backup.invalid port 22: refused\n", 20))
	b := bgHook(t, db, cwd)
	if l := line(b); l == "" || len(l) > 200 || !strings.Contains(l, "refused") || len(b) > 9500 || !strings.Contains(b, "Shortened to fit") {
		t.Errorf("a failed attempt: %d bytes, line %d bytes %q", len(b), len(l), l)
	}
	var codex strings.Builder
	if hookBlock(rzDB(t), "new", "startup", projectRole(cwd), "codex", cwd, &codex); line(codex.String()) == "" {
		t.Errorf("Codex's block lacks the line:\n%s", codex.String())
	}
	cfg.BackupTo = "none"
	if l := line(bgHook(t, db, cwd)); l != "" {
		t.Errorf("no destination: %s", l)
	}

	home := t.TempDir()
	mmWrite(t, filepath.Join(home, "config.json"), `{"backup_to": "backup.invalid:copies"}`)
	s, _ := openDB(filepath.Join(home, "trace.db"))
	s.Close()
	mmWrite(t, filepath.Join(home, "backup.json"), `{"last_attempt": "2026-11-29T10:00:00Z", "last_success": "2026-11-29T10:00:00Z"}`)
	if out, err := icRun(t, false, "", "stats", "-home", home); err != nil || !strings.Contains(out, "last success 2026-11-29T10:00:00Z") {
		t.Errorf("stats: %v\n%s", err, out)
	}
}

// SPEC V5, R2: -check finds a broken mirror file; restore -from rebuilds a home whose search and rule list match the
// original's, and refuses a home that has a store.
func TestBackupRestore(t *testing.T) {
	bkNoSSH(t)
	to := t.TempDir()
	_, home := bkHome(t, to, "")
	db, err := openDB(filepath.Join(home, "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`insert into rule(event_id, quote, decision, session_id, added_at) values ((select min(id) from event), 'words of s1', 0, 's1', '2026-11-20T10:00:00Z')`)
	db.Close()
	bkBackup(t, home)
	if out := bkBackup(t, home, "-check"); !strings.Contains(out, "ok") {
		t.Errorf("-check: %s", out)
	}
	from := filepath.Join(to, backupHost())
	fresh := filepath.Join(t.TempDir(), "new home")
	out, err := icRun(t, false, "", "restore", "-home", fresh, "-from", from)
	if err != nil || !strings.Contains(out, "trace install") {
		t.Fatalf("restore: %v\n%s", err, out)
	}
	for _, args := range [][]string{{"search", "-projects=", "-history=", "-home"}, {"rule", "list", "-home"}} {
		a, errA := icRun(t, false, "", append(args, home, "words")...)
		b, errB := icRun(t, false, "", append(args, fresh, "words")...)
		if errA != nil || errB != nil || a != b || !strings.Contains(a, " of s1") {
			t.Errorf("%s: %v %v\noriginal:\n%s\nrestored:\n%s", args[0], errA, errB, a, b)
		}
	}
	if raw := bkTree(t, filepath.Join(home, "raw")); !maps.Equal(raw, bkTree(t, filepath.Join(fresh, "raw"))) {
		t.Error("raw copies not restored")
	}
	if _, err := icRun(t, false, "", "restore", "-home", fresh, "-from", from); err == nil || !strings.Contains(err.Error(), "nothing done") {
		t.Errorf("restore over a store: %v", err)
	}
	for p := range bkTree(t, filepath.Join(from, "raw")) {
		mmWrite(t, filepath.Join(from, "raw", filepath.FromSlash(p)), "")
		break
	}
	if out, err := icRun(t, false, "", "backup", "-home", home, "-check"); err == nil {
		t.Errorf("-check with a truncated mirror file passed:\n%s", out)
	}
}

// SPEC V6: install asks or takes -backup-to, tests the destination first, saves a no, keeps a saved answer through
// -extras, says how to add it with no terminal, and uninstall says the copies stay.
func TestInstallBackup(t *testing.T) {
	sh, ps := imRead(t, "install.sh"), imRead(t, "install.ps1")
	if !strings.Contains(sh, `-backup-to "$TRACE_BACKUP_TO"`) || !strings.Contains(ps, `'-backup-to', $env:TRACE_BACKUP_TO`) {
		t.Error("the install scripts do not pass TRACE_BACKUP_TO")
	}
	bkNoSSH(t)
	_, home, proj := icRoot(t)
	if out := exInstall(t, home, proj); icConfig(t, home)["backup_to"] != nil || !strings.Contains(out, "-backup-to") {
		t.Errorf("no terminal, no flag: %v\n%s", icConfig(t, home)["backup_to"], out)
	}
	to := localDir(t.TempDir()) // saved resolved, as tested (macOS /var is a link)
	out := exInstall(t, home, proj, "-backup-to", to)
	if icConfig(t, home)["backup_to"] != to || !strings.Contains(out, "whole memory") || !strings.Contains(out, "only you control") {
		t.Errorf("-backup-to: %v\n%s", icConfig(t, home)["backup_to"], out)
	}
	if left := bkTree(t, to); len(left) != 0 {
		t.Errorf("the test write left %v", left)
	}
	if out := exInstall(t, home, proj, "-extras", "none"); icConfig(t, home)["backup_to"] != to || strings.Contains(out, "-backup-to") {
		t.Errorf("-extras touched the answer: %v\n%s", icConfig(t, home)["backup_to"], out)
	}
	to2 := localDir(t.TempDir())
	if exInstall(t, home, proj, "-backup-to", to2); icConfig(t, home)["backup_to"] != to2 {
		t.Errorf("-backup-to did not replace the answer: %v", icConfig(t, home)["backup_to"])
	}
	if exInstall(t, home, proj, "-backup-to", "none"); icConfig(t, home)["backup_to"] != "none" {
		t.Errorf("-backup-to none: %v", icConfig(t, home)["backup_to"])
	}
	if out := exInstall(t, home, proj, "uninstall"); strings.Contains(out, "stay where") {
		t.Errorf("uninstall with no copies spoke of them:\n%s", out)
	}
	exInstall(t, home, proj, "-backup-to", to2)
	if out := exInstall(t, home, proj, "uninstall"); !strings.Contains(out, to2) || !strings.Contains(out, "stay where") {
		t.Errorf("uninstall does not say the copies stay:\n%s", out)
	}

	root, home, proj := icRoot(t)
	gone := filepath.Join(to, "gone")
	if _, err := icRun(t, false, "", "install", "-host", "claude-code", "-home", home, "-folder", proj, "-user", "Ana", "-backup-to", gone); err == nil ||
		!strings.Contains(err.Error(), "nothing done") || icConfig(t, home) != nil {
		t.Errorf("a missing folder: %v, config %v", err, icConfig(t, home))
	}
	icNothingWritten(t, root, home, proj, "a missing backup folder")
	for typed, want := range map[string]any{"yes\n" + to + "\n": to, "no\n": "none", "\n": nil} {
		_, home, proj := icRoot(t)
		if out, err := icRun(t, true, typed, "install", "-host", "claude-code", "-home", home, "-folder", proj, "-user", "Ana", "-extras", "none"); err != nil ||
			icConfig(t, home)["backup_to"] != want || !strings.Contains(out, "whole memory") {
			t.Errorf("typed %q: %v, %v\n%s", typed, err, icConfig(t, home)["backup_to"], out)
		}
	}

	// a folder typed relative is saved absolute: the hooks' backups run from other folders
	_, home, proj = icRoot(t)
	t.Chdir(filepath.Dir(to))
	if exInstall(t, home, proj, "-backup-to", filepath.Base(to)); icConfig(t, home)["backup_to"] != to {
		t.Errorf("a relative folder saved as %v, want %s", icConfig(t, home)["backup_to"], to)
	}

	_, home, proj = icRoot(t)
	t.Chdir(proj) // Codex installs for the folder it runs in
	if out, err := icRun(t, false, "", "install", "-host", "codex", "-mode", "agents", "-home", home, "-user", "Ana", "-backup-to", to); err != nil ||
		icConfig(t, home)["backup_to"] != to {
		t.Errorf("Codex install: %v, %v\n%s", err, icConfig(t, home)["backup_to"], out)
	}
	_, home, proj = icRoot(t)
	t.Chdir(proj)
	if out, err := icRun(t, false, "", "install", "-host", "codex", "-mode", "agents", "-home", home, "-user", "Ana"); err != nil ||
		icConfig(t, home)["backup_to"] != nil || !strings.Contains(out, "-backup-to") {
		t.Errorf("Codex install, no terminal, no flag: %v, %v\n%s", err, icConfig(t, home)["backup_to"], out)
	}

	bkFake(t)
	_, home, proj = icRoot(t)
	if _, err := icRun(t, false, "", "install", "-host", "claude-code", "-home", home, "-folder", proj, "-user", "Ana", "-backup-to", "other.invalid:x"); err == nil ||
		!strings.Contains(err.Error(), "Permission denied") || icConfig(t, home) != nil {
		t.Errorf("a refused ssh login: %v", err)
	}
}
