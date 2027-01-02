package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// short262 is the 8.3 form of p, or "" when the volume keeps none.
func short262(p string) string {
	in, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return ""
	}
	buf := make([]uint16, 1024)
	n, err := windows.GetShortPathName(in, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || n >= uint32(len(buf)) { // longer than the buffer: n is the size it needs (review 05fceeaad038313f)
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

// Review trace-d4bd9fcb4c10-8ab5ce9c3880: a root given with the extended prefix (\\?\) keeps it, so a folder whose name
// only that prefix can spell (a trailing dot) is never taken for the folder Win32 would read without it.
func TestExtendedPathKeepsItsFolder(t *testing.T) {
	base := t.TempDir()
	dotted := `\\?\` + filepath.Join(base, "project.")
	if err := os.Mkdir(dotted, 0o755); err != nil {
		t.Skip(err)
	}
	os.Mkdir(filepath.Join(base, "project"), 0o755)
	got, err := sourcePath(dotted)
	if err != nil || got == filepath.Join(base, "project") || !strings.HasSuffix(got, "project.") {
		t.Errorf("sourcePath(%s) = %q, %v; want the dotted folder", dotted, got, err)
	}
}

// Review 70293024e3040330: the Codex root given extended (\\?\) and the transcript root plain name one folder: its
// rollout is the Codex reader's, one row, read once.
func TestExtendedCodexRootOwnsItsRollouts(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	os.WriteFile(filepath.Join(home, "sessions", "rollout-1.jsonl"), []byte(rolloutText("r262x", home, "NONCE_EXTENDED", 1)), 0o644)
	for i := 0; i < 2; i++ {
		if err := runImport(db, home, "", `\\?\`+home, "", "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, db, "select count(*) from source_file where path like '%rollout-1.jsonl'"); n != 1 {
		t.Errorf("%d rows for the rollout, want 1", n)
	}
	if n := count(t, db, "select count(*) from event where text like '%NONCE_EXTENDED%'"); n != 1 {
		t.Errorf("the rollout's turn stored %d times, want 1", n)
	}
}

// Review 2a3a8e39f18a2129: a folder given plain once and extended (\\?\) once is one row; a junction to a folder only
// the prefix can spell (a trailing dot) resolves to that folder, not to the one Win32 would read without it.
func TestExtendedPrefixKeptOnlyWhereItNamesAnother(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	os.WriteFile(filepath.Join(home, "sessions", "rollout-1.jsonl"), []byte(rolloutText("r262p", home, "NONCE_PLAIN", 1)), 0o644)
	for _, codex := range []string{home, `\\?\` + home} {
		if err := runImport(db, "", "", codex, "", "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, db, "select count(*) from source_file where path like '%rollout-1.jsonl'"); n != 1 {
		t.Errorf("%d rows for the rollout, want 1", n)
	}

	base := t.TempDir()
	dotted := `\\?\` + filepath.Join(base, "project.")
	if err := os.Mkdir(dotted, 0o755); err != nil {
		t.Skip(err)
	}
	os.Mkdir(filepath.Join(base, "project"), 0o755)
	link := filepath.Join(base, "link")
	junction262(t, link, `\??\`+filepath.Join(base, "project.")) // mklink would drop the dot from the target
	got, err := sourcePath(link)
	want, _ := os.Stat(dotted)
	if st, serr := os.Stat(got); err != nil || serr != nil || !os.SameFile(st, want) { // the folder it opens, not its text
		t.Errorf("sourcePath(link to %s) = %q, %v; it opens another folder (%v)", dotted, got, err, serr)
	}
}

// junction262 makes link a junction whose target is the NT path target, as written: no Win32 normalization.
func junction262(t *testing.T, link, target string) {
	t.Helper()
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	name, _ := windows.UTF16FromString(target) // with its NUL
	n := len(name) * 2
	buf := make([]byte, 16+2*n)
	le := func(off int, v uint32, size int) {
		for i := 0; i < size; i++ {
			buf[off+i] = byte(v >> (8 * i))
		}
	}
	le(0, 0xA0000003, 4)    // IO_REPARSE_TAG_MOUNT_POINT
	le(4, uint32(8+2*n), 2) // data length
	le(8, 0, 2)             // substitute name offset
	le(10, uint32(n-2), 2)  // substitute name length, no NUL
	le(12, uint32(n), 2)    // print name offset
	le(14, uint32(n-2), 2)  // print name length
	for i, c := range name {
		le(16+2*i, uint32(c), 2)
		le(16+n+2*i, uint32(c), 2)
	}
	p, _ := windows.UTF16PtrFromString(link)
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	var done uint32
	if err := windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &buf[0], uint32(len(buf)), nil, 0, &done, nil); err != nil {
		t.Skip("cannot write a junction here:", err)
	}
}

// Advise trace-262aa: project. beside project in sessions, each with its own rollout: both read, each under a path
// that opens it, whether the Codex root is given plain or extended.
func TestDottedFolderBesideItsPlainTwin(t *testing.T) {
	for _, extended := range []bool{false, true} {
		_, db, _ := setup(t)
		home := filepath.Join(t.TempDir(), "home")
		os.MkdirAll(filepath.Join(home, "sessions", "project"), 0o755)
		if err := os.Mkdir(`\\?\`+filepath.Join(home, "sessions", "project."), 0o755); err != nil {
			t.Skip(err)
		}
		os.WriteFile(filepath.Join(home, "sessions", "project", "rollout-1.jsonl"), []byte(rolloutText("r262tw1", home, "NONCE_PLAINTWIN", 1)), 0o644)
		os.WriteFile(`\\?\`+filepath.Join(home, "sessions", "project.", "rollout-1.jsonl"), []byte(rolloutText("r262tw2", home, "NONCE_DOTTEDTWIN", 1)), 0o644)
		root := home
		if extended {
			root = `\\?\` + home
		}
		if err := runImport(db, "", "", root, "", "", "test"); err != nil {
			t.Fatal(err)
		}
		for _, nonce := range []string{"NONCE_PLAINTWIN", "NONCE_DOTTEDTWIN"} {
			if n := count(t, db, "select count(*) from event where text like ?", "%"+nonce+"%"); n != 1 {
				t.Errorf("extended root %v: %s stored %d times, want 1", extended, nonce, n)
			}
		}
	}
}

// Publish review trace-d4bd9fcb4c10-5becaf8ba12c: a prompt log given extended whose name only the prefix can spell
// (history.jsonl. beside history.jsonl) resolves to a path that opens it, not its twin.
func TestDottedLogBesideItsPlainTwin(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "history.jsonl"), []byte("plain\n"), 0o644)
	dotted := `\\?\` + filepath.Join(dir, "history.jsonl.")
	if err := os.WriteFile(dotted, []byte("dotted\n"), 0o644); err != nil {
		t.Skip(err)
	}
	got, err := sourceFile(dotted)
	want, _ := os.Stat(dotted)
	if st, serr := os.Stat(got); err != nil || serr != nil || !os.SameFile(st, want) {
		t.Errorf("sourceFile(%s) = %q, %v; it opens another file (%v)", dotted, got, err, serr)
	}
	// given plain, the trailing dot means what Windows makes of it: history.jsonl (review ca3cbfdee4e797ac)
	plainGiven := filepath.Join(dir, "history.jsonl.")
	got, err = sourceFile(plainGiven)
	if got != filepath.Join(dir, "history.jsonl") || err != nil {
		t.Errorf("sourceFile(%s) = %q, %v; want %s", plainGiven, got, err, filepath.Join(dir, "history.jsonl"))
	}
}
