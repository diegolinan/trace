package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 249 (SPEC Q7): on a disk without hard links a first install's skill cannot go in; it leaves neither its
// .gitignore nor its temporary file alone in the folder, unless an earlier failure left a copy of a skill there, which
// the .gitignore keeps out of commits (advise trace-249).
func TestSkillThatCannotGoInLeavesNoIgnoreAlone(t *testing.T) {
	defer func() { linkSkill = os.Link }()
	linkSkill = func(string, string) error { return os.ErrPermission }
	dir := t.TempDir()
	path := filepath.Join(dir, "skills", "trace", "SKILL.md")
	var out strings.Builder
	if err := writeSkill(path, "trace", t.TempDir(), &out); err == nil {
		t.Error("a skill that did not go in said nothing")
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 0 {
		t.Errorf("left in the skill's folder: %v", left)
	}

	kept := filepath.Join(dir, "project[1]", "trace", "SKILL.md") // brackets: read as they are, not as a pattern
	os.MkdirAll(filepath.Dir(kept), 0o755)
	backup := filepath.Join(filepath.Dir(kept), ".SKILL-123.tmp")
	mmWrite(t, backup, "an earlier skill, with this computer's paths")
	mmWrite(t, filepath.Join(filepath.Dir(kept), ".gitignore"), skillIgnore)
	if err := writeSkill(kept, "trace", t.TempDir(), &out); err == nil {
		t.Error("a skill that did not go in said nothing")
	}
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(kept), ".gitignore")); string(b) != skillIgnore {
		t.Errorf("the .gitignore that keeps an earlier copy out of commits was removed")
	}
}

// Review 62e2b9674cff0742: a SKILL.md another install put there meanwhile keeps the .gitignore.
func TestFailedInstallKeepsTheIgnoreOfAnotherSkill(t *testing.T) {
	defer func() { linkSkill = os.Link }()
	path := filepath.Join(t.TempDir(), "skills", "trace", "SKILL.md")
	linkSkill = func(_, p string) error { mmWrite(t, p, "another install's skill"); return os.ErrPermission }
	var out strings.Builder
	writeSkill(path, "trace", t.TempDir(), &out)
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(path), ".gitignore")); string(b) != skillIgnore {
		t.Errorf("the .gitignore beside another install's skill was removed")
	}
}

// Task 249 (b), Diego #209: an update whose new skill cannot go in, and whose previous one cannot come back, says where
// that copy is, and TRACE's .gitignore stays to keep it out of commits.
func TestUpdateThatLosesTheSkillSaysWhereAndKeepsTheIgnore(t *testing.T) {
	defer func() { linkSkill, restoreSkill = os.Link, os.Link }()
	path := filepath.Join(t.TempDir(), "skills", "trace", "SKILL.md")
	var out strings.Builder
	if err := writeSkill(path, "trace", t.TempDir(), &out); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	fail := func(string, string) error { return os.ErrPermission }
	linkSkill, restoreSkill = fail, fail // neither the new one nor the old one goes in
	err := writeSkill(path, "trace", t.TempDir(), &out)
	if err == nil {
		t.Fatal("a lost skill said nothing")
	}
	var copies []string // read as it is, never as a pattern: a temp folder can hold brackets (review 837be418a303)
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if n := e.Name(); strings.HasPrefix(n, ".SKILL-") && strings.HasSuffix(n, ".tmp") {
			copies = append(copies, filepath.Join(filepath.Dir(path), n))
		}
	}
	if len(copies) != 1 || !strings.Contains(err.Error(), copies[0]) || !strings.Contains(err.Error(), ".gitignore") {
		t.Fatalf("where the previous skill is: %v (copies %v)", err, copies)
	}
	if b, _ := os.ReadFile(copies[0]); string(b) != string(before) {
		t.Errorf("the copy is not the previous skill")
	}
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(path), ".gitignore")); string(b) != skillIgnore {
		t.Errorf("the .gitignore that keeps the copy out of commits is gone")
	}
}

// Review 24136fa5780593cd: an uninstall leaves the .gitignore while a copy an earlier failure left is still there.
func TestUninstallKeepsTheIgnoreOfALeftCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skills", "trace", "SKILL.md")
	var out strings.Builder
	if err := writeSkill(path, "trace", t.TempDir(), &out); err != nil {
		t.Fatal(err)
	}
	mmWrite(t, filepath.Join(filepath.Dir(path), ".SKILL-9.tmp"), "an earlier skill, with this computer's paths")
	if err := removeSkill(path, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the skill was not removed: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(path), ".gitignore")); string(b) != skillIgnore {
		t.Errorf("the .gitignore of a left copy was removed; said %q", out.String())
	}
}
