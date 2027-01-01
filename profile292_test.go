package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// oneFolder says a and b are one folder on disk, however spelled.
func oneFolder(t *testing.T, a, b string) bool {
	t.Helper()
	fa, err := os.Stat(a)
	if err != nil {
		t.Fatalf("%s: %v", a, err)
	}
	fb, err := os.Stat(b)
	if err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return os.SameFile(fa, fb)
}

// Task 292: CLAUDE_CONFIG_DIR or CODEX_HOME spelled through a link and then .. names the folder the kernel names, not
// the decoy a lexical clean names, for the hooks' settings file, the delivery sessions, the Codex daemon, the Codex
// hooks file and prune's protected tools.
func TestProfileThroughALinkAndDotDot(t *testing.T) {
	_, spelled, real, decoy := root263(t, "profile")
	for _, root := range []string{real, decoy} {
		os.MkdirAll(filepath.Join(root, "sessions"), 0o755)
		os.MkdirAll(filepath.Join(root, "packages", "app-server-daemon", "current", "bin"), 0o755)
		os.MkdirAll(filepath.Join(root, "agents"), 0o755)
	}
	os.WriteFile(filepath.Join(real, "agents", "a.md"), []byte("tools: RealTool\n"), 0o644)
	os.WriteFile(filepath.Join(decoy, "agents", "a.md"), []byte("tools: DecoyTool\n"), 0o644)
	t.Setenv("CLAUDE_CONFIG_DIR", spelled)
	t.Setenv("CODEX_HOME", spelled)

	if !oneFolder(t, filepath.Dir(claudeSettings()), real) {
		t.Errorf("hooks' settings in %s, want the folder the kernel names", claudeSettings())
	}
	if !oneFolder(t, claudeSessionsDir(), filepath.Join(real, "sessions")) {
		t.Errorf("delivery reads %s", claudeSessionsDir())
	}
	if !oneFolder(t, filepath.Dir(codexDaemonExe()), filepath.Join(real, "packages", "app-server-daemon", "current", "bin")) {
		t.Errorf("the Codex daemon is %s", codexDaemonExe())
	}
	p, err := planCodexHooks(spelled, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !oneFolder(t, filepath.Dir(p.path), real) {
		t.Errorf("Codex hooks in %s", p.path)
	}
	if tools, _ := protectedTools(); !tools["RealTool"] || tools["DecoyTool"] {
		t.Errorf("prune protects RealTool %v, DecoyTool %v", tools["RealTool"], tools["DecoyTool"])
	}
}

// Task 292: a profile folder not made yet (before install) is named where the kernel will make it: the part up to the
// last ".." resolved, the rest joined to it.
func TestProfileNotMadeYet(t *testing.T) {
	dir, spelled, _, _ := root263(t, "fresh")
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := profileDir(spelled), filepath.Join(base, "real", "fresh"); got != want {
		t.Errorf("profileDir = %s, want %s", got, want)
	}
	if got := profileDir(dir + "/missing/../x"); got != dir+"/missing/../x" {
		t.Errorf("a part the kernel cannot reach became %s", got)
	}
}

// Review 5a814b9b46c72f4e: a profile whose part before ".." the kernel cannot reach keeps its spelling in every path
// made from it, so the kernel fails there and nothing reaches the folder a lexical clean names; a name starting with
// ".." is a name; a folder's own [ is literal for delivery.
func TestProfileJoinsKeepTheKernelsReading(t *testing.T) {
	dir, _, real, _ := root263(t, "profile")
	missing := dir + "/missing/../profile"
	t.Setenv("CLAUDE_CONFIG_DIR", missing)
	t.Setenv("CODEX_HOME", missing)
	for _, p := range []string{claudeSettings(), claudeSessionsDir(), codexDaemonExe()} {
		if !strings.Contains(p, "/missing/../") {
			t.Errorf("%s lost the .. the kernel resolves", p)
		}
	}
	if p, _ := planCodexHooks(missing, "", t.TempDir()); !strings.Contains(p.path, "/missing/../") {
		t.Errorf("Codex hooks at %s", p.path)
	}
	base, _ := filepath.EvalSymlinks(filepath.Dir(real))
	if got, want := profileDir(dir+"/link/../profile/..cache"), filepath.Join(base, "profile", "..cache"); got != want {
		t.Errorf("profileDir = %s, want %s", got, want)
	}
	// review 845f5031698a7a3b: writing there is refused before any folder is made
	if err := writeSettings(claudeSettings(), nil, map[string]any{}); err == nil {
		t.Error("settings written through an unreachable ..")
	}
	if _, err := os.Stat(filepath.Join(dir, "profile")); !os.IsNotExist(err) {
		t.Errorf("a folder was made where a lexical clean points: %v", err)
	}
	// delivery finds the live session of a profile named with [ or \, never another profile's (review 845f5031698a7a3b)
	defer func(f func(int) bool) { processAlive = f }(processAlive)
	processAlive = func(int) bool { return true }
	for _, name := range []string{"[w]", `a\b`} {
		profile := filepath.Join(dir, name)
		os.MkdirAll(filepath.Join(profile, "sessions"), 0o755)
		os.WriteFile(filepath.Join(profile, "sessions", "7.json"), []byte(`{"pid":7,"sessionId":"s7","messagingSocketPath":"/x"}`), 0o644)
		t.Setenv("CLAUDE_CONFIG_DIR", profile)
		if live, err := claudeLive(); err != nil || len(live) != 1 {
			t.Errorf("%s: %d live sessions (%v), want its one", name, len(live), err)
		}
	}
	os.MkdirAll(filepath.Join(dir, "ab", "sessions"), 0o755) // what a\b would match as a pattern
	os.WriteFile(filepath.Join(dir, "ab", "sessions", "8.json"), []byte(`{"pid":8,"sessionId":"s8","messagingSocketPath":"/x"}`), 0o644)
	if live, _ := claudeLive(); len(live) != 1 {
		t.Errorf(`a\b: %d live sessions, want its own only`, len(live))
	}
}

// Review e047f748edf55c49: a relative profile with a reachable ".." (../profile) is named from the working folder,
// resolved, so install writes there.
func TestRelativeProfileDotDot(t *testing.T) {
	dir, _, _, _ := root263(t, "profile")
	os.MkdirAll(filepath.Join(dir, "work"), 0o755)
	t.Chdir(filepath.Join(dir, "work"))
	base, _ := filepath.EvalSymlinks(dir)
	if got, want := profileDir("../profile"), filepath.Join(base, "profile"); got != want {
		t.Errorf("profileDir = %s, want %s", got, want)
	}
	if err := reachable(under(profileDir("../profile"), "settings.json")); err != nil {
		t.Error(err)
	}
}

// Review ce9db32dbbf44dac: install's rollout count reads the Codex home the kernel names; through an unreachable ".."
// it reads none, never the folder a lexical clean names.
func TestRolloutCountThroughALinkAndDotDot(t *testing.T) {
	dir, spelled, real, decoy := root263(t, "codexhome")
	for root, text := range map[string]string{real: codexMain, decoy: codexOther} {
		day := filepath.Join(root, "sessions", "2026", "11", "10")
		os.MkdirAll(day, 0o755)
		os.WriteFile(filepath.Join(day, "rollout-a.jsonl"), []byte(text), 0o644)
	}
	if got, err := rolloutFolders(spelled); len(got) != 1 || got[`D:\Work\acme`] != 1 || err != nil {
		t.Errorf("counted %v (%v), want the real home's one rollout", got, err)
	}
	if got, _ := rolloutFolders(dir + "/missing/../codexhome"); len(got) != 0 {
		t.Errorf("counted %v through an unreachable ..", got)
	}
}

// Review 9f5283c2fdf5a301: prune's settings file spelled through a link and .. protects the tools declared beside
// the file the kernel names, not the decoy's.
func TestPruneSettingsThroughALinkAndDotDot(t *testing.T) {
	_, spelled, real, decoy := root263(t, "profile")
	for root, tool := range map[string]string{real: "RealTool", decoy: "DecoyTool"} {
		os.MkdirAll(filepath.Join(root, "agents"), 0o755)
		os.WriteFile(filepath.Join(root, "agents", "a.md"), []byte("tools: "+tool+"\n"), 0o644)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	defer func(s string) { cfg.Prune.Settings = s }(cfg.Prune.Settings)
	cfg.Prune.Settings = spelled + "/settings.json"
	if tools, _ := protectedTools(); !tools["RealTool"] || tools["DecoyTool"] {
		t.Errorf("prune protects RealTool %v, DecoyTool %v", tools["RealTool"], tools["DecoyTool"])
	}
}

// Review 881f40f76e87c9c2: uninstall with a profile past an unreachable ".." removes nothing in the folder a lexical
// clean names, the skill there included.
func TestUninstallThroughUnreachableDotDot(t *testing.T) {
	dir, _, _, _ := root263(t, "profile")
	skill := filepath.Join(dir, "profile", "skills", "trace", "SKILL.md")
	os.MkdirAll(filepath.Dir(skill), 0o755)
	os.WriteFile(skill, []byte("another profile's skill\n"), 0o644)
	t.Setenv("CLAUDE_CONFIG_DIR", dir+"/missing/../profile")
	if err := (opts{cmd: "uninstall", home: t.TempDir()}).installClaude(); err == nil {
		t.Error("uninstall went on through an unreachable ..")
	}
	if _, err := os.Stat(skill); err != nil {
		t.Errorf("the other profile's skill: %v", err)
	}
}

// Review 1880f761f6dc1ce8: Codex install and uninstall with a home past an unreachable ".." stop before anything.
func TestCodexInstallThroughUnreachableDotDot(t *testing.T) {
	dir, _, _, _ := root263(t, "codexhome")
	home := dir + "/missing/../codexhome"
	if err := installCodex(t.TempDir(), t.TempDir(), home, "hooks", "/bin/trace", "u", false, io.Discard); err == nil || !strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("install: %v", err)
	}
	if err := uninstallCodex(t.TempDir(), t.TempDir(), home, false, io.Discard); err == nil || !strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("uninstall: %v", err)
	}
}

// Publish review trace-95120eae8984-4f96ed85f98b: prune reads the agents and skills of a profile named with [ as
// folders, so their tools stay protected.
func TestPruneReadsABracketedProfile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "[w]")
	os.MkdirAll(filepath.Join(root, "agents"), 0o755)
	os.MkdirAll(filepath.Join(root, "skills", "s"), 0o755)
	os.WriteFile(filepath.Join(root, "agents", "a.md"), []byte("tools: AgentTool\n"), 0o644)
	os.WriteFile(filepath.Join(root, "skills", "s", "SKILL.md"), []byte("allowed-tools: SkillTool\n"), 0o644)
	t.Setenv("CLAUDE_CONFIG_DIR", root)
	if tools, _ := protectedTools(); !tools["AgentTool"] || !tools["SkillTool"] {
		t.Errorf("protected AgentTool %v, SkillTool %v", tools["AgentTool"], tools["SkillTool"])
	}
}
