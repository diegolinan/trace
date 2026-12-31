package main

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 289: two prompt logs named history.jsonl each keep a copy of their own; the default log keeps (or takes once)
// raw/.claude/history.jsonl.gz, and a project folder named .claude gets a place of its own (advise trace-289a..d).

func h289Append(t *testing.T, path, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func h289Import(t *testing.T, db *sql.DB, projects, log, raw string) {
	t.Helper()
	if err := runImport(db, projects, log, "", raw, "", "import"); err != nil {
		t.Fatal(err)
	}
}

func h289Canonical(raw string) string { return filepath.Join(raw, ".claude", "history.jsonl.gz") }

// h289Aside is the copies set aside at the canonical place.
func h289Aside(raw string) []string {
	var out []string
	for _, f := range h264Files(raw) {
		if strings.HasPrefix(f, ".claude/history.jsonl.replaced-") {
			out = append(out, filepath.Join(raw, filepath.FromSlash(f)))
		}
	}
	return out
}

func h289Want(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if strings.Count(got, w) != 1 {
			t.Errorf("%q holds %q %d times, want once", got, w, strings.Count(got, w))
		}
	}
}

// A custom log copied first holds the place until the default log comes: the default takes it once, the custom's
// copy is set aside whole and the custom log is copied again where logs by other paths go.
func TestDefaultLogTakesItsPlaceOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "def"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	def, cus := filepath.Join(dir, "def", "history.jsonl"), filepath.Join(dir, "cus", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, cus, h264Line("pedido c1", `D:\Work\acme`, "sc", 1))
	h289Import(t, db, projects, cus, raw)
	h289Append(t, def, h264Line("pedido d1", `D:\Work\acme`, "sd", 2))
	h289Import(t, db, projects, def, raw)
	for i, step := range []string{"c2", "d2", "c3", "d3"} {
		log := map[byte]string{'c': cus, 'd': def}[step[0]]
		h289Append(t, log, h264Line("pedido "+step, `D:\Work\acme`, "s"+step[:1], 3+i))
		h289Import(t, db, projects, log, raw)
	}
	canon := gunzipAll(t, h289Canonical(raw))
	if strings.Contains(canon, "pedido c") || strings.Count(canon, "pedido d") != 3 {
		t.Errorf("the default's copy holds %q", canon)
	}
	if aside := h289Aside(raw); len(aside) != 1 || !strings.Contains(gunzipAll(t, aside[0]), "pedido c1") {
		t.Errorf("set aside %v, want the custom's first copy", aside)
	}
	h289Want(t, h264Restore(t, raw, ""), "pedido c1", "pedido c2", "pedido c3", "pedido d1", "pedido d2", "pedido d3")
}

// Two profiles, each its own default in its own runs: the first one keeps the place, the other never takes it, and
// alternating appends set nothing aside.
func TestTwoProfilesKeepTheirCopies(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	for i, step := range []string{"a1", "b1", "a2", "b2", "a3"} {
		profile := filepath.Join(dir, strings.ToUpper(step[:1]))
		t.Setenv("CLAUDE_CONFIG_DIR", profile)
		log := filepath.Join(profile, "history.jsonl")
		h289Append(t, log, h264Line("pedido "+step, `D:\Work\acme`, "s"+step[:1], i))
		h289Import(t, db, projects, log, raw)
	}
	if canon := gunzipAll(t, h289Canonical(raw)); strings.Contains(canon, "pedido b") || strings.Count(canon, "pedido a") != 3 {
		t.Errorf("the first profile's copy holds %q", canon)
	}
	if aside := h289Aside(raw); len(aside) != 0 {
		t.Errorf("set aside %v, want none", aside)
	}
	before := h264Files(raw)
	h289Import(t, db, projects, filepath.Join(dir, "A", "history.jsonl"), raw) // unchanged: nothing copied
	if after := h264Files(raw); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("an unchanged import changed the copies: %v, then %v", before, after)
	}
	h289Want(t, h264Restore(t, raw, ""), "pedido a1", "pedido a2", "pedido a3", "pedido b1", "pedido b2")
}

// A default log recorded at its place before 289 is pinned by its next import, even with nothing new, so a second
// profile's default never takes the place.
func TestUnchangedDefaultIsPinned(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	a := filepath.Join(dir, "A", "history.jsonl")
	h289Append(t, a, h264Line("pedido a1", `D:\Work\acme`, "sa", 1))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "elsewhere"))
	h289Import(t, db, projects, a, raw) // the place, unpinned: as an install before 289 holds it
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "A"))
	h289Import(t, db, projects, a, raw) // nothing new
	if n := h289Q(t, db, `select default_log from source_file where path = ?`, a); n != "1" {
		t.Fatalf("default_log %s after an unchanged import of the default", n)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "B"))
	b := filepath.Join(dir, "B", "history.jsonl")
	h289Append(t, b, h264Line("pedido b1", `D:\Work\acme`, "sb", 2))
	h289Import(t, db, projects, b, raw)
	if canon := gunzipAll(t, h289Canonical(raw)); strings.Contains(canon, "pedido b1") {
		t.Errorf("a second profile's default took a pinned place: %q", canon)
	}
}

// Before 289 two logs could share the place, each row with its own copy length. Whichever is imported first, the
// mixed copy is set aside whole, byte for byte, and each log is copied again from its start where it now goes.
func TestSharedPlaceFromBefore289(t *testing.T) {
	for _, order := range []string{"custom first", "default first"} {
		t.Run(order, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "def"))
			raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
			def, cus := filepath.Join(dir, "def", "history.jsonl"), filepath.Join(dir, "cus", "history.jsonl")
			db := h264DB(t, filepath.Join(dir, "m.db"))
			h289Append(t, def, h264Line("pedido d1", `D:\Work\acme`, "sd", 1))
			h289Import(t, db, projects, def, raw)
			h289Append(t, cus, h264Line("pedido c1", `D:\Work\acme`, "sc", 2))
			h289Import(t, db, projects, cus, raw)
			// as a store from before 289 holds them: both rows at the place, unpinned, the custom's member appended
			hashed := h289Q(t, db, `select archived_as from source_file where path = ?`, cus)
			member, err := os.ReadFile(hashed)
			if err != nil {
				t.Fatal(err)
			}
			h289Append(t, h289Canonical(raw), string(member))
			os.Remove(hashed)
			if _, err := db.Exec(`update source_file set archived_as = ?, default_log = 0 where path in (?, ?)`, h289Canonical(raw), def, cus); err != nil {
				t.Fatal(err)
			}
			mixed, err := os.ReadFile(h289Canonical(raw))
			if err != nil {
				t.Fatal(err)
			}
			logs := []string{cus, def}
			if order == "default first" {
				logs = []string{def, cus}
			}
			for i, log := range logs {
				h289Append(t, log, h264Line(fmt.Sprintf("pedido %s2", filepath.Base(filepath.Dir(log))[:1]), `D:\Work\acme`, "s", 3+i))
				h289Import(t, db, projects, log, raw)
			}
			found := false
			for _, a := range h289Aside(raw) {
				if b, _ := os.ReadFile(a); bytes.Equal(b, mixed) {
					found = true
				}
			}
			if !found {
				t.Errorf("no set-aside copy equals the mixed one (set aside %v)", h289Aside(raw))
			}
			if canon := gunzipAll(t, h289Canonical(raw)); strings.Contains(canon, "pedido c") || !strings.Contains(canon, "pedido d2") {
				t.Errorf("the default's copy holds %q", canon)
			}
			got := h264Restore(t, raw, "")
			for _, w := range []string{"pedido c1", "pedido c2", "pedido d1", "pedido d2"} {
				if !strings.Contains(got, w) {
					t.Errorf("restore lost %q: %q", w, got)
				}
			}
		})
	}
}

// h289Rec is one user record of a Claude Code transcript.
func h289Rec(uuid, session, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"timestamp":"2026-11-10T10:00:00.000Z","sessionId":%q,"message":{"role":"user","content":%q}}`+"\n", uuid, session, text)
}

// A project folder named .claude (any case) has its own place under raw/.claude/projects: its transcript named
// history.jsonl, its subagents (nested ones too) and its tool results never land on the prompt log's copy, and
// restore brings back both.
func TestDotClaudeProjectHasItsOwnPlace(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "def"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	def := filepath.Join(dir, "def", "history.jsonl")
	proj := filepath.Join(projects, ".claude")
	session := filepath.Join(proj, "history.jsonl")
	nested := filepath.Join(proj, "history", "subagents", "x", "subagents", "agent-y.jsonl")
	result := filepath.Join(proj, "history", "tool-results", "r1.txt")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, result, "resultado completo")
	for i, step := range []string{"t1", "p1", "t2", "p2"} {
		if step[0] == 't' {
			h289Append(t, session, h289Rec("u"+step, "history", "sesion "+step))
			h289Append(t, nested, h289Rec("n"+step, "history", "subagente "+step))
		} else {
			h289Append(t, def, h264Line("pedido "+step, `D:\Work\acme`, "sp", i))
		}
		h289Import(t, db, projects, def, raw)
	}
	files := h264Files(raw)
	for _, want := range []string{".claude/projects/.claude/history.jsonl.gz", ".claude/projects/.claude/history/tool-results/r1.txt",
		".claude/projects/.claude/history/subagents/x/subagents/agent-y.jsonl.gz"} {
		if !strings.Contains(" "+strings.Join(files, " ")+" ", " "+want+" ") {
			t.Errorf("no %s in %v", want, files)
		}
	}
	if canon := gunzipAll(t, h289Canonical(raw)); strings.Contains(canon, "sesion") || strings.Count(canon, "pedido") != 2 {
		t.Errorf("the prompt log's copy holds %q", canon)
	}
	if aside := h289Aside(raw); len(aside) != 0 {
		t.Errorf("set aside %v, want none", aside)
	}
	h289Import(t, db, projects, def, raw) // unchanged: the tool result is not copied again
	if n := mutStr(t, db, `select count(*) from kept_result`); n != "1" {
		t.Errorf("%s kept results after an unchanged import", n)
	}
	h289Want(t, h264Restore(t, raw, ""), "pedido p1", "pedido p2", "sesion t1", "sesion t2", "subagente t1", "subagente t2")
}

// Real data (TRACE289_DB, a copy of a store; TRACE289_RAW, TRACE289_PROJECTS, TRACE289_DEFAULT its raw folder,
// transcripts folder and default prompt log; TRACE289_PREFIX the transcripts to check): over those rows and the
// prompt logs', the place 289 decides is the one recorded, so no copy moves, and the default log keeps its place.
func TestRealCopiesStayPut(t *testing.T) {
	path := os.Getenv("TRACE289_DB")
	if path == "" {
		t.Skip("set TRACE289_DB to a copy of a store")
	}
	db := h264DB(t, path)
	im := &importer{db: db, archiveDir: os.Getenv("TRACE289_RAW"), projects: os.Getenv("TRACE289_PROJECTS"), defaultLog: os.Getenv("TRACE289_DEFAULT")}
	rows, err := db.Query(`select path, host from source_file where archived_as is not null and (host = 'prompt-log' or path like ?)`, os.Getenv("TRACE289_PREFIX")+"%")
	if err != nil {
		t.Fatal(err)
	}
	type file struct{ path, host string }
	var files []file
	for rows.Next() {
		var f file
		rows.Scan(&f.path, &f.host)
		files = append(files, f)
	}
	rows.Close()
	logs := 0
	for _, f := range files {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		row, err := loadTranscriptRow(tx, f.host, f.path)
		if err == nil {
			_, err = im.place(tx, &row, f.path)
		}
		if err != nil {
			t.Fatal(err)
		}
		if im.moved(row, f.path) || row.archBytes < 0 {
			t.Errorf("%s would be copied again (recorded at %s)", f.path, row.archivedAs)
		}
		if f.host == "prompt-log" {
			logs++
			if !row.canonical {
				t.Errorf("the prompt log %s leaves its place", f.path)
			}
		}
		tx.Rollback()
	}
	if len(files) < 100 || logs == 0 {
		t.Fatalf("%d files, %d prompt logs checked: too few to show anything", len(files), logs)
	}
	t.Logf("%d files, %d prompt logs: none moves", len(files), logs)
}

// Review d640cc9ac69df823: restore does not follow raw/.claude/projects when it is a link out of raw/.
func TestRestoreRefusesLinkedDotClaudeProjects(t *testing.T) {
	dir := t.TempDir()
	raw, outside := filepath.Join(dir, "raw"), filepath.Join(dir, "outside")
	h289Append(t, filepath.Join(outside, ".claude", "s1.jsonl.gz"), "")
	f := filepath.Join(outside, ".claude", "s1.jsonl.gz")
	os.WriteFile(f, gzipText(t, h289Rec("u1", "s1", "conversacion ajena")), 0o644)
	os.MkdirAll(filepath.Join(raw, ".claude"), 0o755)
	if err := os.Symlink(outside, projectsUnderRaw(raw)); err != nil {
		t.Skip("no symlinks here:", err)
	}
	db := h264DB(t, filepath.Join(dir, "r.db"))
	runImport(db, raw, filepath.Join(raw, ".claude", "history.jsonl.gz"), "", "", "", "restore")
	if n := mutStr(t, db, `select count(*) from event where text like '%ajena%'`); n != "0" {
		t.Errorf("restore read %s events through the link", n)
	}
}

// Review d640cc9ac69df823: the canonical place without case (a copy recorded at .CLAUDE/History.jsonl.gz), and a
// project named ..work keeps its whole path.
func TestCanonicalPlaceWithoutCaseAndDotDotNames(t *testing.T) {
	raw, projects := filepath.Join("A", "raw"), filepath.Join("U", "projects")
	im := &importer{archiveDir: raw}
	if !im.atCanonical(filepath.Join(raw, ".CLAUDE", "History.jsonl.gz")) || im.atCanonical(filepath.Join(raw, ".claude", "projects", ".claude", "history.jsonl.gz")) {
		t.Error("the canonical place misread")
	}
	in := filepath.Join(projects, "..work", "s1", "subagents", "x", "subagents", "agent-y.jsonl")
	if got, want := archivePath(raw, projects, in, false, false), filepath.Join(raw, "..work", "s1", "subagents", "x", "subagents", "agent-y.jsonl.gz"); got != want {
		t.Errorf("archivePath = %s, want %s", got, want)
	}
}

// Review 50aea4e3766088aa: an import that dies after the default log wrote the place but before its store commits
// leaves no file appending to a copy another wrote: every copy still reads, and restore brings every prompt.
func TestTakeoverInterruptedAfterTheWrite(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "def"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	def, cus := filepath.Join(dir, "def", "history.jsonl"), filepath.Join(dir, "cus", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, cus, h264Line("pedido c1", `D:\Work\acme`, "sc", 1))
	h289Import(t, db, projects, cus, raw)
	h289Append(t, def, h264Line("pedido d1 con un texto bastante mas largo que el del otro log", `D:\Work\acme`, "sd", 2))
	// the store refuses the default's new offset: its copy is written, its transaction rolled back
	if _, err := db.Exec(`create trigger die289 before update of read_to_byte on source_file when new.path = '` + strings.ReplaceAll(def, "'", "''") + `' begin select raise(abort, 'killed'); end`); err != nil {
		t.Fatal(err)
	}
	if err := runImport(db, projects, def, "", raw, "", "import"); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Fatalf("the default's import ended with %v, want the injected failure", err)
	}
	if n := h289Q(t, db, `select read_to_byte from source_file where path = ?`, def); n != "0" {
		t.Fatalf("the default's offset %s was committed", n)
	}
	db.Exec(`drop trigger die289`)
	// another profile's default imported meanwhile finds the place held (review f7cb5f09d9365bda)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "other"))
	other := filepath.Join(dir, "other", "history.jsonl")
	h289Append(t, other, h264Line("pedido o1", `D:\Work\acme`, "so", 4))
	h289Import(t, db, projects, other, raw)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "def"))
	h289Append(t, cus, h264Line("pedido c2", `D:\Work\acme`, "sc", 3))
	h289Import(t, db, projects, cus, raw)
	h289Import(t, db, projects, def, raw)
	if canon := gunzipAll(t, h289Canonical(raw)); !strings.Contains(canon, "pedido d1") || strings.Contains(canon, "pedido o1") || strings.Contains(canon, "pedido c") {
		t.Errorf("the place holds %q, want the default's alone", canon)
	}
	for _, f := range h264Files(raw) {
		if strings.HasSuffix(f, ".gz") {
			if _, err := gzipRead(filepath.Join(raw, filepath.FromSlash(f))); err != nil {
				t.Errorf("%s does not read: %v", f, err)
			}
		}
	}
	h289Want(t, h264Restore(t, raw, ""), "pedido c2", "pedido d1")
	if got := h264Restore(t, raw, ""); !strings.Contains(got, "pedido c1") {
		t.Errorf("restore lost pedido c1: %q", got)
	}
}

func gzipRead(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}

// Review 50aea4e3766088aa: restore reads under raw/.claude/projects only the project folder named .claude, not a
// session's tool result a copy from before put there.
func TestRestoreReadsOnlyTheDotClaudeProjectThere(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	put := func(rel, text string) {
		p := filepath.Join(projectsUnderRaw(raw), filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, gzipText(t, text), 0o644)
	}
	put(".claude/s1.jsonl.gz", h289Rec("u1", "s1", "sesion propia"))
	put("tool-results/output.jsonl.gz", h289Rec("u2", "s2", "resultado de herramienta"))
	got := h264Restore(t, raw, "")
	if !strings.Contains(got, "sesion propia") || strings.Contains(got, "resultado de herramienta") {
		t.Errorf("restored %q", got)
	}
}

// Review 9189db6d8a106ec9: an empty default log does not take the place; it does once it holds a prompt.
func TestEmptyDefaultWaits(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "def"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	def, cus := filepath.Join(dir, "def", "history.jsonl"), filepath.Join(dir, "cus", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, cus, h264Line("pedido c1", `D:\Work\acme`, "sc", 1))
	h289Import(t, db, projects, cus, raw)
	h289Append(t, def, "")
	h289Import(t, db, projects, def, raw)
	if canon := gunzipAll(t, h289Canonical(raw)); !strings.Contains(canon, "pedido c1") || len(h289Aside(raw)) != 0 {
		t.Fatalf("an empty default took the place: %q, set aside %v", canon, h289Aside(raw))
	}
	h289Append(t, def, h264Line("pedido d1", `D:\Work\acme`, "sd", 2))
	h289Import(t, db, projects, def, raw)
	if canon := gunzipAll(t, h289Canonical(raw)); !strings.Contains(canon, "pedido d1") || strings.Contains(canon, "pedido c1") {
		t.Errorf("the default with a prompt did not take the place: %q", canon)
	}
	h289Want(t, h264Restore(t, raw, ""), "pedido d1")
	if !strings.Contains(h264Restore(t, raw, ""), "pedido c1") {
		t.Error("restore lost pedido c1")
	}
}

// Review ae224377902884ce: restore does not follow a transcript under raw/.claude/projects/.claude that is a link, and
// with no raw folder it walks nothing in the working folder.
func TestRestoreDotClaudeProjectRefusesLinksAndNoRoot(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	outside := filepath.Join(dir, "outside.jsonl.gz")
	os.WriteFile(outside, gzipText(t, h289Rec("u9", "s9", "conversacion ajena")), 0o644)
	os.MkdirAll(filepath.Join(projectsUnderRaw(raw), ".claude"), 0o755)
	if err := os.Symlink(outside, filepath.Join(projectsUnderRaw(raw), ".claude", "s9.jsonl.gz")); err != nil {
		t.Skip("no symlinks here:", err)
	}
	if got := h264Restore(t, raw, ""); strings.Contains(got, "ajena") {
		t.Errorf("restore read through the link: %q", got)
	}
	t.Chdir(dir) // the working folder holds .claude/projects/.claude/: an empty root must not reach it
	os.MkdirAll(filepath.Join(dir, ".claude", "projects", ".claude"), 0o755)
	os.WriteFile(filepath.Join(dir, ".claude", "projects", ".claude", "s8.jsonl.gz"), gzipText(t, h289Rec("u8", "s8", "conversacion local")), 0o644)
	db := h264DB(t, filepath.Join(dir, "r.db"))
	im := &importer{db: db, restore: true, touched: map[string]struct{}{}, unmapped: map[string]int{}}
	files, _ := im.importClaude("", "", "", "")
	if len(files) != 0 {
		t.Errorf("an empty root walked %v", files)
	}
}

// Review ac05bbd0c11ae931: a default log holding only a line still being written does not take the place.
func TestDefaultWithAPartialLineWaits(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "def"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	def, cus := filepath.Join(dir, "def", "history.jsonl"), filepath.Join(dir, "cus", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, cus, h264Line("pedido c1", `D:\Work\acme`, "sc", 1))
	h289Import(t, db, projects, cus, raw)
	h289Append(t, def, strings.Repeat("x", 5000)+`{"display":"a medio escribir`)
	h289Import(t, db, projects, def, raw)
	if canon := gunzipAll(t, h289Canonical(raw)); !strings.Contains(canon, "pedido c1") || len(h289Aside(raw)) != 0 {
		t.Errorf("a default with a partial line took the place: %q, set aside %v", canon, h289Aside(raw))
	}
}

// Review ac05bbd0c11ae931: inside the raw folder a transcript's copy recorded at another place (the transcripts
// folder given at another depth) is made again where it now goes, not appended at the old length.
func TestTranscriptCopyAtAnotherPlaceIsRemade(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	session := filepath.Join(projects, "acme", "s1.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, session, h289Rec("u1", "s1", "sesion uno"))
	h289Import(t, db, projects, "", raw)
	wrong := filepath.Join(raw, "deeper", "acme", "s1.jsonl.gz")
	os.MkdirAll(filepath.Dir(wrong), 0o755)
	if err := os.Rename(filepath.Join(raw, "acme", "s1.jsonl.gz"), wrong); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`update source_file set archived_as = ? where path = ?`, wrong, session); err != nil {
		t.Fatal(err)
	}
	h289Import(t, db, projects, "", raw) // nothing new: the copy is made again where it goes
	if got := gunzipAll(t, filepath.Join(raw, "acme", "s1.jsonl.gz")); !strings.Contains(got, "sesion uno") {
		t.Errorf("the copy where it goes holds %q", got)
	}
}

// h289Q is one value of a query with bound arguments (a path may hold a quote).
func h289Q(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var v sql.NullString
	if err := db.QueryRow(query, args...).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v.String
}

// Review 48ead7cd08dda6b2: a prompt log named history.jsonl read with no raw folder is copied whole once one is
// given, so restore brings its earlier prompts too.
func TestLogReadWithoutRawIsCopiedWhole(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "def"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	log := filepath.Join(dir, "other", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, log, h264Line("pedido viejo", `D:\Work\acme`, "s1", 1))
	h289Import(t, db, projects, log, "")
	h289Import(t, db, projects, log, raw) // nothing new, a raw folder now
	h289Append(t, log, h264Line("pedido nuevo", `D:\Work\acme`, "s1", 2))
	h289Import(t, db, projects, log, raw)
	h289Want(t, h264Restore(t, raw, ""), "pedido viejo", "pedido nuevo")
}

// Publish review trace-7370977acc62-0168aaede6d4: where case folds, the default log spelled History.jsonl is the
// default and takes its place from a custom log.
func TestDefaultUnderAnotherCaseTakesItsPlace(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "def"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	def, cus := filepath.Join(dir, "def", "history.jsonl"), filepath.Join(dir, "cus", "history.jsonl")
	h289Append(t, def, h264Line("pedido d1", `D:\Work\acme`, "sd", 2))
	other := filepath.Join(dir, "def", "History.jsonl")
	if _, err := os.Stat(other); err != nil {
		t.Skip("case does not fold here")
	}
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, cus, h264Line("pedido c1", `D:\Work\acme`, "sc", 1))
	h289Import(t, db, projects, cus, raw)
	h289Import(t, db, projects, other, raw)
	if canon := gunzipAll(t, h289Canonical(raw)); !strings.Contains(canon, "pedido d1") {
		t.Errorf("the default spelled History.jsonl did not take its place: %q", canon)
	}
}

// Review 0789ad4d499d2d48: a default pinned at the place under another spelling (History.jsonl where case folds)
// keeps it after CLAUDE_CONFIG_DIR names another profile.
func TestPinnedUnderAnotherCaseKeepsItsPlace(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "A"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	h289Append(t, filepath.Join(dir, "A", "history.jsonl"), h264Line("pedido a1", `D:\Work\acme`, "sa", 1))
	a := filepath.Join(dir, "A", "History.jsonl")
	if _, err := os.Stat(a); err != nil {
		t.Skip("case does not fold here")
	}
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Import(t, db, projects, a, raw)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "B"))
	h289Append(t, a, h264Line("pedido a2", `D:\Work\acme`, "sa", 2))
	h289Import(t, db, projects, a, raw)
	if canon := gunzipAll(t, h289Canonical(raw)); !strings.Contains(canon, "pedido a1") || !strings.Contains(canon, "pedido a2") {
		t.Errorf("the pinned log left its place: %q", canon)
	}
}

// Publish review trace-7370977acc62-2266ff88ae1d: an empty default with no holder is not pinned, so another
// profile's default can still take the place later.
func TestEmptyDefaultIsNotPinned(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "A"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	a := filepath.Join(dir, "A", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, a, "")
	h289Import(t, db, projects, a, raw)
	if n := h289Q(t, db, `select default_log from source_file where path = ?`, a); n != "0" {
		t.Errorf("an empty default was pinned (default_log %s)", n)
	}
}

// Review 2495248f7a129255: a default whose first line is finished between place's look and the read is pinned when
// that line is copied. The race is played by a default whose only line is copied in a later import than the look.
func TestDefaultPinnedWhenItsFirstLineIsCopied(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "A"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	a := filepath.Join(dir, "A", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, a, h264Line("pedido a1", `D:\Work\acme`, "sa", 1))
	hasBytesSeen = func(string) bool { return false } // place looked before the line was finished
	defer func() { hasBytesSeen = nil }()
	h289Import(t, db, projects, a, raw)
	if n := h289Q(t, db, `select default_log from source_file where path = ?`, a); n != "1" {
		t.Errorf("the default copied a line and stayed unpinned (default_log %s)", n)
	}
}

// Review 1b148eb52d4557dc: a default whose line is cut back to a partial one after place's look is not pinned, as
// nothing of it was copied.
func TestDefaultNotPinnedWithNothingCopied(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(dir, "A"))
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	a := filepath.Join(dir, "A", "history.jsonl")
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Append(t, a, `{"display":"a medio`)
	hasBytesSeen = func(string) bool { return true } // place saw a whole line, then the file was cut back
	defer func() { hasBytesSeen = nil }()
	h289Import(t, db, projects, a, raw)
	if n := h289Q(t, db, `select default_log from source_file where path = ?`, a); n != "0" {
		t.Errorf("a default with nothing copied was pinned (default_log %s)", n)
	}
}
