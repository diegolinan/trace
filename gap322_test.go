package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 322: an import with no raw folder reads on past the copy's end; the next import with one copies the file whole,
// so the copy is the file, with no gap where the uncopied read was.
func TestImportWithoutRawLeavesNoGap(t *testing.T) {
	for _, second := range []bool{true, false} {
		dir := t.TempDir()
		projects, raw := filepath.Join(dir, "projects"), filepath.Join(dir, "raw")
		f := filepath.Join(projects, "acme", "s1.jsonl")
		os.MkdirAll(filepath.Dir(f), 0o755)
		add := func(text string) {
			h, _ := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			h.WriteString(`{"type":"user","sessionId":"s1","message":{"role":"user","content":"` + text + `"}}` + "\n")
			h.Close()
		}
		db := h264DB(t, filepath.Join(dir, "m.db"))
		add("uno")
		for _, step := range []string{raw, "", raw} {
			if step == raw && second && strings.Contains(fileText(t, f), "dos") {
				add("tres")
			}
			if err := runImport(db, projects, "", "", step, "", "test"); err != nil {
				t.Fatal(err)
			}
			if step == raw && !strings.Contains(fileText(t, f), "dos") {
				add("dos")
			}
		}
		copy := filepath.Join(raw, "acme", "s1.jsonl.gz")
		if got, want := gunzipAll(t, copy), fileText(t, f); got != want {
			t.Errorf("second append %v: the copy is %q, want the file %q", second, got, want)
		}
	}
}

// Publish review trace-9abbe68e8e10-7e72c9e5b55c: a transcript first read with no raw folder has no copy yet; the next
// import with one copies it whole, with or without new lines since.
func TestFirstReadWithoutRawIsCopiedWhole(t *testing.T) {
	for _, more := range []bool{true, false} {
		dir := t.TempDir()
		projects, raw := filepath.Join(dir, "projects"), filepath.Join(dir, "raw")
		f := filepath.Join(projects, "acme", "s1.jsonl")
		os.MkdirAll(filepath.Dir(f), 0o755)
		line := func(text string) string {
			return `{"type":"user","sessionId":"s1","message":{"role":"user","content":"` + text + `"}}` + "\n"
		}
		db := h264DB(t, filepath.Join(dir, "m.db"))
		os.WriteFile(f, []byte(line("uno")), 0o644)
		if err := runImport(db, projects, "", "", "", "", "test"); err != nil {
			t.Fatal(err)
		}
		if more {
			os.WriteFile(f, []byte(line("uno")+line("dos")), 0o644)
		}
		if err := runImport(db, projects, "", "", raw, "", "test"); err != nil {
			t.Fatal(err)
		}
		copy := filepath.Join(raw, "acme", "s1.jsonl.gz")
		if !fileExists(copy) {
			t.Errorf("new lines %v: no copy", more)
			continue
		}
		if got, want := gunzipAll(t, copy), fileText(t, f); got != want {
			t.Errorf("new lines %v: the copy is %q, want the file %q", more, got, want)
		}
	}
}

// Mutator on task 322: a file emptied while an import had no raw folder, then read with raw copies and nothing new,
// keeps no copy of what it held before.
func TestEmptiedWithoutRawKeepsNoStaleCopy(t *testing.T) {
	dir := t.TempDir()
	projects, raw := filepath.Join(dir, "projects"), filepath.Join(dir, "raw")
	f := filepath.Join(projects, "acme", "s1.jsonl")
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, []byte(`{"type":"user","sessionId":"s1","message":{"role":"user","content":"viejo"}}`+"\n"), 0o644)
	db := h264DB(t, filepath.Join(dir, "m.db"))
	for _, archive := range []string{raw, "", raw} {
		if archive == "" {
			os.WriteFile(f, nil, 0o644)
		}
		if err := runImport(db, projects, "", "", archive, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if copy := filepath.Join(raw, "acme", "s1.jsonl.gz"); fileExists(copy) && strings.Contains(gunzipAll(t, copy), "viejo") {
		t.Errorf("the copy still holds what the file held before it was emptied: %q", gunzipAll(t, copy))
	}
}

// Mutator on task 322: an empty transcript was read but holds nothing, so it has no raw copy.
func TestEmptyTranscriptHasNoCopy(t *testing.T) {
	dir := t.TempDir()
	projects, raw := filepath.Join(dir, "projects"), filepath.Join(dir, "raw")
	f := filepath.Join(projects, "acme", "s1.jsonl")
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, nil, 0o644)
	db := h264DB(t, filepath.Join(dir, "m.db"))
	for range 2 {
		if err := runImport(db, projects, "", "", raw, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(raw, "acme")); len(entries) != 0 {
		t.Errorf("an empty transcript has %d raw copies, want none", len(entries))
	}
}
