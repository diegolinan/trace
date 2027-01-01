package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// unreadable294 makes p unreadable to its owner, or skips where permissions do not stop this user (Windows, root).
func unreadable294(t *testing.T, p string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not stop this user here")
	}
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(p, 0o755) })
}

// prune294 is a served transcripts folder, quiet for two hours, with one session of acme, and prune set to propose
// with Foo approved and the day's line already shown: at a start, only the pending approval would be written.
func prune294(t *testing.T) (projects, settings string) {
	t.Helper()
	dir := t.TempDir()
	projects = filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme", "s1", "subagents"), 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "s1.jsonl"), rec293("s1", "uno"), 0o644)
	os.WriteFile(filepath.Join(projects, "acme", "s1", "subagents", "agent-a.jsonl"), rec293("s1", "sub"), 0o644)
	ppAge(projects, 2*time.Hour)
	settings = filepath.Join(dir, "profile", "settings.json") // the user settings: they serve the memory's scope, acme
	os.MkdirAll(filepath.Dir(settings), 0o755)
	os.WriteFile(settings, []byte("{}\n"), 0o644)
	old, oldHome := cfg, activeHome
	t.Cleanup(func() { cfg, activeHome = old, oldHome })
	activeHome = filepath.Join(dir, "home")
	os.MkdirAll(filepath.Join(activeHome, "nudge"), 0o755)
	os.WriteFile(filepath.Join(activeHome, "config.json"), []byte("{}\n"), 0o644)
	propose := "propose"
	cfg = config{ToolPrune: &propose, Scope: "acme"}
	cfg.Prune.Settings, cfg.Prune.Approved = settings, []string{"Foo"}
	firstNudge(filepath.Join(activeHome, "nudge"), "tools", clockNow().Format("2006-01-02"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "profile"))
	return projects, settings
}

// denies294 says whether the settings file now leaves Foo out.
func denies294(t *testing.T, settings string) bool {
	t.Helper()
	b, _ := os.ReadFile(settings)
	return strings.Contains(string(b), "Foo")
}

// Task 294, criterion 1: the pending approval is written when every watched thing reads (the control), and not when a
// session folder, a main transcript or a subagent's cannot be read.
func TestPruneDoesNotActOnAnUnreadTranscript(t *testing.T) {
	projects, settings := prune294(t)
	if !quiet(projects, "new") {
		t.Fatal("the control is not quiet")
	}
	ppAge(filepath.Join(projects, "acme", "s1", "subagents"), time.Minute)
	if quiet(projects, "new") {
		t.Fatal("the control does not watch the subagent's transcript")
	}
	for _, rel := range []string{"acme/s1", "acme/s1.jsonl", "acme/s1/subagents/agent-a.jsonl"} {
		t.Run(rel, func(t *testing.T) {
			projects, settings = prune294(t)
			unreadable294(t, filepath.Join(projects, filepath.FromSlash(rel)))
			if got := pruneAtStart(hookInput{SessionID: "new"}, projects, filepath.Join(t.TempDir(), "none.db")); got != "" || denies294(t, settings) {
				t.Errorf("wrote through an unreadable %s: %q", rel, got)
			}
			// the candidates, for the day's line and for an approval, are not worked out either (review
			// 4d346b54500725be)
			if _, err := mainSessions(projects, "acme"); err == nil {
				t.Errorf("sessions listed with %s unreadable", rel)
			}
		})
	}
	// a transcript name that leads to a folder opens but is no transcript (review 4d346b54500725be)
	t.Run("a link to a folder", func(t *testing.T) {
		projects, settings := prune294(t)
		link293(t, filepath.Join(projects, "acme", "s1"), filepath.Join(projects, "acme", "s9.jsonl"))
		old := time.Now().Add(-2 * time.Hour) // the folder as old as the rest: only what it is can stop the write
		os.Chtimes(filepath.Join(projects, "acme", "s1"), old, old)
		if got := pruneAtStart(hookInput{SessionID: "new"}, projects, filepath.Join(t.TempDir(), "none.db")); got != "" || denies294(t, settings) {
			t.Errorf("wrote through a transcript that is a folder: %q", got)
		}
	})
	_ = settings
}

// Task 294 (advise trace-292b, trace-294a): an agent or skill declaration that cannot be read leaves its tools
// unknown, so nothing is proposed or written, pending approvals included; an absent agents or skills folder is no
// declaration at all. A folder named like a declaration file fails its read on every system.
func TestPruneDoesNotActOnAnUnreadDeclaration(t *testing.T) {
	projects, settings := prune294(t)
	if got := pruneAtStart(hookInput{SessionID: "new"}, projects, filepath.Join(t.TempDir(), "none.db")); !denies294(t, settings) {
		t.Fatalf("the control, no agents or skills folder, wrote nothing: %q", got)
	}
	for _, rel := range []string{"agents/a.md", "skills/s/SKILL.md"} {
		t.Run(rel, func(t *testing.T) {
			projects, settings := prune294(t)
			os.MkdirAll(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.FromSlash(rel)), 0o755)
			if got := pruneAtStart(hookInput{SessionID: "new"}, projects, filepath.Join(t.TempDir(), "none.db")); got != "" || denies294(t, settings) {
				t.Errorf("wrote with %s unreadable: %q", rel, got)
			}
		})
	}
	t.Run("agents folder", func(t *testing.T) {
		projects, settings := prune294(t)
		agents := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "agents")
		os.MkdirAll(agents, 0o755)
		unreadable294(t, agents)
		if got := pruneAtStart(hookInput{SessionID: "new"}, projects, filepath.Join(t.TempDir(), "none.db")); got != "" || denies294(t, settings) {
			t.Errorf("wrote with the agents folder unreadable: %q", got)
		}
	})
}

// Task 294, criterion 2: install's count says it is incomplete when a folder could not be read, and not otherwise.
func TestInstallCountSaysIncomplete(t *testing.T) {
	dir := t.TempDir()
	projects, codex := filepath.Join(dir, "projects"), filepath.Join(dir, "codex")
	os.MkdirAll(filepath.Join(projects, "acme", "s1", "subagents"), 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "s1.jsonl"), rec293("s1", "uno"), 0o644)
	os.MkdirAll(filepath.Join(codex, "sessions", "2026"), 0o755)
	os.WriteFile(filepath.Join(codex, "sessions", "2026", "rollout-1.jsonl"), []byte("{}\n"), 0o644)
	if n, _, err := onDisk(projects, codex); n != 2 || err != nil {
		t.Fatalf("the control: %d files, %v", n, err)
	}
	if n, _, err := onDisk(filepath.Join(dir, "none"), filepath.Join(dir, "nocodex")); n != 0 || err != nil {
		t.Errorf("absent folders: %d files, %v; absent is no Claude Code, no Codex", n, err)
	}
	for _, rel := range []string{"projects/acme/s1", "codex/sessions/2026"} {
		t.Run(rel, func(t *testing.T) {
			unreadable294(t, filepath.Join(dir, filepath.FromSlash(rel)))
			if _, _, err := onDisk(projects, codex); err == nil {
				t.Errorf("%s unreadable, the count is not said to be incomplete", rel)
			}
			if _, err := rolloutFolders(codex); rel == "codex/sessions/2026" && err == nil {
				t.Errorf("%s unreadable, the rollout count is not said to be incomplete", rel)
			}
		})
	}
}

// Publish review trace-e56c3a25949d-edd6f27e7ab3: a link in skills/ to a file (a README) is no skill and does not stop
// prune; a link to a skill folder is read.
func TestPruneSkillsLinkToAFile(t *testing.T) {
	projects, settings := prune294(t)
	skills := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "skills")
	real := filepath.Join(t.TempDir(), "real") // outside skills/: only the link leads to it (review d43a9dfb20545169)
	os.MkdirAll(real, 0o755)
	os.MkdirAll(skills, 0o755)
	os.WriteFile(filepath.Join(real, "SKILL.md"), []byte("allowed-tools: LinkedTool\n"), 0o644)
	readme := filepath.Join(t.TempDir(), "README.md")
	os.WriteFile(readme, []byte("notes\n"), 0o644)
	link293(t, readme, filepath.Join(skills, "README.md"))
	link293(t, real, filepath.Join(skills, "linked"))
	tools, err := protectedTools()
	if err != nil || !tools["LinkedTool"] {
		t.Errorf("protected %v, %v; want LinkedTool and no error", tools, err)
	}
	if got := pruneAtStart(hookInput{SessionID: "new"}, projects, filepath.Join(t.TempDir(), "none.db")); !denies294(t, settings) {
		t.Errorf("a link to a file in skills stopped prune: %q", got)
	}
}

// Publish review trace-e56c3a25949d-d568e8bfe30c: settings that cannot be read leave what they deny already unknown,
// so no candidates are worked out; a main transcript deleted before it is read is no session.
func TestPruneUnreadSettingsAndDeletedTranscript(t *testing.T) {
	projects, settings := prune294(t)
	os.WriteFile(settings, []byte("{not json"), 0o644)
	if _, err := notProposed(); err == nil {
		t.Error("settings that are not JSON read as denying nothing")
	}
	gone := filepath.Join(projects, "acme", "s7.jsonl")
	if _, err := deferredTools(gone); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a deleted transcript: %v, want fs.ErrNotExist", err)
	}
	// listed, then gone before it is read (review 90ae6e7a90b44b4f)
	listed, err := sessionsOf([]string{filepath.Join(projects, "acme", "s1.jsonl"), gone})
	if _, ok := listed["s1"]; err != nil || len(listed) != 1 || !ok {
		t.Errorf("sessions %v (%v), want s1 only", listed, err)
	}
}
