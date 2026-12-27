package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC Q7 (task 242): install writes TRACE's skill beside the settings it installs into, so the agent sees when to
// search; a reinstall keeps one copy, uninstall removes it, and a skill named trace that TRACE did not write is never
// touched.
func TestSkillInstall(t *testing.T) {
	_, home, proj := icRoot(t)
	skill := filepath.Join(proj, ".claude", "skills", "trace", "SKILL.md")
	out := exInstall(t, home, proj, "-extras", "none")
	b, err := os.ReadFile(skill)
	if err != nil {
		t.Fatalf("no skill after install: %v\n%s", err, out)
	}
	text := string(b)
	desc := text[strings.Index(text, "description: ")+len("description: "):]
	desc = desc[:strings.Index(desc, "\n")]
	if !strings.HasPrefix(text, "---\nname: trace\n") || !strings.Contains(desc[:80], "earlier work") ||
		!strings.Contains(text, " search ") || !strings.Contains(text, " show ") || !strings.Contains(text, `-home "`+home+`"`) ||
		!strings.Contains(text, skillMark) || !strings.Contains(out, skill) {
		t.Fatalf("the skill:\n%s\ninstall said:\n%s", text, out)
	}
	if out = exInstall(t, home, proj, "-extras", "none"); strings.Contains(out, skill) {
		t.Errorf("a reinstall with the same skill rewrote it:\n%s", out)
	}
	if out = exInstall(t, home, proj, "uninstall"); !strings.Contains(out, skill) {
		t.Errorf("uninstall does not say it removed the skill:\n%s", out)
	}
	if _, err := os.Stat(filepath.Dir(skill)); !os.IsNotExist(err) {
		t.Errorf("the skill's folder stays after uninstall: %v", err)
	}

	// someone else's skill named trace: left alone by install and uninstall, and said so
	os.MkdirAll(filepath.Dir(skill), 0o755)
	os.WriteFile(skill, []byte("---\nname: trace\ndescription: mine\n---\n"), 0o644)
	if out = exInstall(t, home, proj, "-extras", "none"); !strings.Contains(out, "not written by TRACE") {
		t.Errorf("install over another skill:\n%s", out)
	}
	exInstall(t, home, proj, "uninstall")
	if b, _ := os.ReadFile(skill); string(b) != "---\nname: trace\ndescription: mine\n---\n" {
		t.Errorf("another skill changed: %q", b)
	}
}

// SPEC Q7 (Codex, advice on task 242): a skill TRACE wrote and the user then edited is theirs: a reinstall and an
// uninstall leave it as it is, and say so; a link where the skill goes is not written through.
func TestSkillEditedOrLinkedIsKept(t *testing.T) {
	_, home, proj := icRoot(t)
	skill := filepath.Join(proj, ".claude", "skills", "trace", "SKILL.md")
	exInstall(t, home, proj, "-extras", "none")
	b, _ := os.ReadFile(skill)
	edited := string(b) + "\n- my own note\n"
	os.WriteFile(skill, []byte(edited), 0o644)
	if out := exInstall(t, home, proj, "-extras", "none"); !strings.Contains(out, "edited") {
		t.Errorf("a reinstall over an edited skill:\n%s", out)
	}
	exInstall(t, home, proj, "uninstall")
	if b, _ := os.ReadFile(skill); string(b) != edited {
		t.Errorf("the edited skill became %q", b)
	}
	os.Remove(skill)
	other := filepath.Join(t.TempDir(), "other.md")
	os.WriteFile(other, []byte("not a skill"), 0o644)
	if err := os.Symlink(other, skill); err != nil {
		t.Skip("no file symlinks here:", err)
	}
	exInstall(t, home, proj, "-extras", "none")
	if b, _ := os.ReadFile(other); string(b) != "not a skill" {
		t.Errorf("written through a link: %q", b)
	}
}

// SPEC Q7 (Codex, advice on task 242): in a folder under git, install keeps its skill, which holds this computer's
// paths, out of the project's commits with a .gitignore in the skill's folder (no git run, G1), and uninstall removes
// both; the checkout's own files are not touched.
func TestSkillKeptOutOfGit(t *testing.T) {
	_, home, proj := icRoot(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here:", err)
	}
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", proj}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	exclude := filepath.Join(proj, ".git", "info", "exclude")
	os.MkdirAll(filepath.Dir(exclude), 0o755)
	os.WriteFile(exclude, []byte("*.log\n"), 0o644)
	exInstall(t, home, proj, "-extras", "none")
	if st := git("status", "--porcelain", "--untracked-files=all"); strings.Contains(st, "SKILL.md") {
		t.Errorf("the skill shows in git status:\n%s", st)
	}
	skillDir := filepath.Join(proj, ".claude", "skills", "trace")
	os.WriteFile(filepath.Join(skillDir, "notes.md"), []byte("mine"), 0o644) // the user's own file there is not hidden
	exInstall(t, home, proj, "-extras", "none")
	if st := git("status", "--porcelain", "--untracked-files=all"); strings.Contains(st, "SKILL.md") || strings.Contains(st, ".gitignore") ||
		!strings.Contains(st, "notes.md") {
		t.Errorf("after a reinstall:\n%s", st)
	}
	os.Remove(filepath.Join(skillDir, "notes.md"))
	exInstall(t, home, proj, "uninstall")
	if _, err := os.Stat(filepath.Join(proj, ".claude", "skills", "trace")); !os.IsNotExist(err) {
		t.Errorf("the skill's folder stays after uninstall: %v", err)
	}
	if b, _ := os.ReadFile(exclude); string(b) != "*.log\n" {
		t.Errorf("the checkout's exclude changed: %q", b)
	}
}

// SPEC Q7 (review 7f26b562): a .gitignore in the skill's folder that TRACE did not write leaves the skill unwritten,
// said so, since it could not keep the skill's paths out of commits; a skills or trace folder that is a link is refused.
func TestSkillNotWrittenUnprotected(t *testing.T) {
	_, home, proj := icRoot(t)
	skillDir := filepath.Join(proj, ".claude", "skills", "trace")
	os.MkdirAll(skillDir, 0o755)
	os.WriteFile(filepath.Join(skillDir, ".gitignore"), []byte("*.log\n"), 0o644)
	if out := exInstall(t, home, proj, "-extras", "none"); !strings.Contains(out, "skill not written") {
		t.Errorf("install beside another .gitignore:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(skillDir, "SKILL.md")); !os.IsNotExist(err) {
		t.Errorf("the skill was written: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(skillDir, ".gitignore")); string(b) != "*.log\n" {
		t.Errorf("the other .gitignore became %q", b)
	}
	os.RemoveAll(skillDir)
	elsewhere := t.TempDir()
	folderLink(t, elsewhere, skillDir)
	exInstall(t, home, proj, "-extras", "none")
	if es, _ := os.ReadDir(elsewhere); len(es) != 0 {
		t.Errorf("written into the linked folder: %v", es)
	}
}

// SPEC Q7 (review 75c2826d): a skill someone makes while install writes TRACE's is never replaced.
func TestSkillMadeMeanwhileIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skills", "trace", "SKILL.md")
	beforeSkillWrite = func(p string) { os.WriteFile(p, []byte("mine"), 0o644) }
	defer func() { beforeSkillWrite = func(string) {} }()
	var out strings.Builder
	if err := writeSkill(path, "trace", t.TempDir(), &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "mine" || !strings.Contains(out.String(), "left alone") {
		t.Errorf("the skill made meanwhile became %q; install said %q", b, out.String())
	}
}

// SPEC Q7 (review 6b576e93): an edit saved after uninstall or a reinstall read TRACE's skill is kept, not removed or
// replaced.
func TestSkillEditedMeanwhileIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skills", "trace", "SKILL.md")
	defer func() { beforeSkillWrite = func(string) {} }()
	for _, c := range []struct {
		name string
		run  func(w *strings.Builder) error
	}{
		{"uninstall", func(w *strings.Builder) error { return removeSkill(path, w) }},
		{"reinstall", func(w *strings.Builder) error { return writeSkill(path, "trace", t.TempDir(), w) }}, // another home: another text
	} {
		beforeSkillWrite = func(string) {}
		var out strings.Builder
		if err := writeSkill(path, "trace", "", &out); err != nil {
			t.Fatal(err)
		}
		beforeSkillWrite = func(p string) { os.WriteFile(p, []byte("my edit"), 0o644) }
		out.Reset()
		if err := c.run(&out); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if b, _ := os.ReadFile(path); string(b) != "my edit" || !strings.Contains(out.String(), "left alone") {
			t.Errorf("%s: the edit became %q; it said %q", c.name, b, out.String())
		}
		os.Remove(path)
	}
}

// SPEC Q7 (review d997d1fc): a reinstall whose new skill cannot go in keeps the previous one; uninstall keeps rules
// saved in the skill's .gitignore after it read it; the skill's rule command puts -home after list, where trace rule
// reads it.
func TestSkillReplaceFailsAndIgnoreEdited(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "skills", "trace", "SKILL.md")
	defer func() { beforeSkillWrite, linkSkill = func(string) {}, os.Link }()
	var out strings.Builder
	home := t.TempDir()
	if err := writeSkill(path, "trace", home, &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "rule list -home") {
		t.Errorf("the rule command:\n%s", b)
	}
	before, _ := os.ReadFile(path)
	linkSkill = func(string, string) error { return os.ErrPermission }
	if err := writeSkill(path, "trace", t.TempDir(), &out); err == nil {
		t.Error("a failed replace said nothing")
	}
	linkSkill = os.Link
	if b, _ := os.ReadFile(path); string(b) != string(before) {
		t.Errorf("the previous skill was lost: %q", b)
	}
	ignore := filepath.Join(filepath.Dir(path), ".gitignore")
	beforeSkillWrite = func(p string) {
		if p == ignore {
			os.WriteFile(p, []byte("my rules\n"), 0o644)
		}
	}
	if err := removeSkill(path, &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(ignore); string(b) != "my rules\n" {
		t.Errorf("the edited .gitignore became %q", b)
	}
}

// SPEC Q7 (review 48ebeafb): the skill names a home other than ~/.trace even when TRACE_HOME made it the default
// where install ran; a skill that cannot be moved aside fails uninstall, said, not forgotten.
func TestSkillHomeAndUnmovable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TRACE_HOME", home)
	if text := skillText("trace", home); !strings.Contains(text, `-home "`+home+`"`) {
		t.Errorf("no -home with TRACE_HOME set:\n%s", text)
	}
	if _, err := captureSkill(filepath.Join(t.TempDir(), "gone", "SKILL.md"), nil); err == nil || errors.Is(err, errSkillChanged) {
		t.Errorf("a skill that cannot be moved: %v", err)
	}
}
