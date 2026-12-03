package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ncruces/go-sqlite3"
)

// hbHome is a home, a project in scope and session s1's transcript under the Claude Code projects folder, with
// activeHome set to the home for the test.
func hbHome(t *testing.T) (home, proj, projects, tr string) {
	t.Helper()
	smKeepCfg(t)
	cfg.Scope = ""
	root := t.TempDir()
	home, proj, projects = filepath.Join(root, "trace"), filepath.Join(root, "proj"), filepath.Join(root, "claude", "projects")
	tr = filepath.Join(projects, notAlnum.ReplaceAllString(proj, "-"), "s1.jsonl")
	mmWrite(t, tr, "{}\n")
	old := activeHome
	activeHome = home
	t.Cleanup(func() { activeHome = old })
	return
}

func hbIn(event, proj, tr string) hookInput {
	return hookInput{Event: event, SessionID: "s1", Cwd: proj, Transcript: tr}
}

func hbHook(t *testing.T, home string) (h hookBeat, ok bool) {
	t.Helper()
	return h, readBeat(beatPath(home, "s1", "hook"), &h)
}

func hbImport(t *testing.T, home string) (i importBeat, ok bool) {
	t.Helper()
	return i, readBeat(beatPath(home, "s1", "import"), &i)
}

// hbRun is one hook run as runHook makes it: the request before, the error after.
func hbRun(home string, in hookInput, projects string, err error, now time.Time) {
	h, wrote := beatBefore(home, in, "claude-code", projects, now)
	beatAfter(home, in, "claude-code", projects, h, wrote, err, now)
}

// SPEC Y1: each lifecycle event writes a heartbeat with the version and event; a context event that ends well writes
// none, one that fails writes its error, redacted; an outside-scope call writes none; nothing goes to a store.
func TestHeartbeatWritten(t *testing.T) {
	home, proj, projects, tr := hbHome(t)
	now := time.Now()
	hbRun(home, hbIn("PostToolUse", proj, tr), projects, nil, now)
	if _, ok := hbHook(t, home); ok {
		t.Fatal("a context event that ended well wrote a heartbeat")
	}
	for _, ev := range []string{"SessionStart", "Stop", "SessionEnd", "PreCompact"} {
		os.RemoveAll(healthDir(home))
		hbRun(home, hbIn(ev, proj, tr), projects, nil, now)
		h, ok := hbHook(t, home)
		if !ok || h.LastEvent != ev || h.Version != versionString(version, buildInfo()) || h.Cwd != proj || h.LastHookAt == "" {
			t.Errorf("%s: %v %+v", ev, ok, h)
		}
	}
	hbRun(home, hbIn("PreToolUse", proj, tr), projects, errors.New("boom TOKEN=abcdefghijklmnopqrstuvwxyz0123"), now)
	if h, _ := hbHook(t, home); !strings.Contains(h.HookError, "boom") || strings.Contains(h.HookError, "abcdefghijklmnop") || h.HookErrorAt == "" {
		t.Errorf("a failed context event: %+v", h)
	}
	hbRun(home, hbIn("Stop", proj, tr), projects, nil, now)
	if h, _ := hbHook(t, home); h.HookError != "" || h.HookErrorAt != "" {
		t.Errorf("the next lifecycle hook that ended well left the error: %+v", h)
	}
	hbRun(home, hbIn("Stop", proj, tr), projects, errors.New(strings.Repeat("x", 500)), now)
	if h, _ := hbHook(t, home); len(h.HookError) > 210 || h.HookError == "" {
		t.Errorf("an error is clipped to 200 characters: %d", len(h.HookError))
	}
	os.RemoveAll(healthDir(home))
	cfg.Scope = scopeList(filepath.Join(filepath.Dir(proj), "elsewhere"))
	out := hookInput{Event: "Stop", SessionID: "s1", Cwd: proj, Transcript: filepath.Join(t.TempDir(), "s1.jsonl")}
	hbRun(home, out, projects, errors.New("x"), now)
	if entries, _ := os.ReadDir(home); len(entries) != 0 {
		t.Errorf("an outside-scope call wrote %v", entries)
	}
	cfg.Scope = ""
	hbRun(home, hbIn("Stop", proj, tr), projects, nil, now)
	if entries, _ := os.ReadDir(home); len(entries) != 1 || entries[0].Name() != "health" {
		t.Errorf("the heartbeat wrote more than its folder: %v", entries)
	}
}

// SPEC Y2c: a store busy or locked fails the hook open for this run only: no hook error, no badge, and an earlier error
// is neither set nor cleared by it. The busy error is the driver's own, from a write lock another connection holds.
func TestBusyStoreIsNoHookError(t *testing.T) {
	home, proj, projects, tr := hbHome(t)
	path := filepath.Join(t.TempDir(), "m.db")
	holder := alarmReopen(t, path)
	rzExec(t, holder, "begin immediate")
	other, err := openBrief(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	_, busy := other.Exec("begin immediate")
	if busy == nil {
		t.Fatal("the store was not busy")
	}
	now := time.Now()
	hbRun(home, hbIn("PostToolUse", proj, tr), projects, fmt.Errorf("trace: re-injection: %w", busy), now)
	if _, ok := hbHook(t, home); ok {
		t.Error("a busy store during the rule card wrote a hook error")
	}
	hbRun(home, hbIn("Stop", proj, tr), projects, fmt.Errorf("start block: %w", sqlite3.LOCKED), now)
	if h, _ := hbHook(t, home); h.HookError != "" || sessionBadge(home, "s1", now) != "" {
		t.Errorf("a locked store at a Stop: %+v", h)
	}
	hbRun(home, hbIn("PostToolUse", proj, tr), projects, errors.New("cannot open the store"), now)
	hbRun(home, hbIn("Stop", proj, tr), projects, busy, now)
	if h, _ := hbHook(t, home); h.HookError != "cannot open the store" {
		t.Errorf("a busy Stop cleared a real error: %+v", h)
	}
}

// SPEC Y1: a rename that fails is retried; one that keeps failing skips the write and leaves no tmp file.
func TestHeartbeatRenameRetry(t *testing.T) {
	home, _, _, _ := hbHome(t)
	old := renameFile
	t.Cleanup(func() { renameFile = old })
	fails := 2
	renameFile = func(a, b string) error {
		if fails > 0 {
			fails--
			return errors.New("in use")
		}
		return os.Rename(a, b)
	}
	p := beatPath(home, "s1", "hook")
	if err := writeBeat(p, hookBeat{LastEvent: "Stop"}); err != nil || !exists(p) {
		t.Fatalf("two failed renames, then one that works: %v", err)
	}
	renameFile = func(string, string) error { return errors.New("in use") }
	if err := writeBeat(p, hookBeat{LastEvent: "SessionEnd"}); err == nil {
		t.Fatal("a rename that keeps failing said nothing")
	}
	if h, _ := hbHook(t, home); h.LastEvent != "Stop" {
		t.Errorf("the failed write changed the file: %+v", h)
	}
	if entries, _ := os.ReadDir(healthDir(home)); len(entries) != 1 {
		t.Errorf("a tmp file was left: %v", entries)
	}
}

// SPEC Y1: a SessionStart sweeps every file of the health folder older than 7 days, tmp and lock files included.
func TestHeartbeatSweep(t *testing.T) {
	home, proj, projects, tr := hbHome(t)
	dir := healthDir(home)
	old := time.Now().Add(-8 * 24 * time.Hour)
	for _, n := range []string{"a.hook.json", "a.import.json", "b.hook.json.1.tmp", "c.lock", "new.hook.json"} {
		mmWrite(t, filepath.Join(dir, n), "{}")
		if n != "new.hook.json" {
			os.Chtimes(filepath.Join(dir, n), old, old)
		}
	}
	hbRun(home, hbIn("Stop", proj, tr), projects, nil, time.Now())
	if !exists(filepath.Join(dir, "c.lock")) {
		t.Fatal("a Stop swept")
	}
	hbRun(home, hbIn("SessionStart", proj, tr), projects, nil, time.Now())
	var names []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "new.hook.json,s1.hook.json" {
		t.Errorf("after the sweep: %v", names)
	}
}

// SPEC Y1: the hook command writes the heartbeat; a health folder it cannot write leaves the hook's output and exit
// code unchanged.
func TestHeartbeatCommand(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	os.MkdirAll(proj, 0o755)
	payload := func(ev string) string {
		b, _ := json.Marshal(map[string]any{"hook_event_name": ev, "session_id": "s1", "cwd": proj})
		return string(b)
	}
	if _, errOut, code := runTrace(t, root, payload("SessionEnd"), nil, "hook"); code != 0 || !exists(filepath.Join(root, "trace", "health", "s1.hook.json")) {
		t.Fatalf("SessionEnd: exit %d %q", code, errOut)
	}
	root2 := t.TempDir()
	mmWrite(t, filepath.Join(root2, "trace", "health"), "a file, not a folder")
	out1, err1, code1 := runTrace(t, root, payload("PreCompact"), nil, "hook")
	out2, err2, code2 := runTrace(t, root2, payload("PreCompact"), nil, "hook")
	if out1 != out2 || err1 != err2 || code1 != code2 || code2 != 0 {
		t.Errorf("an unwritable health folder changed the hook: %q %q %d, want %q %q %d", out2, err2, code2, out1, err1, code1)
	}
}

// SPEC Y1, Y3, live check of v0.3.63: a home whose config.json moves the data elsewhere and scopes by a folder name
// with a space, as KENT's does. A Stop writes the heartbeat in the home, not the data folder, and the status line
// still prints W3's count for a session with a typed message.
func TestHeartbeatRealConfig(t *testing.T) {
	root := t.TempDir()
	home, data := filepath.Join(root, "home"), filepath.Join(root, "data")
	proj := filepath.Join(root, "BUSQUEDAS LABORALES", ".claude", "worktrees", "h-replay-executor")
	os.MkdirAll(proj, 0o755)
	cfgJSON, _ := json.Marshal(map[string]any{"data": filepath.ToSlash(data), "scope": "BUSQUEDAS-LABORALES"})
	mmWrite(t, filepath.Join(home, "config.json"), string(cfgJSON))
	tr := filepath.Join(root, "claude", "projects", notAlnum.ReplaceAllString(proj, "-"), "2fb287f6.jsonl")
	ndRows(t, tr, ndTyped("u1", "go"), ndAsked("a1"))
	payload, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": "2fb287f6", "transcript_path": tr, "cwd": proj, "stop_hook_active": false})
	if _, errOut, code := runTrace(t, root, string(payload), nil, "hook", "-home", home); code != 0 {
		t.Fatalf("hook: exit %d %q", code, errOut)
	}
	var h hookBeat
	if !readBeat(filepath.Join(home, "health", "2fb287f6.hook.json"), &h) || h.AskedAt == "" || h.LastEvent != "Stop" || exists(filepath.Join(data, "health")) {
		t.Fatalf("heartbeat in the home: %+v", h)
	}
	if out, errOut, code := runTrace(t, root, string(payload), nil, "statusline", "-home", home); code != 0 || out != "TRACE 1 requests this reply\n" {
		t.Errorf("statusline: exit %d %q %q", code, out, errOut)
	}
}

// SPEC Y1, Y2c: a broken config.json still leaves the hook's error for the session it names, and the hook exits 0.
func TestHeartbeatBrokenConfig(t *testing.T) {
	root := t.TempDir()
	mmWrite(t, filepath.Join(root, "trace", "config.json"), "{broken")
	b, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": "s1", "cwd": root})
	if _, errOut, code := runTrace(t, root, string(b), nil, "hook"); code != 0 {
		t.Fatalf("exit %d %q", code, errOut)
	}
	var h hookBeat
	if !readBeat(filepath.Join(root, "trace", "health", "s1.hook.json"), &h) || !strings.Contains(h.HookError, "config.json") || h.Cwd != "" || h.LastEvent != "Stop" {
		t.Errorf("broken config: %+v", h)
	}
	if _, _, code := runTrace(t, root, `{}`, nil, "hook"); code != 0 {
		t.Errorf("no session: exit %d", code)
	}
}

// SPEC Y1, Y2c: a panic writes its error from failOpen's deferred function; a panic there too still returns.
func TestHeartbeatPanic(t *testing.T) {
	var got error
	smStderr(t, func() { failOpen(func() { panic("boom") }, func(err error) { got = err }) })
	if got == nil || !strings.Contains(got.Error(), "boom") {
		t.Errorf("the panic's error: %v", got)
	}
	returned := false
	smStderr(t, func() {
		failOpen(func() { panic("boom") }, func(error) { panic("again") })
		returned = true
	})
	if !returned {
		t.Error("a panic while writing the error did not return")
	}
}

// SPEC Y1: a held lock makes importLocked return the sentinel, which importOnce and importNow turn into nil; a
// SessionStart whose import is skipped starts a detached one.
func TestImportSkipSignal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "m.db")
	lock, err := tryLock(path + ".lock")
	if err != nil || lock == nil {
		t.Fatal(err)
	}
	defer lock.Close()
	run := func(*sql.DB) error { return nil }
	if err := importLocked(path, tryLock, run); !errors.Is(err, errSkipped) {
		t.Errorf("importLocked: %v", err)
	}
	if importOnce(path, 0, run) != nil || importNow(path, run) != nil {
		t.Error("importOnce or importNow gave the skip as an error")
	}
	_, proj, projects, tr := hbHome(t)
	old := spawnImport
	t.Cleanup(func() { spawnImport = old })
	var spawned []string
	spawnImport = func(_ []string, trigger string) error { spawned = append(spawned, trigger); return nil }
	start := time.Now()
	var w bytes.Buffer
	hook(hbIn("SessionStart", proj, tr), nil, path, "claude-code", projects, func(*sql.DB, string) error { return nil }, &w)
	if len(spawned) != 1 || !strings.HasPrefix(spawned[0], "hook:SessionStart") || time.Since(start) > 15*time.Second {
		t.Errorf("a skipped SessionStart import: spawned %v", spawned)
	}
	spawnImport = func([]string, string) error { return errors.New("no exe") }
	if err := hook(hbIn("SessionStart", proj, tr), nil, path, "claude-code", projects, func(*sql.DB, string) error { return nil }, &w); err == nil || !strings.Contains(err.Error(), "no exe") {
		t.Errorf("a detached import that did not start is a hook error: %v", err)
	}
}

// hbOpen writes s1's hook heartbeat with an open request at, of size.
func hbOpen(t *testing.T, home string, at time.Time, size int64) {
	t.Helper()
	if err := writeBeat(beatPath(home, "s1", "hook"), hookBeat{AskedAt: at.UTC().Format(beatTS), AskedSize: size}); err != nil {
		t.Fatal(err)
	}
}

// SPEC Y1: the import stamps a read and an unchanged transcript of a session with an open request, and a failed one;
// a session with no heartbeat or no open request gets no write; with 500 heartbeats and one open request, one file.
func TestHeartbeatImportStamp(t *testing.T) {
	home, _, projects, tr := hbHome(t)
	db := rzDB(t)
	importAll := func() {
		t.Helper()
		if err := runImport(db, projects, "", "", "", "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	tr2 := filepath.Join(filepath.Dir(tr), "s2.jsonl")
	mmWrite(t, tr2, "{}\n")
	writeBeat(beatPath(home, "s2", "hook"), hookBeat{LastEvent: "Stop"}) // no open request
	for n := range 500 {
		writeBeat(beatPath(home, fmt.Sprintf("x%03d", n), "hook"), hookBeat{AskedAt: "2026-01-01T00:00:00.000000000Z", AskedSize: 9})
	}
	hbOpen(t, home, time.Now(), 3)
	importAll()
	i, ok := hbImport(t, home)
	if !ok || i.StoredTo != 3 || !i.Whole || i.StoredAt == "" || i.ImportError != "" {
		t.Fatalf("a read transcript: %v %+v", ok, i)
	}
	imports := 0
	entries, _ := os.ReadDir(healthDir(home))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".import.json") {
			imports++
		}
	}
	if imports != 1 {
		t.Errorf("%d import files, want s1's alone", imports)
	}
	h, _ := hbHook(t, home)
	if requestOpen(h, i) {
		t.Error("the import left the request open")
	}
	later := time.Now().Add(time.Second)
	hbOpen(t, home, later, 99) // the file did not grow: closed by an import that started after it and read it whole
	time.Sleep(time.Until(later))
	importAll()
	if i, _ = hbImport(t, home); i.StoredAt < later.UTC().Format(beatTS) {
		t.Errorf("an unchanged transcript was not stamped: %+v", i)
	}
	s := newStamper(home, time.Now())
	hbOpen(t, home, time.Now(), 99)
	s.stamp(db, tr, errors.New("bad line TOKEN=abcdefghijklmnopqrstuvwxyz0123"))
	i2, _ := hbImport(t, home)
	if !strings.Contains(i2.ImportError, "bad line") || strings.Contains(i2.ImportError, "abcdefghijklmnop") || i2.StoredTo != i.StoredTo {
		t.Errorf("a failed transcript: %+v", i2)
	}
	s.stamp(db, filepath.Join(filepath.Dir(tr), "s1.jsonl.gz"), nil) // trace restore reads raw copies: not the live transcript
	if i3, _ := hbImport(t, home); i3 != i2 {
		t.Errorf("a raw copy stamped the session: %+v", i3)
	}
}

// SPEC Y2: when a session counts as not storing, and when it does not.
func TestNotStoringStates(t *testing.T) {
	home, proj, projects, tr := hbHome(t)
	now := time.Now()
	state := func(at time.Time) string {
		h, _ := hbHook(t, home)
		i, _ := hbImport(t, home)
		return badge(h, i, at)
	}
	// a Stop opens a request; its import never comes: fine for 10 minutes, then bad
	hbRun(home, hbIn("Stop", proj, tr), projects, nil, now)
	if h, _ := hbHook(t, home); h.AskedSize != 3 || h.AskedAt == "" {
		t.Fatalf("the Stop's request: %+v", h)
	}
	if b := state(now.Add(9 * time.Minute)); b != "" {
		t.Errorf("9 minutes: %q", b)
	}
	if b := state(now.Add(10 * time.Minute)); !strings.HasPrefix(b, "TRACE: not storing 10m") {
		t.Errorf("10 minutes: %q", b)
	}
	// a second Stop keeps the oldest open request
	hbRun(home, hbIn("Stop", proj, tr), projects, nil, now.Add(5*time.Minute))
	if h, _ := hbHook(t, home); h.AskedAt != now.UTC().Format(beatTS) {
		t.Errorf("a later Stop moved the open request: %+v", h)
	}
	// an import by another session that stores the file closes it, at the very instant of the request too
	s := newStamper(home, now)
	db := rzDB(t)
	rzExec(t, db, "insert into source_file(path, host, size, mtime, read_to_byte) values (?, 'claude-code', 3, 0, 3)", tr)
	s.stamp(db, tr, errors.New("failed"))
	if b := state(now.Add(11 * time.Minute)); !strings.Contains(b, "not storing") {
		t.Errorf("a failed import closed the request: %q", b)
	}
	s.stamp(db, tr, nil)
	if b := state(now.Add(11 * time.Minute)); b != "" {
		t.Errorf("a later import that stored it: %q", b)
	}
	// a transcript rewritten smaller: stored_to never reaches asked_size, an import that read it whole closes it
	h, _ := hbHook(t, home)
	i, _ := hbImport(t, home)
	h.AskedAt, h.AskedSize = now.UTC().Format(beatTS), 100
	i.StoredTo, i.Whole = 3, true
	if !requestOpen(h, importBeat{StoredAt: now.Add(-time.Second).UTC().Format(beatTS), StoredTo: 3, Whole: true}) || requestOpen(h, i) {
		t.Error("rewritten smaller: an import before the request closed it, or one at its instant did not")
	}
	i.Whole = false
	if !requestOpen(h, i) {
		t.Error("an import that did not read it whole closed it")
	}
	// a 30-minute turn with no Stop, and a long tool call between hooks: no request, no alarm
	os.RemoveAll(healthDir(home))
	hbRun(home, hbIn("UserPromptSubmit", proj, tr), projects, nil, now)
	hbRun(home, hbIn("PreToolUse", proj, tr), projects, nil, now.Add(30*time.Minute))
	if b := state(now.Add(31 * time.Minute)); b != "" {
		t.Errorf("a long turn: %q", b)
	}
	// a session admitted by its cwd with a transcript outside the projects folder opens no request
	elsewhere := filepath.Join(t.TempDir(), "s1.jsonl")
	mmWrite(t, elsewhere, "{}\n")
	hbRun(home, hbIn("Stop", proj, elsewhere), projects, nil, now)
	if h, _ := hbHook(t, home); h.AskedAt != "" {
		t.Errorf("a transcript out of scope opened a request: %+v", h)
	}
	// two Stops with no growth are bad, one is not; growth resets; a subagent's Stop counts nothing
	os.RemoveAll(healthDir(home))
	hbRun(home, hbIn("Stop", proj, tr), projects, nil, now)
	hbRun(home, hbIn("Stop", proj, tr), projects, nil, now)
	if h, _ := hbHook(t, home); h.UnwrittenTurns != 1 || strings.Contains(state(now), "not written") {
		t.Errorf("one Stop with no growth: %+v", h)
	}
	sub := hbIn("Stop", proj, tr)
	sub.AgentID = "a1"
	hbRun(home, sub, projects, nil, now)
	if h, _ := hbHook(t, home); h.UnwrittenTurns != 1 {
		t.Errorf("a subagent's Stop counted: %+v", h)
	}
	hbRun(home, hbIn("Stop", proj, tr), projects, nil, now)
	if b := state(now); !strings.HasPrefix(b, "TRACE: transcript not written") {
		t.Errorf("two Stops with no growth: %q", b)
	}
	mmWrite(t, tr, "{}\n{}\n")
	hbRun(home, hbIn("Stop", proj, tr), projects, nil, now)
	if h, _ := hbHook(t, home); h.UnwrittenTurns != 0 {
		t.Errorf("growth did not reset: %+v", h)
	}
	// a Stop that finds no transcript is bad at once
	os.RemoveAll(healthDir(home))
	gone := filepath.Join(filepath.Dir(tr), "s1.jsonl")
	os.Remove(gone)
	hbRun(home, hbIn("Stop", proj, gone), projects, nil, now)
	if b := state(now.Add(3 * time.Minute)); b != "TRACE: transcript not written 3m" {
		t.Errorf("no transcript at the Stop: %q", b)
	}
	// a hook error is bad until a lifecycle hook ends without one; A8's hold is not an error
	os.RemoveAll(healthDir(home))
	mmWrite(t, tr, "{}\n")
	hbRun(home, hbIn("PostToolUse", proj, tr), projects, errors.New("x"), now)
	if b := state(now); b != "TRACE: hook error" {
		t.Errorf("a hook error: %q", b)
	}
}

// SPEC Y2a: a SessionStart run as the hook runs it (request, foreground import, block) leaves no open request.
func TestSessionStartRequestClosedByItsImport(t *testing.T) {
	home, proj, projects, tr := hbHome(t)
	o := opts{home: home, host: "claude-code", projects: projects, dbPath: filepath.Join(home, "trace.db")}
	in := hbIn("SessionStart", proj, tr)
	in.Source = "resume"
	h, wrote := beatBefore(home, in, o.host, projects, time.Now())
	var w bytes.Buffer
	err := hook(in, nil, o.dbPath, o.host, projects, func(db *sql.DB, trig string) error { return o.importFn(trig)(db) }, &w)
	beatAfter(home, in, o.host, projects, h, wrote, err, time.Now())
	h, _ = hbHook(t, home)
	i, _ := hbImport(t, home)
	if h.AskedAt == "" || requestOpen(h, i) {
		t.Errorf("SessionStart's own import left its request open: %+v %+v", h, i)
	}
}

// SPEC Y3: the status line's badges, their order, and nothing when fine, outside scope or with no readable heartbeat.
func TestStatuslineBadge(t *testing.T) {
	home, proj, projects, tr := hbHome(t)
	ndRows(t, tr, ndTyped("u1", "go"), ndAsked("a1"))
	line := func() string {
		b, _ := json.Marshal(map[string]any{"session_id": "s1", "transcript_path": tr, "cwd": proj})
		var w bytes.Buffer
		if err := statusline(bytes.NewReader(b), &w, projects); err != nil {
			t.Fatal(err)
		}
		return w.String()
	}
	w3 := "TRACE 1 requests this reply\n"
	if got := line(); got != w3 {
		t.Fatalf("no heartbeat: %q", got)
	}
	mmWrite(t, beatPath(home, "s1", "hook"), "{not json")
	if got := line(); got != w3 {
		t.Fatalf("an unparseable heartbeat: %q", got)
	}
	ago := time.Now().Add(-25 * time.Minute).UTC().Format(beatTS)
	writeBeat(beatPath(home, "s1", "hook"), hookBeat{LastEvent: "Stop"})
	if got := line(); got != w3 {
		t.Fatalf("fine: %q", got)
	}
	writeBeat(beatPath(home, "s1", "hook"), hookBeat{HookError: "x", AskedAt: ago, AskedSize: 9999, MissingSince: ago})
	if got := line(); got != "\x1b[31mTRACE: transcript not written 25m\x1b[0m\n"+w3 {
		t.Errorf("the first badge that applies: %q", got)
	}
	writeBeat(beatPath(home, "s1", "hook"), hookBeat{HookError: "x", AskedAt: ago, AskedSize: 9999})
	if got := line(); got != "\x1b[31mTRACE: not storing 25m\x1b[0m\n"+w3 {
		t.Errorf("not storing: %q", got)
	}
	writeBeat(beatPath(home, "s1", "hook"), hookBeat{HookError: "x"})
	if got := line(); got != "\x1b[31mTRACE: hook error\x1b[0m\n"+w3 {
		t.Errorf("hook error: %q", got)
	}
	cfg.Scope = scopeList(filepath.Join(filepath.Dir(proj), "elsewhere"))
	if got := line(); got != "" {
		t.Errorf("outside scope: %q", got)
	}
	for d, want := range map[time.Duration]string{5 * time.Minute: "5m", 99 * time.Minute: "99m", 100 * time.Minute: "1h", 48 * time.Hour: "48h", 49 * time.Hour: "2d"} {
		if got := sinceText(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}

// SPEC Y3: the badge reads no store and writes nothing.
func TestStatuslineTouchesNoStore(t *testing.T) {
	home, proj, projects, tr := hbHome(t)
	writeBeat(beatPath(home, "s1", "hook"), hookBeat{HookError: "x"})
	before, _ := os.ReadDir(healthDir(home))
	b, _ := json.Marshal(map[string]any{"session_id": "s1", "transcript_path": tr, "cwd": proj})
	var w bytes.Buffer
	statusline(bytes.NewReader(b), &w, projects)
	after, _ := os.ReadDir(healthDir(home))
	if !strings.Contains(w.String(), "TRACE: hook error") || len(after) != len(before) || exists(filepath.Join(home, "trace.db")) {
		t.Errorf("%q; files %d then %d", w.String(), len(before), len(after))
	}
}

// SPEC Y3: the status line entry install prints ends with a fallback outside Windows.
func TestInstallPrintsStatuslineFallback(t *testing.T) {
	unix := statuslineCmd("/x/trace", "/h", "linux")
	if !strings.HasPrefix(unix, `"/x/trace" statusline -home "/h" || printf '`) || !strings.Contains(unix, `\033[31mTRACE: not running\033[0m\n`) {
		t.Errorf("unix: %s", unix)
	}
	if win := statuslineCmd("C:/x/trace.exe", "C:/h", "windows"); win != `"C:/x/trace.exe" statusline -home "C:/h"` {
		t.Errorf("windows: %s", win)
	}
}

// SPEC Y4: the start block names each bad session of the last 24 hours in one clipped line, inside the hook limit.
func TestStartBlockSaysNotStoring(t *testing.T) {
	smKeepCfg(t)
	rzNoRoles(t)
	old := activeHome
	t.Cleanup(func() { activeHome = old })
	activeHome = t.TempDir()
	cfg.Scope = ""
	now := time.Now()
	if l := healthLine(activeHome, now); l != "" {
		t.Errorf("no heartbeat: %q", l)
	}
	writeBeat(beatPath(activeHome, "good0000aaaa", "hook"), hookBeat{Cwd: "/w/good"})
	writeBeat(beatPath(activeHome, "bad00000bbbb", "hook"), hookBeat{Cwd: "/w/proj", HookError: "x"})
	writeBeat(beatPath(activeHome, "old00000cccc", "hook"), hookBeat{Cwd: "/w/old", HookError: "x"})
	writeBeat(beatPath(activeHome, "nocwd000dddd", "hook"), hookBeat{HookError: "x"})
	day := now.Add(-25 * time.Hour)
	os.Chtimes(beatPath(activeHome, "old00000cccc", "hook"), day, day)
	l := healthLine(activeHome, now)
	if l != "trace: not storing: bad00000 proj hook error, nocwd000 hook error; see trace stats\n" {
		t.Errorf("line: %q", l)
	}
	for n := range 30 {
		writeBeat(beatPath(activeHome, fmt.Sprintf("many%04d", n), "hook"), hookBeat{Cwd: "/w/" + strings.Repeat("p", 40), HookError: "x"})
	}
	if l := healthLine(activeHome, now); len(l) > 201 || !strings.HasPrefix(l, "trace: not storing: ") {
		t.Errorf("clip: %d %q", len(l), l)
	}
	cwd := t.TempDir()
	db := bgBigStore(t, cwd)
	cfg.BackupTo = "backup.invalid:copies"
	b, _ := json.Marshal(backupState{LastAttempt: now.UTC().Format(time.RFC3339), LastError: strings.Repeat("refused ", 50)})
	mmWrite(t, filepath.Join(activeHome, "backup.json"), string(b))
	var out strings.Builder
	if err := hookBlockWith(db, "new", "startup", projectRole(cwd), "claude-code", cwd, strings.Repeat("w9 ", 60)+"\n", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "trace: not storing: ") || !strings.Contains(out.String(), "daily copy") || len(out.String()) > 9500 {
		t.Errorf("the block at its maximum: %d bytes", len(out.String()))
	}
}

// SPEC Y4: trace stats lists every heartbeat of the last 7 days with its state.
func TestStatsShowsHealth(t *testing.T) {
	home := t.TempDir()
	writeBeat(beatPath(home, "aaaa1111bbbb", "hook"), hookBeat{Cwd: "/w/proj", Version: "trace v9", LastHookAt: "2026-11-30T10:00:00.000000000Z", LastEvent: "Stop", HookError: "boom"})
	writeBeat(beatPath(home, "aaaa1111bbbb", "import"), importBeat{StoredAt: "2026-11-30T10:00:01.000000000Z", ImportError: "bad line"})
	writeBeat(beatPath(home, "cccc2222dddd", "hook"), hookBeat{Cwd: "/w/fine", LastEvent: "SessionEnd"})
	old := time.Now().Add(-8 * 24 * time.Hour)
	writeBeat(beatPath(home, "eeee3333ffff", "hook"), hookBeat{Cwd: "/w/gone"})
	os.Chtimes(beatPath(home, "eeee3333ffff", "hook"), old, old)
	var w bytes.Buffer
	healthStats(home, &w, time.Now())
	s := w.String()
	for _, want := range []string{"-- sessions' health, last 7 days", "session  folder  last_hook  last_stored  state  version  errors",
		"aaaa1111  proj  2026-11-30T10:00:00 Stop  2026-11-30T10:00:01  hook error  trace v9  boom; bad line", "cccc2222  fine"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "eeee3333") {
		t.Errorf("an 8-day-old heartbeat shown:\n%s", s)
	}
}
