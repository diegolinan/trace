package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// root263 is a folder holding a real place reached through a link and a decoy at the place a lexical clean of
// <dir>/link/../<name> names: the kernel resolves link first, then "..", so the root is real/<name>, never <dir>/<name>.
func root263(t *testing.T, name string) (dir, spelled, real, decoy string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves .. by name")
	}
	dir = t.TempDir()
	os.MkdirAll(filepath.Join(dir, "real", "sub"), 0o755)
	if err := os.Symlink(filepath.Join(dir, "real", "sub"), filepath.Join(dir, "link")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	return dir, dir + "/link/../" + name, filepath.Join(dir, "real", name), filepath.Join(dir, name)
}

func countEvents(t *testing.T, path, text string) string {
	t.Helper()
	db := h264DB(t, path)
	return mutStr(t, db, `select count(*) from event where text like '%`+text+`%'`)
}

// Task 263: a -projects root spelled through a link and then .. reads the folder the kernel names, not the decoy a
// lexical clean names, and stores paths under it.
func TestProjectsRootThroughALinkAndDotDot(t *testing.T) {
	dir, spelled, real, decoy := root263(t, "projects")
	rec := func(text string) []byte {
		return []byte(`{"type":"user","uuid":"` + text + `","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"` + text + `"}}` + "\n")
	}
	for root, text := range map[string]string{real: "verdadero", decoy: "senuelo"} {
		os.MkdirAll(filepath.Join(root, "acme"), 0o755)
		os.WriteFile(filepath.Join(root, "acme", "s9.jsonl"), rec(text), 0o644)
	}
	db := filepath.Join(dir, "m.db")
	if err := runImport(h264DB(t, db), spelled, filepath.Join(dir, "none", "history.jsonl"), "", "", "", "import"); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(t, db, "verdadero"); n != "1" {
		t.Errorf("%s events from the folder the kernel names, want 1", n)
	}
	if n := countEvents(t, db, "senuelo"); n != "0" {
		t.Errorf("%s events from the decoy", n)
	}
}

// Task 263, advise trace-263: a -codex home spelled through a link and then .. reads its sessions, archived sessions
// and session index from the folder the kernel names; through a dangling link nothing is read, the decoy neither.
func TestCodexRootThroughALinkAndDotDot(t *testing.T) {
	dir, spelled, real, decoy := root263(t, "codexhome")
	for root, text := range map[string]string{real: codexMain, decoy: codexOther} {
		day := filepath.Join(root, "sessions", "2026", "11", "10")
		os.MkdirAll(day, 0o755)
		os.WriteFile(filepath.Join(day, "rollout-a.jsonl"), []byte(text), 0o644)
	}
	db := filepath.Join(dir, "m.db")
	if err := runImport(h264DB(t, db), filepath.Join(dir, "none"), "", spelled, "", "", "import"); err != nil {
		t.Fatal(err)
	}
	if n := mutStr(t, h264DB(t, db), `select count(*) from session where id = 't-main'`); n != "1" {
		t.Errorf("%s sessions from the home the kernel names, want 1", n)
	}
	if n := mutStr(t, h264DB(t, db), `select count(*) from session where id = 't-other'`); n != "0" {
		t.Errorf("%s sessions from the decoy", n)
	}
	// the decoy's thread stored first, with no name yet, so a read of the decoy's index would show (review
	// bf77f901ea4efbe0)
	db2 := filepath.Join(dir, "m2.db")
	if err := runImport(h264DB(t, db2), filepath.Join(dir, "none"), "", decoy, "", "", "import"); err != nil {
		t.Fatal(err)
	}
	os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "dangling"))
	os.WriteFile(filepath.Join(decoy, "session_index.jsonl"), []byte(`{"id":"t-other","thread_name":"senuelo","updated_at":"2026-11-10T12:00:00Z"}`+"\n"), 0o644)
	os.WriteFile(filepath.Join(decoy, "sessions", "2026", "11", "10", "rollout-b.jsonl"), []byte(codexMain), 0o644)
	if err := runImport(h264DB(t, db2), filepath.Join(dir, "none"), "", dir+"/dangling/../codexhome", "", "", "import"); err != nil {
		t.Fatal(err)
	}
	if n := mutStr(t, h264DB(t, db2), `select count(*) from session_name where name = 'senuelo'`); n != "0" {
		t.Errorf("the decoy's index named a thread through a dangling link")
	}
	if n := mutStr(t, h264DB(t, db2), `select count(*) from session where id = 't-main'`); n != "0" {
		t.Errorf("a rollout added to the decoy was read through a dangling link")
	}
}

// Review 322d34eb8b10ba64: a root the kernel cannot pass through is not read, even where EvalSymlinks could drop its
// ".."; restore takes its transcripts and its prompt log from the one folder the kernel names.
func TestRootThroughALinkAndDotDotEdges(t *testing.T) {
	dir, spelled, real, decoy := root263(t, "raw")
	os.MkdirAll(filepath.Join(dir, "locked", "x"), 0o755)
	os.MkdirAll(filepath.Join(dir, "projects", "acme"), 0o755)
	os.WriteFile(filepath.Join(dir, "projects", "acme", "s9.jsonl"), []byte(`{"type":"user","uuid":"u9","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"senuelo"}}`+"\n"), 0o644)
	os.Chmod(filepath.Join(dir, "locked"), 0o600)
	defer os.Chmod(filepath.Join(dir, "locked"), 0o755)
	if _, err := os.Stat(dir + "/locked/../projects"); err == nil {
		t.Log("this user passes through a folder without search permission (root?): the lock part is not checked")
	} else {
		db := filepath.Join(dir, "m.db")
		if err := runImport(h264DB(t, db), dir+"/locked/../projects", filepath.Join(dir, "none", "history.jsonl"), "", "", "", "import"); err == nil {
			t.Error("a root the kernel cannot reach imported without an error")
		}
		if n := countEvents(t, db, "senuelo"); n != "0" {
			t.Errorf("%s events from the folder EvalSymlinks named", n)
		}
	}
	for root, text := range map[string]string{real: "verdadero", decoy: "senuelo"} {
		os.MkdirAll(filepath.Join(root, ".claude"), 0o755)
		os.WriteFile(filepath.Join(root, ".claude", "history.jsonl.gz"), gzipText(t, h264Line("pedido "+text, `D:\Work\acme`, "s1", 1)), 0o644)
	}
	home := filepath.Join(dir, "home")
	os.MkdirAll(home, 0o755)
	if _, errOut, code := runTrace(t, home, "", nil, "restore", "-archive", spelled); code != 0 {
		t.Fatalf("restore: exit %d\n%s", code, errOut)
	}
	out, _, _ := runTrace(t, home, "", nil, "search", "-all", "pedido")
	if !strings.Contains(out, "verdadero") || strings.Contains(out, "senuelo") {
		t.Errorf("restore read the prompt log from the wrong archive:\n%s", out)
	}
}

// Review a317a94e2ff02532: CLAUDE_CONFIG_DIR spelled through a link and then .. gives default -projects and -history
// paths that keep the .., so the import reads the profile the kernel names, not the decoy.
func TestClaudeConfigDirThroughALinkAndDotDot(t *testing.T) {
	dir, spelled, real, decoy := root263(t, "claude")
	for root, text := range map[string]string{real: "verdadero", decoy: "senuelo"} {
		os.MkdirAll(filepath.Join(root, "projects", "acme"), 0o755)
		os.WriteFile(filepath.Join(root, "projects", "acme", "s9.jsonl"), []byte(`{"type":"user","uuid":"`+text+`","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"sesion `+text+`"}}`+"\n"), 0o644)
		os.WriteFile(filepath.Join(root, "history.jsonl"), []byte(h264Line("pedido "+text, `D:\Work\acme`, "s1", 1)), 0o644)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", spelled)
	o := &opts{home: filepath.Join(dir, "tracehome"), given: map[string]bool{}}
	o.defaults() // the defaults a command takes, not under alone (advise trace-263b)
	if o.projects != spelled+"/projects" || o.history != spelled+"/history.jsonl" {
		t.Fatalf("defaults %q, %q keep no ..", o.projects, o.history)
	}
	db := filepath.Join(dir, "m.db")
	if err := runImport(h264DB(t, db), o.projects, o.history, "", "", "", "import"); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(t, db, "verdadero"); n != "2" {
		t.Errorf("%s events from the profile the kernel names, want the session's and the prompt's", n)
	}
	if n := countEvents(t, db, "senuelo"); n != "0" {
		t.Errorf("%s events from the decoy", n)
	}
}

// Review 9ace57fb96085b83: hook admission reads the transcripts folder as the import does: a transcript of the
// profile the kernel names is admitted, spelled with the .. or resolved; one under the decoy is not.
func TestHookAdmissionThroughALinkAndDotDot(t *testing.T) {
	_, spelled, real, decoy := root263(t, "claude")
	for _, root := range []string{real, decoy} {
		os.MkdirAll(filepath.Join(root, "projects", "acme"), 0o755)
		os.WriteFile(filepath.Join(root, "projects", "acme", "s9.jsonl"), []byte("{}\n"), 0o644)
	}
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = ""
	projects := spelled + "/projects"
	for transcript, want := range map[string]bool{
		spelled + "/projects/acme/s9.jsonl":                true,
		filepath.Join(real, "projects", "acme", "s9.jsonl"):  true,
		filepath.Join(decoy, "projects", "acme", "s9.jsonl"): false,
	} {
		if got := ownTranscriptInScope(hookInput{SessionID: "s9", Transcript: transcript}, projects); got != want {
			t.Errorf("%s admitted %v, want %v", transcript, got, want)
		}
	}
}

// A session's transcript spelled with the .. is admitted before its file is written (SessionStart).
func TestHookAdmissionBeforeTheTranscriptExists(t *testing.T) {
	_, spelled, real, _ := root263(t, "claude")
	os.MkdirAll(filepath.Join(real, "projects", "acme"), 0o755)
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = ""
	if !ownTranscriptInScope(hookInput{SessionID: "s9", Transcript: spelled + "/projects/acme/s9.jsonl"}, spelled+"/projects") {
		t.Error("a transcript not yet written was refused")
	}
}

// Review 715b6bd7c66cddec: a subagent path that a link and .. lead into another session's folder is that session's,
// not the caller's; a project "folder" that is a file admits nothing.
func TestHookAdmissionOwnerAfterResolution(t *testing.T) {
	_, spelled, real, _ := root263(t, "claude")
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = ""
	p := filepath.Join(real, "projects")
	os.MkdirAll(filepath.Join(p, "acme", "A", "subagents"), 0o755)
	os.MkdirAll(filepath.Join(p, "acme", "B", "subagents", "child"), 0o755)
	if err := os.Symlink(filepath.Join(p, "acme", "B", "subagents", "child"), filepath.Join(p, "acme", "A", "subagents", "link")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	borrowed := p + "/acme/A/subagents/link/../agent-x.jsonl"
	if ownTranscriptInScope(hookInput{SessionID: "A", Transcript: borrowed}, p) {
		t.Error("a path into session B's folder was admitted for session A")
	}
	if !ownTranscriptInScope(hookInput{SessionID: "B", Transcript: borrowed}, p) {
		t.Error("session B's own subagent path was refused")
	}
	os.WriteFile(filepath.Join(real, "projects", "plain"), []byte("x"), 0o644)
	if ownTranscriptInScope(hookInput{SessionID: "s9", Transcript: spelled + "/projects/plain/s9.jsonl"}, spelled+"/projects") {
		t.Error("a transcript under a file was admitted")
	}
}

// Publish review trace-032655db405d-e68bee84ad5d: a relative transcripts folder with a kernel-only .. admits its own
// session's transcript given by its absolute path.
func TestHookAdmissionRelativeRoot(t *testing.T) {
	dir, _, real, _ := root263(t, "claude")
	os.MkdirAll(filepath.Join(real, "projects", "acme"), 0o755)
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = ""
	t.Chdir(dir)
	// a link to a relative target: EvalSymlinks then answers a relative path for a relative one
	if err := os.Symlink(filepath.Join("real", "sub"), "rlink"); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if !ownTranscriptInScope(hookInput{SessionID: "s9", Transcript: filepath.Join(real, "projects", "acme", "s9.jsonl")}, "rlink/../claude/projects") {
		t.Error("a relative root refused its own session's absolute transcript")
	}
}

// Review 03daf4394e84b8d8: a relative transcripts folder with no .. admits its own session's absolute transcript, on
// every system.
func TestHookAdmissionRelativeRootNoDotDot(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "claude", "projects", "acme"), 0o755)
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = ""
	t.Chdir(dir)
	in := hookInput{SessionID: "s9", Transcript: filepath.Join(dir, "claude", "projects", "acme", "s9.jsonl")}
	if !ownTranscriptInScope(in, filepath.Join("claude", "projects")) {
		t.Error("a relative root refused its own session's absolute transcript")
	}
	in.Transcript = filepath.Join(dir, "claude", "elsewhere", "s9.jsonl")
	if ownTranscriptInScope(in, filepath.Join("claude", "projects")) {
		t.Error("a transcript outside the relative root was admitted")
	}
}

// Review 0088f56c40983a80: on Windows a drive-less rooted folder (\x\projects) is on the current drive, not under the
// working directory.
func TestHookAdmissionDriveRootedRoot(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("a drive-less rooted path is Windows'")
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "claude", "projects", "acme"), 0o755)
	os.MkdirAll(filepath.Join(dir, "work", "claude", "projects", "acme"), 0o755)
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = ""
	t.Chdir(filepath.Join(dir, "work"))
	rooted := strings.TrimPrefix(filepath.Join(dir, "claude", "projects"), filepath.VolumeName(dir))
	in := hookInput{SessionID: "s9", Transcript: filepath.Join(dir, "claude", "projects", "acme", "s9.jsonl")}
	if !ownTranscriptInScope(in, rooted) {
		t.Errorf("%s refused its own transcript", rooted)
	}
	in.Transcript = filepath.Join(dir, "work", "claude", "projects", "acme", "s9.jsonl")
	if ownTranscriptInScope(in, rooted) {
		t.Errorf("%s admitted a transcript under the working directory", rooted)
	}
}

// Review 7de68accedad5258: on Windows a transcript at a drive's root is not under a ".." transcripts folder, and a
// drive-less rooted folder compares with a relative transcript under it.
func TestHookAdmissionWindowsDriveForms(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("drive forms are Windows'")
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "work", "projects", "acme"), 0o755)
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = ""
	t.Chdir(filepath.Join(dir, "work"))
	vol := filepath.VolumeName(dir)
	if ownTranscriptInScope(hookInput{SessionID: "s9", Transcript: vol + `\s9.jsonl`}, "..") {
		t.Error("a transcript at the drive's root was admitted under ..")
	}
	rooted := strings.TrimPrefix(filepath.Join(dir, "work", "projects"), vol)
	if !ownTranscriptInScope(hookInput{SessionID: "s9", Transcript: filepath.Join("projects", "acme", "s9.jsonl")}, rooted) {
		t.Errorf("%s refused its own relative transcript", rooted)
	}
}

// Review 7bb35e978e3a513b: a bare transcript name is in the working folder, as ./name is.
func TestHookAdmissionBareTranscriptName(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows takes both through Abs")
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "projects", "acme"), 0o755)
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = ""
	t.Chdir(filepath.Join(dir, "projects", "acme"))
	if !ownTranscriptInScope(hookInput{SessionID: "s9", Transcript: "s9.jsonl"}, filepath.Join(dir, "projects")) {
		t.Error("a bare transcript name was refused")
	}
}

// Publish review trace-032655db405d-95b7e084d702: prune's quiet check and install's count read the transcripts folder
// the kernel names, as the import does, not a decoy a lexical clean names.
func TestPruneAndInstallCountThroughALinkAndDotDot(t *testing.T) {
	_, spelled, real, decoy := root263(t, "claude")
	os.MkdirAll(filepath.Join(decoy, "projects", "acme"), 0o755)
	os.MkdirAll(filepath.Join(real, "projects", "acme"), 0o755)
	os.WriteFile(filepath.Join(real, "projects", "acme", "other.jsonl"), []byte("{}\n"), 0o644)
	os.MkdirAll(filepath.Join(real, "codex", "sessions"), 0o755)
	os.WriteFile(filepath.Join(real, "codex", "sessions", "rollout-1.jsonl"), []byte("{}\n"), 0o644)
	old := cfg
	defer func() { cfg = old }()
	cfg = config{}
	if quiet(spelled+"/projects", "me") {
		t.Error("prune took the folder as quiet while another session was just written in the real one")
	}
	if n, _, _ := onDisk(spelled+"/projects", spelled+"/codex"); n != 2 {
		t.Errorf("install counted %d files, want the real folder's transcript and rollout", n)
	}
}
