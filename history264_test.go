package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// h264Line is one prompt of a prompt log, in the given project folder.
func h264Line(text, project, session string, n int) string {
	return fmt.Sprintf(`{"display":%q,"timestamp":%d,"project":%q,"sessionId":%q}`+"\n", text, 1762768800000+n*1000, project, session)
}

func h264DB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// h264Restore reads raw back into a new store, as trace restore does, and returns the texts it holds, sorted.
func h264Restore(t *testing.T, raw, scope string) string {
	t.Helper()
	db := h264DB(t, filepath.Join(t.TempDir(), "restored.db"))
	if err := runImport(db, raw, filepath.Join(raw, ".claude", "history.jsonl.gz"), "", "", scope, "restore"); err != nil {
		t.Fatal(err)
	}
	return mutStr(t, db, `select coalesce(group_concat(text, ' | '), '') from (select text from event order by text)`)
}

// h264Files lists raw's files, relative to it, with forward slashes.
func h264Files(raw string) []string {
	var out []string
	filepath.WalkDir(raw, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(raw, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

// Task 264: a prompt log by another name is copied to a place of its own, filtered by the scope like
// history.jsonl, and restore reads it back as a prompt log.
func TestPromptLogByAnotherNameRoundTrip(t *testing.T) {
	for _, scope := range []string{"", "acme"} {
		dir := t.TempDir()
		log := filepath.Join(dir, "prompts.jsonl")
		os.WriteFile(log, []byte(h264Line("pedido acme", `D:\Work\acme`, "s1", 1)+h264Line("pedido ajeno", `D:\Work\other`, "s2", 2)), 0o644)
		raw := filepath.Join(dir, "raw")
		if err := runImport(h264DB(t, filepath.Join(dir, "m.db")), filepath.Join(dir, "projects"), log, "", raw, scope, "import"); err != nil {
			t.Fatal(err)
		}
		files := h264Files(raw)
		if len(files) != 1 || !strings.HasPrefix(files[0], ".claude/prompt-logs/") {
			t.Fatalf("scope %q: copies %v, want one under .claude/prompt-logs", scope, files)
		}
		want := "pedido acme | pedido ajeno"
		if scope != "" {
			want = "pedido acme"
		}
		if got := h264Restore(t, raw, ""); got != want { // no scope: what the copy holds, not what restore filters (review 6e7517d0e110d77f)
			t.Errorf("scope %q: restored %q, want %q", scope, got, want)
		}
	}
}

// Task 264: a history.jsonl in a project folder, read as a transcript, keeps its copy there, apart from the prompt
// log's; restore gives each back as what it was.
func TestHistoryNamedTranscriptHasItsOwnCopy(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "p"), 0o755)
	os.WriteFile(filepath.Join(projects, "p", "history.jsonl"), []byte(`{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"dicho en la sesion"}}`+"\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "claude"), 0o755)
	log := filepath.Join(dir, "claude", "history.jsonl")
	os.WriteFile(log, []byte(h264Line("pedido del log", `D:\Work\acme`, "s1", 1)), 0o644)
	raw := filepath.Join(dir, "raw")
	if err := runImport(h264DB(t, filepath.Join(dir, "m.db")), projects, log, "", raw, "", "import"); err != nil {
		t.Fatal(err)
	}
	if files := strings.Join(h264Files(raw), " "); files != ".claude/history.jsonl.gz p/history.jsonl.gz" {
		t.Fatalf("copies %q", files)
	}
	if got := h264Restore(t, raw, ""); got != "dicho en la sesion | pedido del log" {
		t.Errorf("restored %q", got)
	}
}

// Task 264 (advise trace-264): two logs of one name in two folders keep two copies; a copy recorded elsewhere, or
// never made, is made again where it now goes even with nothing new in the log; a set-aside copy with no copy of its
// log beside it is restored.
func TestPromptLogCopiesApartAndRebuilt(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	var logs []string
	for i, d := range []string{"a", "b"} {
		os.MkdirAll(filepath.Join(dir, d), 0o755)
		log := filepath.Join(dir, d, "prompts.jsonl")
		os.WriteFile(log, []byte(h264Line("pedido "+d, `D:\Work\acme`, "s"+d, i)), 0o644)
		if err := runImport(db, projects, log, "", raw, "", "import"); err != nil {
			t.Fatal(err)
		}
		logs = append(logs, log)
	}
	if files := h264Files(raw); len(files) != 2 {
		t.Fatalf("copies %v, want one per log", files)
	}
	// as a store from before 264 holds them: one copy recorded at a transcript's place, the other never made
	for _, f := range h264Files(raw) {
		os.Remove(filepath.Join(raw, filepath.FromSlash(f)))
	}
	if _, err := db.Exec(`update source_file set archived_as = ? where path = ?`, filepath.Join(raw, "a", "prompts.jsonl.gz"), logs[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update source_file set archived_as = null, archive_bytes = 0 where path = ?`, logs[1]); err != nil {
		t.Fatal(err)
	}
	for _, log := range logs {
		if err := runImport(db, projects, log, "", raw, "", "import"); err != nil {
			t.Fatal(err)
		}
	}
	if got := h264Restore(t, raw, ""); got != "pedido a | pedido b" {
		t.Fatalf("restored %q after rebuilding (copies %v)", got, h264Files(raw))
	}
	src := filepath.Join(raw, filepath.FromSlash(h264Files(raw)[0]))
	if err := os.Rename(src, strings.TrimSuffix(src, ".gz")+".replaced-20261201T000000.gz"); err != nil {
		t.Fatal(err)
	}
	if got := h264Restore(t, raw, ""); got != "pedido a | pedido b" {
		t.Errorf("restored %q with a set-aside copy alone", got)
	}
}

// Review e482499b534342ea: a prompt log that is itself a raw copy (.gz) is read, and not copied, with or without a
// scope: its copy would be compressed twice, which restore cannot read.
func TestGzipPromptLogReadNotCopied(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "prompts.jsonl.gz")
	os.WriteFile(log, gzipText(t, h264Line("pedido comprimido", `D:\Work\acme`, "s1", 1)), 0o644)
	raw := filepath.Join(dir, "raw")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	if err := runImport(db, filepath.Join(dir, "projects"), log, "", raw, "", "import"); err != nil {
		t.Fatal(err)
	}
	if got := mutStr(t, db, `select coalesce(group_concat(text), '') from event`); got != "pedido comprimido" {
		t.Errorf("stored %q", got)
	}
	if files := h264Files(raw); len(files) != 0 {
		t.Errorf("a .gz prompt log was copied: %v", files)
	}
}

// Review e482499b534342ea: off Windows, a path whose ".." only the kernel resolves (through a link) is another
// file than the path cleaned, so it gets another copy.
func TestPromptLogCopyKeepsAKernelDotDot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves .. by name")
	}
	if archivePath("/raw", "", "/work/link/../prompts.jsonl", true, false) == archivePath("/raw", "", "/work/prompts.jsonl", true, false) {
		t.Error("two files share one copy")
	}
}

// gzipText is text gzipped, as a raw copy holds it.
func gzipText(t *testing.T, text string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Review 8882a7d43508eacf: with a scope, a transcript named history.jsonl keeps its own records in its copy and
// restore reads them back; only prompt-log lines of other projects in it are left out.
func TestScopedHistoryNamedTranscriptKeepsItsRecords(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "history.jsonl"), []byte(`{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"dicho en la sesion"}}`+"\n"+
		h264Line("pedido ajeno", `D:\Work\other`, "s2", 2)), 0o644)
	raw := filepath.Join(dir, "raw")
	if err := runImport(h264DB(t, filepath.Join(dir, "m.db")), projects, filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if copied := gunzipAll(t, filepath.Join(raw, "acme", "history.jsonl.gz")); !strings.Contains(copied, "dicho en la sesion") || strings.Contains(copied, "ajeno") {
		t.Errorf("copy %q", copied)
	}
	if got := h264Restore(t, raw, "acme"); got != "dicho en la sesion" {
		t.Errorf("restored %q", got)
	}
}

// Review 62ae9fa5351a8124: under a scope, a line of a transcript named history.jsonl that is a prompt with a null or
// no project, or no JSON at all, is left out of its copy; the transcript's own records stay.
func TestScopedHistoryNamedTranscriptDropsUnscopedPrompts(t *testing.T) {
	im := &importer{scope: "acme"}
	keep := h264Keep(t, im.keepLine("claude-code"))
	for line, want := range map[string]bool{
		`{"type":"user","uuid":"u1","message":{"content":"dicho"}}`: true,
		`{"display":"private prompt","project":null}`:               false,
		`{"display":"private prompt"}`:                              false,
		`{"display":"x","project":"D:\\Work\\acme"}`:                true,
		`not json, private prompt`:                                  false,
		`null`:                                                      false,
		// review 9eb364c3cdac7893: the last spelling decides, as for the store; pasted text is a prompt's
		`{"display":"x","project":"D:\\Work\\acme","Project":"D:\\Work\\private"}`: false,
		`{"sessionId":"s","pastedContents":{"1":{"content":"private text"}}}`:      false,
		`{"type":"user","sessionId":"s","pastedContents":{"1":{"content":"x"}}}`:   false,
		`{"sessionId":"s","message":{"content":"no type"}}`:                        false,
		`{"type":"user","diſplay":"private prompt","sessionId":"s"}`:               false, // review 3bc94f87ba67726b
		`{"type":"user","display":null,"sessionId":"s"}`:                           false,
		`{"TYPE":"user","uuid":"u2"}`:                                              true,
	} {
		if (keep([]byte(line)) != nil) != want {
			t.Errorf("%s kept: %v, want %v", line, !want, want)
		}
	}
}

// Review 62ae9fa5351a8124: restore reads a set-aside copy in prompt-logs/, never a link named as its log's copy.
func TestRestoreSkipsALinkedPromptLogCopy(t *testing.T) {
	dir := t.TempDir()
	logs := filepath.Join(dir, "raw", ".claude", promptLogsDir)
	os.MkdirAll(logs, 0o755)
	os.WriteFile(filepath.Join(logs, "abc.replaced-20261201T000000.gz"), gzipText(t, h264Line("pedido guardado", `D:\Work\acme`, "s1", 1)), 0o644)
	outside := filepath.Join(dir, "outside.gz")
	os.WriteFile(outside, gzipText(t, h264Line("pedido de afuera", `D:\Work\acme`, "s2", 2)), 0o644)
	if err := os.Symlink(outside, filepath.Join(logs, "abc.gz")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	got, err := otherPromptLogs(logs)
	if err != nil || len(got) != 1 || filepath.Base(got[0]) != "abc.replaced-20261201T000000.gz" {
		t.Errorf("logs %v (%v), want the set-aside copy alone", got, err)
	}
}

// Review 772c8288bbe15004: field names in any letter case are a prompt's, as readHistory reads them; a prompt-logs
// folder that is a link is not read.
func TestPromptLogFieldsAnyCaseAndLinkedFolder(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	if keep([]byte(`{"Display":"private prompt","Project":"D:\\Work\\other"}`)) != nil {
		t.Error("a prompt with capitalized fields passed as a transcript's record")
	}
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "abc.gz"), gzipText(t, h264Line("pedido de afuera", `D:\Work\acme`, "s2", 2)), 0o644)
	os.MkdirAll(filepath.Join(dir, "raw", ".claude"), 0o755)
	if err := os.Symlink(outside, filepath.Join(dir, "raw", ".claude", promptLogsDir)); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if got, err := otherPromptLogs(filepath.Join(dir, "raw", ".claude", promptLogsDir)); len(got) != 0 || err == nil {
		t.Errorf("a linked prompt-logs folder was read: %v (%v)", got, err)
	}
}

// Advise trace-264d: a prompt with a null or no project is copied exactly when the store keeps it: with an
// exclusion-only scope, as inScope("") says; with a positive one, never.
func TestPromptWithNoProjectCopiedAsStored(t *testing.T) {
	for scope, want := range map[string]bool{"!private": true, "acme": false} {
		keep := (&importer{scope: scope}).keepLine("prompt-log")
		for _, line := range []string{`{"display":"x","project":null,"sessionId":"s"}`, `{"display":"x","sessionId":"s"}`} {
			if (keep([]byte(line)) != nil) != want || inScope("", scope) != want {
				t.Errorf("scope %q, %s: copied %v, want %v as stored", scope, line, !want, want)
			}
		}
	}
}

// Review 42189ff1d2a88a9d: a prompt log read once as -history inside the projects folder, then walked as a
// transcript when -history points elsewhere, keeps its copy filtered by the scope.
func TestFormerPromptLogWalkedStaysFiltered(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	log := filepath.Join(projects, "acme", "prompts.jsonl")
	os.WriteFile(log, []byte(h264Line("pedido acme", `D:\Work\acme`, "s1", 1)+h264Line("pedido ajeno", `D:\Work\other`, "s2", 2)), 0o644)
	raw := filepath.Join(dir, "raw")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	for _, history := range []string{log, filepath.Join(dir, "none", "history.jsonl")} {
		if err := runImport(db, projects, history, "", raw, "acme", "import"); err != nil {
			t.Fatal(err)
		}
	}
	h264InScopeOnly(t, raw)
}

// Review d58e4b0b908c68b0: walked as a transcript first, then given as -history, then walked again: a file read as a
// prompt log once keeps its copy filtered, even with nothing new in it on the third import.
func TestPromptLogOnceStaysFiltered(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	log := filepath.Join(projects, "acme", "prompts.jsonl")
	os.WriteFile(log, []byte(h264Line("pedido acme", `D:\Work\acme`, "s1", 1)), 0o644)
	raw, none := filepath.Join(dir, "raw"), filepath.Join(dir, "none", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	if err := runImport(db, projects, none, "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(log, os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(h264Line("pedido ajeno", `D:\Work\other`, "s2", 2))
	f.Close()
	for _, history := range []string{log, none} {
		if err := runImport(db, projects, history, "", raw, "acme", "import"); err != nil {
			t.Fatal(err)
		}
	}
	h264InScopeOnly(t, raw)
}

// Review 1fa97d7c8e5f713c: read as a prompt log under one spelling of its path, walked under another: its copy stays
// filtered by the scope. Since task 262 both spellings are one row, read again in its new role.
func TestPromptLogOnceStaysFilteredUnderAnotherSpelling(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	log := filepath.Join(projects, "acme", "prompts.jsonl")
	os.WriteFile(log, []byte(h264Line("pedido acme", `D:\Work\acme`, "s1", 1)+h264Line("pedido ajeno", `D:\Work\other`, "s2", 2)), 0o644)
	raw, none := filepath.Join(dir, "raw"), filepath.Join(dir, "none", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	if err := runImport(db, projects, log, "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if err := runImport(db, "projects", none, "", raw, "acme", "import"); err != nil { // the walk spells it relative
		t.Fatal(err)
	}
	if n := mutStr(t, db, `select count(*) from source_file where path like '%prompts.jsonl'`); n != "1" {
		t.Fatalf("%s rows for the log, want one for every spelling (task 262)", n)
	}
	h264InScopeOnly(t, raw)
}

// Advise trace-264g: under a scope every copy is filtered by its lines' content; a transcript's record spliced on one
// line with another project's prompt is kept, on its own line, the prompt left out, and restore reads the record back.
func TestScopedCopySplitsSplicedRecords(t *testing.T) {
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	rec := `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"dicho en la sesion"}}`
	os.WriteFile(filepath.Join(projects, "acme", "s9.jsonl"), []byte(rec+strings.TrimSuffix(h264Line("pedido ajeno", `D:\Work\other`, "s2", 2), "\n")+"\n"), 0o644)
	raw := filepath.Join(dir, "raw")
	if err := runImport(h264DB(t, filepath.Join(dir, "m.db")), projects, filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if copied := gunzipAll(t, filepath.Join(raw, "acme", "s9.jsonl.gz")); !strings.HasPrefix(copied, rec) || strings.TrimSpace(copied) != rec {
		t.Errorf("copy %q, want the record alone, in its place", copied)
	}
	if got := h264Restore(t, raw, "acme"); got != "dicho en la sesion" {
		t.Errorf("restored %q", got)
	}
}

// Review e5abb9aef27ff31f: under a scope, a line cut short is left out whole, so a nested object of a cut prompt never
// reads as a transcript's record; a log given absolute then relative keeps one readable copy (task 262); a
// transcript that is itself a .gz copy is not copied.
func TestScopedCopyCutPromptSpellingsAndGz(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	cut := `{"display":"x","project":"D:\\Work\\other","pastedContents":{"1":{"type":"text","content":"secret"}`
	if out := keep([]byte(cut + "\n")); out != nil {
		t.Errorf("a cut prompt left %q in the copy", out)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "prompts.jsonl")
	raw := filepath.Join(dir, "raw")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	os.Chdir(dir)
	for i, spelled := range []string{log, "prompts.jsonl", log} {
		f, _ := os.OpenFile(log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		f.WriteString(h264Line(fmt.Sprintf("pedido %d", i), `D:\Work\acme`, "s1", i))
		f.Close()
		if err := runImport(db, filepath.Join(dir, "projects"), spelled, "", raw, "", "import"); err != nil {
			t.Fatal(err)
		}
	}
	if files := h264Files(raw); len(files) != 1 {
		t.Errorf("copies %v, want one for every spelling (task 262)", files)
	}
	if got := h264Restore(t, raw, ""); got != "pedido 0 | pedido 1 | pedido 2" {
		t.Errorf("restored %q", got)
	}
	projects := filepath.Join(dir, "gzprojects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "s1.jsonl.gz"), gzipText(t, `{"type":"user","uuid":"g1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s1","message":{"role":"user","content":"hola"}}`+"\n"), 0o644)
	raw2 := filepath.Join(dir, "raw2")
	if err := runImport(h264DB(t, filepath.Join(dir, "g.db")), projects, filepath.Join(dir, "none", "history.jsonl"), "", raw2, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if files := h264Files(raw2); len(files) != 0 {
		t.Errorf("a .gz transcript was copied: %v", files)
	}
}

// Review cca3c0bb47542553: a whole transcript record before a piece cut short on the same line stays in the scoped
// copy; the cut piece and what follows stay out.
func TestScopedCopyKeepsRecordsBeforeACut(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	rec := `{"type":"user","uuid":"u1","message":{"content":"dicho"}}`
	cut := `{"display":"x","project":"D:\\Work\\other","pastedContents":{"1":{"type":"text","content":"secret"}`
	if out := string(keep([]byte(rec + cut + "\n"))); out != rec+"\n" {
		t.Errorf("copy %q, want the record before the cut alone", out)
	}
}

// h264InScopeOnly checks raw holds the in-scope prompt in some copy and the out-of-scope one in none: a test where no
// copy is made fails here instead of passing on an empty folder (review 1889c18de0355bab).
func h264InScopeOnly(t *testing.T, raw string) {
	t.Helper()
	found := false
	for _, f := range h264Files(raw) {
		copied := gunzipAll(t, filepath.Join(raw, filepath.FromSlash(f)))
		if strings.Contains(copied, "ajeno") {
			t.Errorf("%s holds an out-of-scope prompt: %q", f, copied)
		}
		found = found || strings.Contains(copied, "pedido acme")
	}
	if !found {
		t.Errorf("no copy holds the in-scope prompt (copies %v)", h264Files(raw))
	}
}

// Review 1889c18de0355bab: after a piece no decoder reads, a record that starts outside its braces is recovered into
// the scoped copy, as the store recovers it, and restore reads it back; a cut prompt's nested object is not.
func TestScopedCopyRecoversRecordsAfterGarbage(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	rec := `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"guardado"}}`
	if out := string(keep([]byte("garbage" + rec + "\n"))); out != rec+"\n" {
		t.Errorf("copy %q, want the record after the garbage", out)
	}
	cut := `{"display":"x","project":"D:\\Work\\other","pastedContents":{"1":{"type":"text","content":"secret"}`
	if out := keep([]byte(cut + "\n")); out != nil {
		t.Errorf("a cut prompt's nested object was kept: %q", out)
	}
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "s9.jsonl"), []byte("garbage"+rec+"\n"), 0o644)
	raw := filepath.Join(dir, "raw")
	if err := runImport(h264DB(t, filepath.Join(dir, "m.db")), projects, filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if got := h264Restore(t, raw, "acme"); got != "guardado" {
		t.Errorf("restored %q", got)
	}
}

// Review 6af93d645b1e162c, advise trace-264h: after a transcript's record cut short, a whole record on the same line
// is recovered into the scoped copy and restored; a cut prompt's nested object, even with a uuid, stays out; a copy
// name whose lower case is longer does not break restore.
func TestScopedCopyAfterACutTranscriptRecord(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"segundo"}}`
	if out := string(keep([]byte(`{"type":"user","broken":` + rec + "\n"))); out != rec+"\n" {
		t.Errorf("copy %q, want the record after the cut one", out)
	}
	cut := `{"display":"x","project":"D:\\Work\\other","pastedContents":{"1":{"type":"text","uuid":"u","content":"secret"}`
	if out := keep([]byte(cut + "\n")); out != nil {
		t.Errorf("a cut prompt's nested object with a uuid was kept: %q", out)
	}
	cutAsType := `{"type":"x","Diſplay":"y","project":"D:\\Work\\other","pastedContents":{"1":{"type":"text","uuid":"u","content":"secret"}`
	if out := keep([]byte(cutAsType + "\n")); out != nil {
		t.Errorf("a cut prompt opening with type had its nested object kept: %q", out)
	}
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "s9.jsonl"), []byte(`{"type":"user","broken":`+rec+"\n"), 0o644)
	raw := filepath.Join(dir, "raw")
	if err := runImport(h264DB(t, filepath.Join(dir, "m.db")), projects, filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if got := h264Restore(t, raw, "acme"); got != "segundo" {
		t.Errorf("restored %q", got)
	}
	logs := filepath.Join(dir, "raw3", ".claude", promptLogsDir)
	os.MkdirAll(logs, 0o755)
	os.WriteFile(filepath.Join(logs, strings.Repeat("Ⱥ", 32)+".replaced-20261201T000000.gz"), gzipText(t, h264Line("pedido", `D:\Work\acme`, "s1", 1)), 0o644)
	if got, err := otherPromptLogs(logs); err != nil || len(got) != 1 {
		t.Errorf("logs %v (%v)", got, err)
	}
}

// Review 6e7517d0e110d77f: a cut that is a syntax error, not a line that ran out, keeps the brace guard: a prompt's
// field after it never lets its nested object read as a record.
func TestScopedCopySyntaxErrorKeepsTheGuard(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	line := `{"type":"user","broken":X,"display":"private","project":"other","pastedContents":{"1":{"type":"text","content":"secret"}}}`
	if out := keep([]byte(line + "\n")); out != nil {
		t.Errorf("kept %q", out)
	}
}

// Advise trace-264i: after a cut, a whole transcript's record (uuid and session) is recovered as the store recovers
// it, a real mid-string splice and a syntax error included; whatever could be a cut prompt's nested object stays out.
func TestScopedCopyRecoveryRule(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"segundo"}}`
	for name, c := range map[string]struct {
		line string
		want string
	}{
		"splice mid-string":              {`{"type":"user","uuid":"u0","sessionId":"s9","cwd":"D:\\Projects\\acme","message":{"content":"ab` + rec, rec + "\n"},
		"syntax error":                   {`{"type":"user","broken":X` + rec, rec + "\n"},
		"prompt field at depth 2":        {`{"type":"user","broken":{"display":"private","project":"other","pastedContents":{"1":{"type":"text","content":"secret"}`, ""},
		"nested before prompt fields":    {`{"type":"x","m":{"type":"text","content":"secret"},"display":"private","project":"other"`, ""},
		"opens with another key":         {`{"metadata":{"type":"text","content":"secret"},"display":"private","project":"other"`, ""},
		"escaped key":                    {`{"type":"user","\u0064isplay":"private",` + rec, ""},
		"prompt key spelled with long s": {`{"type":"user","Diſplay":"private",` + rec, ""},
	} {
		if got := string(keep([]byte(c.line + "\n"))); got != c.want {
			t.Errorf("%s: copy %q, want %q", name, got, c.want)
		}
	}
}

// Review f8f806186ab0a216: a nested object with a uuid and a session, followed by a prompt's fields, stays out; a
// record after garbage is recovered as the store recovers it, with no sessionId of its own.
func TestScopedCopyRecoveryInsideAndOutside(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	nested := `{"type":"x","metadata":{"type":"text","uuid":"u","sessionId":"s","content":"secret"},"display":"private","project":"other"`
	if out := keep([]byte(nested + "\n")); out != nil {
		t.Errorf("kept %q", out)
	}
	rec := `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00Z","message":{"role":"user","content":"saved"}}`
	if out := string(keep([]byte("garbage" + rec + "\n"))); out != rec+"\n" {
		t.Errorf("copy %q, want the record after the garbage", out)
	}
}

// h264Keep wraps a transcript's filter: it checks the copy keeps the line's length (review 310c2c9837810376: mend
// reads at the source's offsets) and returns what was kept, spaces dropped, nil when nothing was.
func h264Keep(t *testing.T, keep func([]byte) []byte) func([]byte) []byte {
	return func(line []byte) []byte {
		t.Helper()
		out := keep(line)
		if len(out) != len(line) || bytes.HasSuffix(out, []byte("\n")) != bytes.HasSuffix(line, []byte("\n")) {
			t.Errorf("copy of %q is %q: not the line's length", line, out)
		}
		kept := bytes.TrimSpace(out)
		if len(kept) == 0 {
			return nil
		}
		if bytes.HasSuffix(line, []byte("\n")) {
			kept = append(kept, '\n')
		}
		return kept
	}
}

// Review 310c2c9837810376: a prompt key spelled with \u after a nested record keeps the guard; mend reads an event's
// line from a scoped copy at the offset the import stored, past a line left out with multibyte text.
func TestScopedCopyKeepsOffsetsForMend(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	line := `{"type":"x","metadata":{"type":"text","uuid":"u","sessionId":"s","content":"secret"},"\u0064isplay":"private","\u0070roject":"other"`
	if out := keep([]byte(line + "\n")); out != nil {
		t.Errorf("kept %q", out)
	}
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"después"}}`
	src := `{"display":"ajeno ñandú","project":"D:\\Work\\other","sessionId":"s9"}` + "\n" + rec + "\n"
	path := filepath.Join(projects, "acme", "s9.jsonl")
	os.WriteFile(path, []byte(src), 0o644)
	raw := filepath.Join(dir, "raw")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	if err := runImport(db, projects, filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	copied := gunzipAll(t, filepath.Join(raw, "acme", "s9.jsonl.gz"))
	if strings.Contains(copied, "ajeno") || len(copied) != len(src) {
		t.Fatalf("copy %q", copied)
	}
	var offset int64
	if err := db.QueryRow(`SELECT byte_offset FROM event WHERE text LIKE '%después%'`).Scan(&offset); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(copied[offset:], rec) {
		t.Errorf("at offset %d the copy holds %q, want the event's line", offset, copied[offset:])
	}
}

// Review 2100d8cd621575bd: after a cut transcript record, a whole record whose own text holds a \u is recovered, as
// the store recovers it; a \u or a prompt key around it still keeps the guard.
func TestScopedCopyRecoversARecordWithAnEscape(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"caf\u00e9"}}`
	if out := string(keep([]byte(`{"type":"user","broken":` + rec + "\n"))); out != rec+"\n" {
		t.Errorf("copy %q, want the record with its escape", out)
	}
	for _, after := range []string{`,"\u0064isplay":"x"`, `,"project":"other"`} {
		if out := keep([]byte(`{"type":"user","broken":` + rec + after + "\n")); out != nil {
			t.Errorf("kept %q with %s after it", out, after)
		}
	}
}

// Review f30d2b126689c9e1: a \u in the cut record's text no longer keeps out the whole record after it; a prompt key
// spelled with escapes, before or after, still does.
func TestScopedCopyEscapeInTextIsNoPromptField(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"segundo"}}`
	if out := string(keep([]byte(`{"type":"user","message":{"content":"caf\u00e9` + rec + "\n"))); out != rec+"\n" {
		t.Errorf("copy %q, want the record after the cut one", out)
	}
	for _, line := range []string{
		`{"type":"user","\u0070astedContents":{"1":{"content":"` + rec,
		`{"type":"user","broken":` + rec + `,"\u0050roject":"other"`,
		`{"type":"user","di\u017Fplay":"x",` + rec,
	} {
		if out := keep([]byte(line + "\n")); out != nil {
			t.Errorf("kept %q from %s", out, line)
		}
	}
}

// Publish review trace-a9823e799e63-e5037d9a2354, advise trace-264m: nested objects chained after a rejected one stay
// inside the cut record's braces, and recovery outside them comes back once they close; a prompt log's scoped copy
// keeps only lines readHistory may store; two spliced records kept stay where they were and restore reads both.
func TestScopedCopyPublishReview150(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	// advise trace-291d: no key tells them from spliced records, so the store reads them and the copy keeps them; with
	// no prompt key around they are this project's own data
	chained := `{"type":"user","blocks":[{"type":"text","content":"first"},{"type":"text","content":"secret"}`
	if out := string(keep([]byte(chained + "\n"))); !strings.Contains(out, `"first"`) || !strings.Contains(out, `"secret"`) {
		t.Errorf("chained nested objects the store reads left out: %q", out)
	}
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"segundo"}}`
	closed := `garbage{"type":"x","blocks":[{"type":"text","content":"a"},{"type":"text","content":"b"}]}` + rec
	if out := string(keep([]byte(closed + "\n"))); !strings.HasSuffix(out, rec+"\n") {
		t.Errorf("copy %q, want the record after the closed braces", out)
	}
	plog := (&importer{scope: "!private"}).keepLine("prompt-log")
	for line, want := range map[string]bool{
		`{"token":"secret"}`:                                            false,
		`{"display":"x","project":"D:\\Work\\acme"}`:                    false,
		`{"display":"x","project":"D:\\Work\\acme","sessionId":1}`:      false,
		`{"display":"x","project":"D:\\Work\\acme","sessionId":"s"}`:    true,
		`{"display":"x","project":"D:\\Work\\private","sessionId":"s"}`: false,
	} {
		if (plog([]byte(line)) != nil) != want {
			t.Errorf("prompt log %s kept: %v, want %v", line, !want, want)
		}
	}
	dir := t.TempDir()
	projects := filepath.Join(dir, "projects")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	one := `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"primero"}}`
	os.WriteFile(filepath.Join(projects, "acme", "s9.jsonl"), []byte(one+rec+"\n"), 0o644)
	raw := filepath.Join(dir, "raw")
	if err := runImport(h264DB(t, filepath.Join(dir, "m.db")), projects, filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	if copied := gunzipAll(t, filepath.Join(raw, "acme", "s9.jsonl.gz")); copied != one+rec+"\n" {
		t.Errorf("copy %q, want both records where they were", copied)
	}
	if got := h264Restore(t, raw, ""); got != "primero | segundo" {
		t.Errorf("restored %q", got)
	}
}

// Review c9ba3b82b4b7bcf2: a cut record holding thousands of nested blocks is read in about the line's time, not its
// square; a prompt key around them still keeps them out.
func TestScopedCopyManyNestedBlocksIsLinear(t *testing.T) {
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	blocks := strings.Repeat(`{"type":"text","content":"x"},`, 20000)
	// with no prompt key they are read, as the store reads them (advise trace-291d); with one, none is
	for line, want := range map[string]int{`{"type":"user","blocks":[` + blocks: 20000, `{"type":"user","blocks":[` + blocks + `"project":"other"`: 0} {
		began := time.Now()
		out := keep([]byte(line + "\n"))
		if got := bytes.Count(out, []byte(`{"type":"text","content":"x"}`)); got != want {
			t.Errorf("%d nested blocks kept, want %d", got, want)
		}
		if want == 0 && len(bytes.TrimSpace(out)) != 0 { // nothing else either (review 3bc8bf04a63dedea)
			t.Errorf("kept: %.80q", bytes.TrimSpace(out))
		}
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("%d bytes took %v", len(line), took)
		}
	}
}

// Review 2e555c88cca4b403: thousands of cut pieces on one line, each followed by a record, read in about the line's
// time: prompt-key spans are found once per line; a prompt key after them still keeps a record inside braces out.
func TestScopedCopyManyCutsIsLinear(t *testing.T) {
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	// records the store keeps events from (task 291: a uuid and a time, as any past a cut must have to go in)
	one := `{"type":"x","uuid":"u","timestamp":"t"}`
	line := strings.Repeat(`!`+one, 20000)
	began := time.Now()
	if out := keep([]byte(line + "\n")); strings.Count(string(out), one) != 20000 {
		t.Errorf("kept %d of 20000 records", strings.Count(string(out), one))
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("%d bytes took %v", len(line), took)
	}
	cut := `!{"type":"x"}{"type":"user","b":{"type":"text","uuid":"u","sessionId":"s","content":"secret"},"project":"other"`
	if out := keep([]byte(cut + "\n")); strings.Contains(string(out), "secret") {
		t.Errorf("kept %q", bytes.TrimSpace(out))
	}
}

// Review a13cc6f9e1d73ae8, advise trace-264n: deep unclosed records are read in about the line's time by both readers,
// and the guard that spares their decoding changes nothing records reads: same records, same bad count, on lines cut
// and spliced every way below.
func TestDeepUnclosedRecordsAreLinear(t *testing.T) {
	deep := strings.Repeat(`{"type":"x","child":`, 9000) + `"` + strings.Repeat("a", 200000)
	closedErr := strings.Repeat(`{"type":"x","child":`, 9000) + `X` + strings.Repeat("}", 9000)
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	for _, line := range []string{deep, closedErr} {
		began := time.Now()
		records([]byte(line))
		keep([]byte(line + "\n"))
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("%d bytes took %v", len(line), took)
		}
	}
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"segundo"}}`
	parts := []string{rec, `{"type":"user","broken":`, `garbage`, `X`, `{"type":"x","child":{"type":"y"}}`, `"str{\"type\":1}"`, `]`, `{"type":"a","b":[{"type":"c"},`, `}`, `{"parentUuid":null,"x":`}
	for i := range 4000 {
		var b strings.Builder
		for n := i; ; n /= len(parts) {
			b.WriteString(parts[n%len(parts)])
			if n < len(parts) {
				break
			}
		}
		line := []byte(b.String())
		got, gotBad := records(line)
		want, wantBad := recordsUnguarded(line)
		if gotBad != wantBad || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: records %v (%d bad), unguarded %v (%d bad)", line, got, gotBad, want, wantBad)
		}
	}
}

// recordsUnguarded is records with no decode budget (task 264), the reference it must agree with: the same walk
// (task 291), so only the budget can make them differ.
func recordsUnguarded(line []byte) (out []row, bad int) {
	out, _, bad = walkRecords(line, &decodeBudget{left: math.MaxInt}, false)
	return out, bad
}

// Review 347de4b8539a13ca, advise trace-264o: whatever shape a broken line takes, both readers stay within the line's
// decode budget: an unmatched quote before deep records, nested type errors, nested closed objects after a prompt key.
// A line past the budget keeps nothing more in the copy and counts the rest bad in the store.
func TestBrokenLinesStayWithinTheBudget(t *testing.T) {
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"segundo"}}`
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	// what each reader keeps of these lines, pinned (review e9d360663819242f): past the budget the store drops the
	// trailing record the unbudgeted reader would find after thousands of tries; the copy, trying other candidates,
	// may keep it; neither keeps a prompt key
	for name, c := range map[string]struct {
		line              string
		rows, bad         int
		storeRec, copyRec bool
	}{
		// task 291: the copy reads as the store does, so past the budget both stop at the same place (review
		// 07d0a9bc95db8a77 P1 2), and a prompt key outside every record keeps what follows a cut out of both (advise
		// trace-291a)
		"quote before deep": {`"` + strings.Repeat(`{"type":"x","child":`, 9000) + `"` + strings.Repeat("a", 200000) + rec, 0, 9, false, false},
		// a whole mistyped value is read past whole (advise trace-291b): the record after it is found at once
		"type errors":       {strings.Repeat(`{"type":0,"child":`, 9000) + `1` + strings.Repeat("}", 9000) + rec, 1, 1, true, true},
		"after prompt key":  {`{"type":"x","project":"other","child":` + strings.Repeat(`{"type":"x","child":`, 9000) + `1` + strings.Repeat("}", 9000) + rec, 0, 1, false, false},
		"deep unclosed":     {strings.Repeat(`{"type":"x","child":`, 9000) + `"` + strings.Repeat("a", 200000), 0, 7, false, false},
		"closed with error": {strings.Repeat(`{"type":"x","child":`, 9000) + `X` + strings.Repeat("}", 9000) + rec, 0, 11, false, false},
	} {
		began := time.Now()
		rows, bad := records([]byte(c.line))
		out := string(keep([]byte(c.line + "\n")))
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("%s: %d bytes took %v", name, len(c.line), took)
		}
		storeRec := len(rows) > 0 && rows[len(rows)-1].UUID == "u2"
		if len(rows) != c.rows || bad != c.bad || storeRec != c.storeRec || strings.Contains(out, "segundo") != c.copyRec {
			t.Errorf("%s: store %d rows %d bad (record %v), copy record %v; want %+v", name, len(rows), bad, storeRec, strings.Contains(out, "segundo"), c)
		}
		if strings.Contains(out, "other") {
			t.Errorf("%s: kept a prompt key", name)
		}
	}
	g := newDecodeBudget([]byte("{}"))
	g.left = 10
	var v json.RawMessage
	if _, err := g.decode([]byte(`{"type":"user","a":"bbbbbbbbbbbbbbbbbbbbbbbb"}`), &v); err == nil || !g.exhausted() {
		t.Errorf("a value past the budget decoded (%v) or left it unspent (%d)", err, g.left)
	}
}

// Review 523ccc4cfe91e12d: a value that fails only for Go's nesting limit does not doom the records nested in it.
func TestTooDeepDoesNotDoomNestedRecords(t *testing.T) {
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"segundo"}}`
	line := []byte(`{"type":"x","child":` + strings.Repeat("[", 9998) + rec)
	got, gotBad := records(line)
	want, wantBad := recordsUnguarded(line)
	if len(want) != 1 || gotBad != wantBad || !reflect.DeepEqual(got, want) {
		t.Fatalf("records %d (%d bad), unguarded %d (%d bad)", len(got), gotBad, len(want), wantBad)
	}
	if out := (&importer{scope: "acme"}).keepLine("claude-code")(append(line, '\n')); !strings.Contains(string(out), `"segundo"`) {
		t.Error("the copy left the record out")
	}
}

// TRACE264_REAL=<projects folder>, TRACE264_PREFIX=<project folder prefix>: every line no JSON decoder reads whole in
// those transcripts gives records the same rows and bad count as the reader before the decode budget (task 264,
// advise trace-264o: the budget must not change what a real broken line recovers). Skipped without the variables.
func TestRealBrokenLinesReadAsBefore(t *testing.T) {
	root, prefix := os.Getenv("TRACE264_REAL"), os.Getenv("TRACE264_PREFIX")
	if root == "" || prefix == "" {
		t.Skip("TRACE264_REAL and TRACE264_PREFIX not set")
	}
	dirs, err := filepath.Glob(filepath.Join(root, prefix+"*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no project folder matches %s/%s* (%v)", root, prefix, err)
	}
	files, lines, broken, differ := 0, 0, 0, 0
	for _, d := range dirs {
		if err := filepath.WalkDir(d, func(p string, e os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() || !strings.HasSuffix(p, ".jsonl") {
				return nil
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			files++
			r := bufio.NewReaderSize(f, 1<<20)
			for {
				line, err := r.ReadBytes('\n')
				if len(bytes.TrimSpace(line)) > 0 {
					lines++
					if !json.Valid(line) {
						broken++
						got, gotBad := records(line)
						want, wantBad := recordsUnguarded(line)
						if gotBad != wantBad || !reflect.DeepEqual(got, want) {
							differ++
							t.Errorf("%s: a broken line of %d bytes reads %d rows %d bad, before %d rows %d bad", filepath.Base(p), len(line), len(got), gotBad, len(want), wantBad)
						}
					}
				}
				if err == io.EOF {
					break
				} else if err != nil {
					t.Errorf("%s: %v", p, err)
					break
				}
			}
			return nil
		}); err != nil {
			t.Error(err)
		}
	}
	// zero broken lines is a finding, not a failure: real transcripts may hold none (review 07d0a9bc95db8a77 P3)
	t.Logf("%d folders, %d files, %d lines, %d broken, %d read differently", len(dirs), files, lines, broken, differ)
	if files == 0 || lines == 0 {
		t.Errorf("the corpus %s/%s* gave %d files and %d lines: nothing was checked", root, prefix, files, lines)
	}
}

// Publish review trace-a9823e799e63-12c8cbb7745c, advise trace-264q: past a malformed prefix braces and strings cannot
// be trusted, so no piece after the line's first cut is kept with a prompt key around it, outside braces too; records
// before the first cut stay; a second cut after the braces reset is held to the same rule; a line over 4 MiB keeps
// nothing after its first cut.
func TestScopedCopyNoPromptKeyAroundAfterACut(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"segundo"}}`
	desync := `!"{"display":"a\"b","project":"other","pastedContents":[{"type":"text","content":"secret"}]}`
	if out := keep([]byte(desync + "\n")); out != nil {
		t.Errorf("kept %q", out)
	}
	if out := string(keep([]byte(rec + desync + "\n"))); out != rec+"\n" {
		t.Errorf("copy %q, want the record before the cut alone", out)
	}
	second := `garbage` + rec + `!{"type":"x","b":{"type":"text","content":"secret"},"project":"other"`
	if out := string(keep([]byte(second + "\n"))); strings.Contains(out, "secret") || strings.Contains(out, "segundo") {
		t.Errorf("copy %q: a prompt key from a later cut is around both", out)
	}
	if out := string(keep([]byte(`garbage` + rec + "\n"))); out != rec+"\n" {
		t.Errorf("copy %q, want the record after the garbage", out)
	}
	// task 291 (review 07d0a9bc95db8a77 P1 1): a line over 4 MiB keeps its record past a cut, as the store does
	if out := string(keep([]byte(`garbage` + strings.Repeat(" ", 5<<20) + rec + "\n"))); strings.TrimSpace(out) != rec {
		t.Errorf("a line over 4 MiB lost its record: %.60q", strings.TrimSpace(out))
	}
}

// Review 190b0f4b706350ef: a prompt key the decoder reads as a lone string before the cut still counts around what
// follows; a key wholly inside a record before the cut does not.
func TestScopedCopyKeyJustBeforeTheCut(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	if out := keep([]byte(`"pastedContents":[{"type":"text","content":"secret"}]` + "\n")); out != nil {
		t.Errorf("kept %q", out)
	}
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"segundo"}}`
	before := `{"type":"assistant","uuid":"u1","sessionId":"s9","message":{"content":[{"type":"tool_use","input":{"project":"x"}}]}}`
	if out := string(keep([]byte(before + `garbage` + rec + "\n"))); !strings.Contains(out, "segundo") || !strings.Contains(out, `"u1"`) {
		t.Errorf("copy %q: a key inside a record before the cut dropped the record after it", out)
	}
}
