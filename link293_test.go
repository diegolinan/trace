package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// rec293 is one user record of session sid saying text.
func rec293(sid, text string) []byte {
	return []byte(`{"type":"user","uuid":"` + text + `","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"` + sid + `","message":{"role":"user","content":"` + text + `"}}` + "\n")
}

// link293 makes link point at target, or skips where this machine makes no symlinks (Windows without the right).
func link293(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks here:", err)
	}
}

// Task 293, criteria 1 and 2: a transcript that is a link, or a project folder that is a link out of the transcripts
// folder or onto a project out of scope, is not admitted; a transcript not written yet under its own project is.
func TestHookAdmissionRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	for _, p := range []string{"acme", "secret"} {
		os.MkdirAll(filepath.Join(projects, p), 0o755)
	}
	os.MkdirAll(filepath.Join(dir, "elsewhere"), 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "s2.jsonl"), rec293("s2", "ajeno"), 0o644)
	os.WriteFile(filepath.Join(projects, "secret", "s1.jsonl"), rec293("s1", "secreto"), 0o644)
	os.WriteFile(filepath.Join(dir, "elsewhere", "s1.jsonl"), rec293("s1", "afuera"), 0o644)
	os.WriteFile(filepath.Join(projects, "acme", "s4.jsonl"), rec293("s4", "propio"), 0o644)
	link293(t, filepath.Join(projects, "acme", "s2.jsonl"), filepath.Join(projects, "acme", "s1.jsonl"))
	link293(t, filepath.Join(projects, "acme", "gone.jsonl"), filepath.Join(projects, "acme", "s5.jsonl"))
	link293(t, filepath.Join(projects, "secret"), filepath.Join(projects, "acme-secret"))
	link293(t, filepath.Join(dir, "elsewhere"), filepath.Join(projects, "acme-out"))
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = "acme"
	for _, c := range []struct {
		sid, transcript string
		want            bool
	}{
		{"s4", filepath.Join(projects, "acme", "s4.jsonl"), true},           // its own plain transcript
		{"s3", filepath.Join(projects, "acme", "s3.jsonl"), true},           // not written yet (criterion 2)
		{"s1", filepath.Join(projects, "acme", "s1.jsonl"), false},          // a link to another session's transcript
		{"s5", filepath.Join(projects, "acme", "s5.jsonl"), false},          // a dangling link
		{"s1", filepath.Join(projects, "acme-secret", "s1.jsonl"), false},   // a folder linked onto a project out of scope
		{"s1", filepath.Join(projects, "acme-out", "s1.jsonl"), false},      // a folder linked out of the transcripts folder
		{"s1", filepath.Join(projects, "acme-nofolder", "s1.jsonl"), false}, // no such folder: nothing to vouch for it
	} {
		if got := ownTranscriptInScope(hookInput{SessionID: c.sid, Transcript: c.transcript}, projects); got != c.want {
			t.Errorf("%s as %s: admitted %v, want %v", c.transcript, c.sid, got, c.want)
		}
	}
}

// Task 293 on Windows: a project folder that is a junction out of the transcripts folder is not admitted.
func TestHookAdmissionRefusesAJunction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("junctions are Windows'")
	}
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(projects, 0o755)
	os.MkdirAll(filepath.Join(dir, "elsewhere"), 0o755)
	os.WriteFile(filepath.Join(dir, "elsewhere", "s1.jsonl"), rec293("s1", "afuera"), 0o644)
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(projects, "acme"), filepath.Join(dir, "elsewhere")).CombinedOutput(); err != nil {
		t.Skip("no junction:", err, string(out))
	}
	old := cfg
	defer func() { cfg = old }()
	cfg.Scope = "acme"
	if ownTranscriptInScope(hookInput{SessionID: "s1", Transcript: filepath.Join(projects, "acme", "s1.jsonl")}, projects) {
		t.Error("a transcript through a junction out of the transcripts folder was admitted")
	}
}

// Task 293, criterion 3, and the restore paths of its notes (review c6bc196d16ed22a7): an import or a restore does not
// read a transcript that is a link, so no other file is stored under the link's name.
func TestImportSkipsALinkedTranscript(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "other.jsonl"), rec293("s7", "prestado"), 0o644)
	for _, trigger := range []string{"import", "restore"} {
		root := filepath.Join(dir, trigger)
		os.MkdirAll(filepath.Join(root, "acme"), 0o755)
		os.WriteFile(filepath.Join(root, "acme", "s6.jsonl"), rec293("s6", "propio"), 0o644)
		link293(t, filepath.Join(dir, "other.jsonl"), filepath.Join(root, "acme", "s7.jsonl"))
		db := filepath.Join(dir, trigger+".db")
		runImport(h264DB(t, db), root, filepath.Join(root, ".claude", "history.jsonl.gz"), "", "", "", trigger)
		if n := countEvents(t, db, "propio"); n != "1" {
			t.Errorf("%s: %s events from the plain transcript, want 1", trigger, n)
		}
		if n := countEvents(t, db, "prestado"); n != "0" {
			t.Errorf("%s: %s events read through a linked transcript", trigger, n)
		}
	}
}

// Task 293 (advise trace-293a): the open itself refuses a link at the last name, so one swapped in after the look is
// not read; a plain file and a hard link open.
func TestOpenNoLink(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "a.jsonl")
	os.WriteFile(plain, rec293("s1", "x"), 0o644)
	if f, err := openNoLink(plain); err != nil {
		t.Errorf("a plain file: %v", err)
	} else {
		f.Close()
	}
	if err := os.Link(plain, filepath.Join(dir, "hard.jsonl")); err == nil {
		if f, err := openNoLink(filepath.Join(dir, "hard.jsonl")); err != nil {
			t.Errorf("a hard link: %v", err)
		} else {
			f.Close()
		}
	}
	link293(t, plain, filepath.Join(dir, "l.jsonl"))
	if f, err := openNoLink(filepath.Join(dir, "l.jsonl")); !errors.Is(err, errLink) {
		if f != nil {
			f.Close()
		}
		t.Errorf("a link: %v, want errLink", err)
	}
}
