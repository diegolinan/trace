package main

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Task 262: every spelling of one file (relative or absolute, a drive letter's case, a Windows 8.3 name, a junction
// or symlinked folder, a "..") names one source_file row and one raw copy, whose place does not depend on the
// spelling: importing through any of them adds no row and never starts the copy again.

// spellings262 are other ways to write dir on this system, each with what it is.
func spellings262(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if runtime.GOOS == "windows" {
		if len(dir) > 1 && dir[1] == ':' {
			out["drive letter in the other case"] = swapDriveCase(dir)
		}
		link := filepath.Join(t.TempDir(), "j")
		if b, err := exec.Command("cmd", "/c", "mklink", "/J", link, dir).CombinedOutput(); err == nil {
			out["a junction to it"] = link
		} else {
			t.Logf("no junction: %v %s", err, b)
		}
		if s := short262(dir); s != "" && !strings.EqualFold(s, dir) {
			out["its 8.3 short name"] = s
		}
	} else {
		link := filepath.Join(t.TempDir(), "l")
		if err := os.Symlink(dir, link); err == nil {
			out["a symlink to it"] = link
		}
	}
	out["with a .."] = dir + string(filepath.Separator) + "projects" + string(filepath.Separator) + ".."
	return out
}

func swapDriveCase(p string) string {
	c := p[0]
	if c >= 'a' && c <= 'z' {
		c -= 'a' - 'A'
	} else {
		c += 'a' - 'A'
	}
	return string(c) + p[1:]
}

// TestSpellingsOfOneFileShareRowAndCopy is criterion 1 for new rows: after an import through the plain path, an
// import through each other spelling of the same folder adds no row and leaves the raw copies as they were; a prompt
// added then is appended, the copy's earlier bytes kept.
func TestSpellingsOfOneFileShareRowAndCopy(t *testing.T) {
	dir, db, run := setup(t)
	run()
	rows := count(t, db, "select count(*) from source_file")
	rawLog := filepath.Join(dir, "raw", ".claude", "history.jsonl.gz")
	rawS1 := filepath.Join(dir, "raw", proj, "s1.jsonl.gz")
	at := func(base, name string) string { return base + string(filepath.Separator) + name } // a join would clean the ".."
	for what, other := range spellings262(t, dir) {
		logBefore, _ := os.ReadFile(rawLog)
		s1Before, _ := os.ReadFile(rawS1)
		if err := runImport(db, at(other, "projects"), at(other, "history.jsonl"), at(other, "codex"),
			filepath.Join(dir, "raw"), "acme", "test"); err != nil {
			t.Fatal(what, err)
		}
		if n := count(t, db, "select count(*) from source_file"); n != rows {
			t.Errorf("%s: %d source_file rows, want %d", what, n, rows)
		}
		logAfter, _ := os.ReadFile(rawLog)
		s1After, _ := os.ReadFile(rawS1)
		if !bytes.Equal(logAfter, logBefore) || !bytes.Equal(s1After, s1Before) {
			t.Errorf("%s: a raw copy changed (log %d -> %d bytes, s1 %d -> %d)", what, len(logBefore), len(logAfter), len(s1Before), len(s1After))
		}
		addPrompt(t, dir, "after "+strings.ReplaceAll(what, " ", "-"))
		if err := runImport(db, at(other, "projects"), at(other, "history.jsonl"), at(other, "codex"),
			filepath.Join(dir, "raw"), "acme", "test"); err != nil {
			t.Fatal(what, err)
		}
		grown, _ := os.ReadFile(rawLog)
		if !bytes.HasPrefix(grown, logAfter) || len(grown) == len(logAfter) {
			t.Errorf("%s: the prompt added was not appended to the same copy (%d -> %d bytes)", what, len(logAfter), len(grown))
		}
		if n := count(t, db, "select count(*) from source_file"); n != rows {
			t.Errorf("%s: %d source_file rows after a new prompt, want %d", what, n, rows)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "raw", ".claude", "prompt-logs", "*")); len(matches) > 0 {
		t.Errorf("a second copy of the prompt log: %v", matches)
	}
}

// TestRelativeAndAbsoluteShareRowAndCopy: a relative spelling, resolved against the importing process's folder, and
// the absolute one name one row (for rows written from task 262 on; a relative row stored before stays its own).
func TestRelativeAndAbsoluteShareRowAndCopy(t *testing.T) {
	dir, db, run := setup(t)
	t.Chdir(dir)
	if err := runImport(db, "projects", "history.jsonl", "codex", filepath.Join(dir, "raw"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	rows := count(t, db, "select count(*) from source_file")
	rawLog := filepath.Join(dir, "raw", ".claude", "history.jsonl.gz")
	before, _ := os.ReadFile(rawLog)
	run()
	if n := count(t, db, "select count(*) from source_file"); n != rows {
		t.Errorf("%d source_file rows after the absolute spelling, want %d", n, rows)
	}
	if after, _ := os.ReadFile(rawLog); !bytes.Equal(after, before) {
		t.Errorf("the prompt log's copy changed: %d -> %d bytes", len(before), len(after))
	}
	paths, err := db.Query("select path from source_file") // each by the system's own rule (review a9ada66fa70b1c68)
	if err != nil {
		t.Fatal(err)
	}
	defer paths.Close()
	for paths.Next() {
		var p string
		paths.Scan(&p)
		if !filepath.IsAbs(p) {
			t.Errorf("a row stored under the relative path %s", p)
		}
	}
}

// Review a9ada66fa70b1c68: where names fold case, a rollout the transcript walk finds under the folder's own spelling
// (Sessions) is the one the Codex walk listed under its name (sessions): left once, read once, one row.
func TestRolloutFolderInAnotherCase(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "Sessions"), 0o755)
	os.WriteFile(filepath.Join(home, "Sessions", "rollout-1.jsonl"), []byte(rolloutText("r262c", home, "NONCE_CASE", 1)), 0o644)
	if !fileExists(filepath.Join(home, "sessions", "rollout-1.jsonl")) {
		t.Skip("names are case-sensitive here")
	}
	for i := 0; i < 2; i++ {
		if err := runImport(db, home, "", home, "", "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, db, "select count(*) from source_file where path like '%rollout-1.jsonl'"); n != 1 {
		t.Errorf("%d rows for the rollout, want 1", n)
	}
	if n := count(t, db, "select count(*) from event where text like '%NONCE_CASE%'"); n != 1 {
		t.Errorf("the rollout's turn stored %d times, want 1", n)
	}
}

// legacyImport262 reads file the way a build before task 262 did when given a relative -projects: the row is stored
// under the relative path, its copy at its place below projects.
func legacyImport262(t *testing.T, db *sql.DB, dir, projects, file string) {
	t.Helper()
	im := &importer{db: db, archiveDir: filepath.Join(dir, "raw"), projects: projects, scope: "acme", touched: map[string]struct{}{},
		unmapped: map[string]int{}, beats: newStamper(activeHome, time.Now())}
	defer im.closeRaw()
	if err := im.importFile(file, "claude-code"); err != nil {
		t.Fatal(err)
	}
}

// TestNewRowNeverWritesAnotherRowsCopy (invariant O1, advise trace-262c..e): a row stored relative by an older build
// owns its copy; the row the absolute path now makes for the same transcript computes the same place, finds it held,
// and copies the file whole to a place of its own. Neither copy is cut, set aside or written by the other, then or
// when each appends again.
func TestNewRowNeverWritesAnotherRowsCopy(t *testing.T) {
	dir, db, _ := setup(t)
	t.Chdir(dir)
	rel := filepath.Join("projects", proj, "s1.jsonl")
	legacyImport262(t, db, dir, "projects", rel)
	held := filepath.Join(dir, "raw", proj, "s1.jsonl.gz")
	before, err := os.ReadFile(held)
	if err != nil {
		t.Fatal(err)
	}
	if err := runImport(db, filepath.Join(dir, "projects"), "", "", filepath.Join(dir, "raw"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(held); !bytes.Equal(after, before) {
		t.Fatalf("the older row's copy changed: %d -> %d bytes", len(before), len(after))
	}
	own := filepath.Join(dir, "raw", proj, "s1.jsonl.alias-1.gz")
	whole, _ := os.ReadFile(filepath.Join(dir, rel))
	if got := gunzipAll(t, own); got != string(whole) {
		t.Fatalf("the new row's own copy holds %d bytes, want the file whole (%d)", len(got), len(whole))
	}
	if aside, _ := filepath.Glob(filepath.Join(dir, "raw", proj, "*replaced*")); len(aside) > 0 {
		t.Errorf("a copy was set aside: %v", aside)
	}
	f, _ := os.OpenFile(filepath.Join(dir, rel), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"type":"user","uuid":"u262","timestamp":"2026-11-10T10:40:00.000Z","sessionId":"s1","message":{"role":"user","content":"una más"}}` + "\n")
	f.Close()
	heldBefore, _ := os.ReadFile(held)
	ownBefore, _ := os.ReadFile(own)
	legacyImport262(t, db, dir, "projects", rel)
	if err := runImport(db, filepath.Join(dir, "projects"), "", "", filepath.Join(dir, "raw"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	for name, was := range map[string][]byte{held: heldBefore, own: ownBefore} {
		now, _ := os.ReadFile(name)
		if len(now) <= len(was) || !bytes.Equal(now[:len(was)], was) {
			t.Errorf("%s was not appended to: %d -> %d bytes", filepath.Base(name), len(was), len(now))
		}
	}
	if got := gunzipAll(t, own); !strings.Contains(got, "una más") {
		t.Error("the new row's copy lacks the line appended")
	}
	if got := h264Restore(t, filepath.Join(dir, "raw"), "acme"); strings.Count(got, "una más") != 1 {
		t.Errorf("restore from a new store gave %q, want the line appended once", got)
	}
}

// Advise trace-262e: a copy of its own (alias) is a live copy to backup, and its set-aside copy is sent before it;
// restore reads it as the session's transcript.
func TestAliasCopyIsLiveAndItsSetAsideGoesFirst(t *testing.T) {
	list := map[string]listed{
		"raw/a/s.jsonl.alias-1.gz":                          {},
		"raw/a/s.jsonl.alias-1.replaced-20270101T000000.gz": {},
	}
	if got := sendOrder(list); got[0] != "raw/a/s.jsonl.alias-1.replaced-20270101T000000.gz" {
		t.Errorf("send order %v, want the set-aside copy first", got)
	}
	// a prompt log by another name (its hashed place, or an alias of it): set-aside copies first too (review
	// 028e003700f88083)
	logs := map[string]listed{
		"raw/.claude/prompt-logs/0123456789abcdef.alias-1.gz":                          {},
		"raw/.claude/prompt-logs/0123456789abcdef.alias-1.replaced-20270101T000000.gz": {},
		"raw/.claude/prompt-logs/0123456789abcdef.gz":                                  {},
		"raw/.claude/prompt-logs/0123456789abcdef.replaced-20270101T000000-2.gz":       {},
	}
	got := sendOrder(logs)
	for i, p := range got {
		if aside := strings.Contains(p, ".replaced-"); aside != (i < 2) {
			t.Errorf("send order %v, want the set-aside copies first", got)
			break
		}
	}
	many := map[string]listed{} // enough files that every pair's order counts, each way round
	for i := range 40 {
		many[fmt.Sprintf("raw/%02d/s.jsonl.gz", i)] = listed{}
		many[fmt.Sprintf("raw/%02d/s.jsonl.replaced-20270101T000000.gz", 39-i)] = listed{}
	}
	got = sendOrder(many)
	for i, p := range got {
		if aside := strings.Contains(p, ".replaced-"); aside != (i < 40) || i > 0 && i != 40 && got[i-1] > p {
			t.Fatalf("send order at %d: %s; want every set-aside copy first, each group by path", i, p)
		}
	}
	for _, name := range []string{"s.jsonl.alias-1.gz", "s.jsonl.alias-12.replaced-20270101T000000-2.gz"} {
		if id, _, _, _ := sessionFor(filepath.Join("p", name)); id != "s" {
			t.Errorf("%s: session %q, want s", name, id)
		}
	}
	if !rawCopy.MatchString("s.jsonl.alias-1.gz") || asideName.MatchString("s.jsonl.alias-1.gz") {
		t.Error("a live alias copy is not a raw copy, or is read as set aside")
	}
}

// legacyRun262 is an import the way a build before task 262 ran it: the roots and the log read under the spelling
// given, then the store marked as the migration marks a store from before (spelled = 1: not yet resolved).
func legacyRun262(t *testing.T, db *sql.DB, dir, other string) {
	t.Helper()
	at := func(name string) string { return other + string(filepath.Separator) + name }
	im := &importer{db: db, archiveDir: filepath.Join(dir, "raw"), scope: "acme", touched: map[string]struct{}{}, unmapped: map[string]int{},
		beats: newStamper(activeHome, time.Now()), projects: cleanPath(at("projects")), defaultLog: filepath.Join(t.TempDir(), "history.jsonl")}
	defer im.closeRaw()
	if _, errs := im.importClaude(cleanPath(at("projects")), cleanPath(at("history.jsonl")), im.archiveDir, "acme"); len(errs) > 0 {
		t.Fatal(errs)
	}
	if _, err := db.Exec("update source_file set spelled = 1"); err != nil {
		t.Fatal(err)
	}
}

// rawFiles262 is every file in raw/ with its bytes.
func rawFiles262(t *testing.T, raw string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	filepath.WalkDir(raw, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out[p], _ = os.ReadFile(p)
		}
		return nil
	})
	return out
}

// TestStoredSpellingTakesItsName (B, advise trace-262b..e, n): a store an older build wrote under another spelling of
// the folder; the first import after the upgrade gives each row the name the system gives its file and reads it as a
// new file, since no record proves what the old spelling led to then: no row added, no event stored twice, every
// copy made before kept whole (set aside), the log's copy made again holding the prompt added.
func TestStoredSpellingTakesItsName(t *testing.T) {
	probe := t.TempDir()
	for what := range spellings262(t, probe) {
		t.Run(strings.ReplaceAll(what, " ", "_"), func(t *testing.T) {
			dir, db, run := setup(t)
			other := spellings262(t, dir)[what]
			legacyRun262(t, db, dir, other)
			rows := count(t, db, "select count(*) from source_file")
			events := count(t, db, "select count(*) from event")
			raw := filepath.Join(dir, "raw")
			before := rawFiles262(t, raw)
			addPrompt(t, dir, "after-the-upgrade")
			run()
			if n := count(t, db, "select count(*) from source_file"); n != rows {
				t.Errorf("%d source_file rows, want %d", n, rows)
			}
			if n := count(t, db, "select count(*) from event"); n != events+1 {
				t.Errorf("%d events, want %d: a file was read again from its start", n, events+1)
			}
			after := rawFiles262(t, raw)
			keptWhole(t, before, after)
			if log := gunzipAll(t, filepath.Join(raw, ".claude", "history.jsonl.gz")); !strings.Contains(log, "after-the-upgrade") || !strings.Contains(log, "sesión perdida") {
				t.Error("the log's copy does not hold the log whole")
			}
			got := h264Restore(t, raw, "acme") // the set-aside copies beside the new ones: each prompt once
			for _, p := range []string{"sesión perdida", "after-the-upgrade"} {
				if n := strings.Count(got, p); n != 1 {
					t.Errorf("restore gave %q %d times, want 1", p, n)
				}
			}
			paths, _ := db.Query("select path, spelled from source_file")
			defer paths.Close()
			for paths.Next() {
				var p string
				var spelled int
				paths.Scan(&p, &spelled)
				if strings.HasPrefix(p, other) || spelled != 0 {
					t.Errorf("row %s (spelled %d) still under the old spelling", p, spelled)
				}
			}
		})
	}
}

// link262 makes link lead to target: a junction on Windows, a symlink elsewhere.
func link262(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if b, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink: %v %s", err, b)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// keptWhole says every copy raw held before is still there with its bytes first, or was set aside whole.
func keptWhole(t *testing.T, before, after map[string][]byte) {
	t.Helper()
	for p, was := range before {
		if now, ok := after[p]; ok && bytes.HasPrefix(now, was) {
			continue
		}
		aside := false
		for q, b := range after {
			if filepath.Dir(q) == filepath.Dir(p) && strings.Contains(filepath.Base(q), ".replaced-") && bytes.Equal(b, was) {
				aside = true
			}
		}
		if !aside {
			t.Errorf("%s was cut and not set aside whole (%d bytes before)", p, len(was))
		}
	}
}

// Two rows an older build stored for one prompt log, one copy shared (the bug before task 262), named in one pass:
// the one read furthest keeps the name; the other stays as another spelling; the copy they shared is set aside whole
// and made again; restore gives every prompt.
func TestTwoStoredSpellingsSharingACopy(t *testing.T) {
	dir, db, run := setup(t)
	j := filepath.Join(t.TempDir(), "j")
	link262(t, j, dir)
	legacyRun262(t, db, dir, j)
	var id int64
	var as string
	if err := db.QueryRow("select id, archived_as from source_file where host = 'prompt-log'").Scan(&id, &as); err != nil {
		t.Fatal(err)
	}
	j2 := filepath.Join(t.TempDir(), "j2")
	link262(t, j2, dir)
	if _, err := db.Exec("insert into source_file(host, path, read_to_byte, archived_as, archive_bytes, spelled) select host, ?, 10, archived_as, archive_bytes, 1 from source_file where id = ?",
		filepath.Join(j2, "history.jsonl"), id); err != nil {
		t.Fatal(err)
	}
	// the other row wrote last: the copy is longer than the keeper recorded, so an append by the keeper would cut it
	if _, err := db.Exec("update source_file set archive_bytes = 20 where id = ?", id); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(dir, "raw")
	before := rawFiles262(t, raw)
	addPrompt(t, dir, "after-two-spellings")
	run()
	if n := count(t, db, "select count(*) from source_file where id = ? and skipped is null and path = ?", id, filepath.Join(dir, "history.jsonl")); n != 1 {
		t.Errorf("the row read furthest does not keep the log's name")
	}
	if n := count(t, db, "select count(*) from source_file where host = 'prompt-log' and skipped like 'another spelling of %'"); n != 1 {
		t.Errorf("%d rows kept as another spelling, want 1", n)
	}
	keptWhole(t, before, rawFiles262(t, raw))
	if got := h264Restore(t, raw, "acme"); !strings.Contains(got, "after-two-spellings") || !strings.Contains(got, "sesión perdida") {
		t.Errorf("restore gave %q", got)
	}
}

// Advise trace-262c: the junction an older build read through is removed while its folder stays. The rows under it
// cannot be named; the import through the folder makes rows of its own, with copies of their own (O1). When the
// junction is back, the older rows are named, find the name taken and stay as another spelling; the new log row
// takes the canonical place, the older copy set aside whole first, a failure in between included. Nothing is lost.
func TestJunctionGoneThenBack(t *testing.T) {
	dir, db, run := setup(t)
	j := filepath.Join(t.TempDir(), "j")
	link262(t, j, dir)
	legacyRun262(t, db, dir, j)
	raw := filepath.Join(dir, "raw")
	before := rawFiles262(t, raw)
	if err := os.Remove(j); err != nil {
		t.Fatal(err)
	}
	addPrompt(t, dir, "while-it-was-gone")
	run()
	keptWhole(t, before, rawFiles262(t, raw))
	if n := count(t, db, "select count(*) from source_file where spelled = 1"); n != 3 {
		t.Errorf("%d rows waiting for their folder, want 3", n)
	}
	link262(t, j, dir)
	addPrompt(t, dir, "once-it-was-back")
	log := strings.ReplaceAll(filepath.Join(dir, "history.jsonl"), "'", "''")
	if _, err := db.Exec(`create trigger die262 before update of read_to_byte on source_file when new.path = '` + log + `' begin select raise(abort, 'killed'); end`); err != nil {
		t.Fatal(err)
	}
	if err := runImport(db, filepath.Join(dir, "projects"), filepath.Join(dir, "history.jsonl"), "", raw, "acme", "test"); err == nil {
		t.Fatal("the injected failure did not fail the import")
	}
	db.Exec("drop trigger die262")
	run()
	if n := count(t, db, "select count(*) from source_file where skipped like 'another spelling of %'"); n != 3 {
		t.Errorf("%d older rows kept as another spelling, want 3", n)
	}
	keptWhole(t, before, rawFiles262(t, raw))
	if canon := gunzipAll(t, filepath.Join(raw, ".claude", "history.jsonl.gz")); !strings.Contains(canon, "once-it-was-back") {
		t.Error("the canonical place did not pass to the live row once the older one was another spelling")
	}
	got := h264Restore(t, raw, "acme")
	for _, p := range []string{"sesión perdida", "while-it-was-gone", "once-it-was-back"} {
		if strings.Count(got, p) != 1 {
			t.Errorf("restore gave %q %d times: %q", p, strings.Count(got, p), got)
		}
	}
}

// A prompt log by another name keeps the hashed place an older build gave it under its old spelling, in a raw folder
// moved since too: read as a new file (advise trace-262n), its copy there is set aside whole and made again in the
// same place. A new log later found under that old spelling computes the same place, finds it held and takes one of
// its own (advise trace-262c, point 3).
func TestHashedLogKeepsItsPlace(t *testing.T) {
	dir, db, _ := setup(t)
	if err := os.Rename(filepath.Join(dir, "history.jsonl"), filepath.Join(dir, "prompts.jsonl")); err != nil {
		t.Fatal(err)
	}
	j := filepath.Join(t.TempDir(), "j")
	link262(t, j, dir)
	im := &importer{db: db, archiveDir: filepath.Join(dir, "raw"), scope: "acme", touched: map[string]struct{}{}, unmapped: map[string]int{},
		beats: newStamper(activeHome, time.Now())}
	if err := im.importFile(filepath.Join(j, "prompts.jsonl"), "prompt-log"); err != nil {
		t.Fatal(err)
	}
	im.closeRaw()
	db.Exec("update source_file set spelled = 1")
	logs := filepath.Join(dir, "raw2", ".claude", "prompt-logs")
	if err := os.Rename(filepath.Join(dir, "raw"), filepath.Join(dir, "raw2")); err != nil {
		t.Fatal(err)
	}
	before := rawFiles262(t, logs)
	if len(before) != 1 {
		t.Fatalf("copies before: %v", before)
	}
	os.Rename(filepath.Join(dir, "prompts.jsonl"), filepath.Join(dir, "history.jsonl"))
	addPrompt(t, dir, "in-the-moved-raw")
	os.Rename(filepath.Join(dir, "history.jsonl"), filepath.Join(dir, "prompts.jsonl"))
	if err := runImport(db, "", filepath.Join(dir, "prompts.jsonl"), "", filepath.Join(dir, "raw2"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	after := rawFiles262(t, logs)
	keptWhole(t, before, after)
	for p := range before {
		if got := gunzipAll(t, p); !strings.Contains(got, "in-the-moved-raw") || !strings.Contains(got, "sesión perdida") || len(after) != 2 {
			t.Errorf("the log's place %s does not hold it whole, beside the copy set aside (copies %d)", filepath.Base(p), len(after))
		}
	}
	// the junction replaced by a folder holding another log under the old spelling
	os.Remove(j)
	os.MkdirAll(j, 0o755)
	os.WriteFile(filepath.Join(j, "prompts.jsonl"), []byte(`{"display":"otro log","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"x"}`+"\n"), 0o644)
	if err := runImport(db, "", filepath.Join(j, "prompts.jsonl"), "", filepath.Join(dir, "raw2"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	final := rawFiles262(t, logs)
	for p, was := range after {
		if !bytes.Equal(final[p], was) {
			t.Errorf("the first log's copy %s was written by the other log", filepath.Base(p))
		}
	}
	if len(final) != len(after)+1 {
		t.Errorf("copies %d, want %d: each log its own", len(final), len(after)+1)
	}
}

// Off Windows a stored path with ".." after a link is named as the kernel resolves it, never by a clean that names
// the decoy beside the link.
func TestStoredDotDotIsNamedByTheKernel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Win32 removes .. before following links")
	}
	dir, db, _ := setup(t)
	os.MkdirAll(filepath.Join(dir, "real", "sub"), 0o755)
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	os.Symlink(filepath.Join(dir, "real", "sub"), filepath.Join(dir, "data", "link"))
	os.WriteFile(filepath.Join(dir, "real", "history.jsonl"), []byte("{}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "data", "history.jsonl"), []byte("{}\n"), 0o644)
	p := filepath.Join(dir, "data", "link") + "/../history.jsonl"
	if _, err := db.Exec("insert into source_file(host, path, spelled) values ('prompt-log', ?, 1)", p); err != nil {
		t.Fatal(err)
	}
	if err := nameStoredSpellings(db, ""); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where path = ?", filepath.Join(dir, "real", "history.jsonl")); n != 1 {
		t.Error("the stored path was not named as the kernel resolves it")
	}
}

// The owner lookup runs at every copy written: by the copy's file name, indexed, not by a scan of every row (5000
// rows took 16 ms a lookup scanned; measured 2027-01-01).
func TestOwnerLookupUsesTheIndex(t *testing.T) {
	_, db, _ := setup(t)
	rows, err := db.Query("explain query plan "+ownersQuery(true), "s1.jsonl.gz", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		rows.Scan(&id, &parent, &notused, &detail)
		plan = append(plan, detail)
	}
	if !strings.Contains(strings.Join(plan, " "), "source_file_copy") {
		t.Errorf("plan %q, want the index source_file_copy", plan)
	}
}

// Review 96ee679feeac7d64: two stored rows share one copy, the keeper recorded it under a raw folder moved since, the
// other under the current one: still one copy, so the keeper's copy is set aside and made again, never cut to its
// shorter length.
func TestSharedCopyAcrossAMovedRawFolder(t *testing.T) {
	dir, db, _ := setup(t)
	j, j2 := filepath.Join(t.TempDir(), "j"), filepath.Join(t.TempDir(), "j2")
	link262(t, j, dir)
	link262(t, j2, dir)
	add := func(path string, readTo int, raw string) {
		if _, err := db.Exec("insert into source_file(host, path, read_to_byte, archived_as, archive_bytes, spelled) values ('prompt-log', ?, ?, ?, 20, 1)",
			path, readTo, filepath.Join(dir, raw, ".claude", "history.jsonl.gz")); err != nil {
			t.Fatal(err)
		}
	}
	// the keeper already under the name, so it keeps its offset (a renamed one is read as a new file, advise trace-262n)
	add(filepath.Join(dir, "history.jsonl"), 100, "oldraw")
	add(filepath.Join(j2, "history.jsonl"), 10, "raw")
	if err := nameStoredSpellings(db, filepath.Join(dir, "raw")); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where path = ? and read_to_byte = 100 and archive_bytes = -1 and skipped is null", filepath.Join(dir, "history.jsonl")); n != 1 {
		t.Error("the keeper's shared copy is not set aside and made again")
	}
}

// Review 96ee679feeac7d64: restore through a raw folder whose prompt log's copy is a link to another folder reads
// the copies beside the link, in the raw folder, never those beside the file it leads to.
func TestRestoreReadsTheCopiesBesideALinkedLog(t *testing.T) {
	dir := t.TempDir()
	raw, elsewhere := filepath.Join(dir, "raw"), filepath.Join(dir, "elsewhere")
	for _, d := range []string{filepath.Join(raw, ".claude", promptLogsDir), filepath.Join(elsewhere, promptLogsDir)} {
		os.MkdirAll(d, 0o755)
	}
	line := func(text string) []byte {
		return gzipText(t, `{"display":"`+text+`","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"`+text+`"}`+"\n")
	}
	os.WriteFile(filepath.Join(elsewhere, "history.jsonl.gz"), line("the-log"), 0o644)
	os.WriteFile(filepath.Join(elsewhere, promptLogsDir, "0123456789abcdef.gz"), line("not-this-raw"), 0o644)
	os.WriteFile(filepath.Join(raw, ".claude", promptLogsDir, "fedcba9876543210.gz"), line("beside-the-link"), 0o644)
	if err := os.Symlink(filepath.Join(elsewhere, "history.jsonl.gz"), filepath.Join(raw, ".claude", "history.jsonl.gz")); err != nil {
		t.Skipf("no file symlink here: %v", err)
	}
	got := h264Restore(t, raw, "")
	if strings.Contains(got, "not-this-raw") || !strings.Contains(got, "beside-the-link") {
		t.Errorf("restore gave %q: want the copies beside the link, not beside its target", got)
	}
}

// Advise trace-262g: the log's own name is the one its folder lists for it, whatever case or 8.3 form it was given
// in, for a new row and for a stored one; a log that is a link keeps the link's name (its folder's entry for it).
func TestLogNameSpelledAnotherWayIsOneRow(t *testing.T) {
	dir, db, run := setup(t)
	log := filepath.Join(dir, "history.jsonl")
	os.WriteFile(filepath.Join(dir, "aaa.txt"), nil, 0o644) // listed before the log: the name is found by identity
	others := map[string]string{}
	if upper := filepath.Join(dir, "HISTORY.JSONL"); fileExists(upper) {
		others["its name in capitals"] = upper
	}
	if s := short262(log); s != "" && filepath.Base(s) != "history.jsonl" {
		others["its 8.3 name"] = filepath.Join(dir, filepath.Base(s))
	}
	if len(others) == 0 {
		t.Skip("names are case-sensitive here and the volume keeps no 8.3 names")
	}
	run()
	rows := count(t, db, "select count(*) from source_file")
	for what, other := range others {
		if err := runImport(db, filepath.Join(dir, "projects"), other, "", filepath.Join(dir, "raw"), "acme", "test"); err != nil {
			t.Fatal(what, err)
		}
		if n := count(t, db, "select count(*) from source_file"); n != rows {
			t.Errorf("%s: %d rows, want %d", what, n, rows)
		}
		if _, err := db.Exec("insert into source_file(host, path, spelled) values ('prompt-log', ?, 1)", other); err != nil {
			t.Fatal(err)
		}
		if err := nameStoredSpellings(db, filepath.Join(dir, "raw")); err != nil {
			t.Fatal(err)
		}
		if n := count(t, db, "select count(*) from source_file where path = ? and skipped is null", other); n != 0 {
			t.Errorf("%s: a stored row kept that spelling", what)
		}
		db.Exec("delete from source_file where path = ?", other)
	}
	link := filepath.Join(dir, "linked.jsonl")
	if err := os.Symlink(log, link); err == nil {
		if got, _ := sourceFile(link); filepath.Base(got) != "linked.jsonl" {
			t.Errorf("a log that is a link named %q, want the link's own name", got)
		}
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// The rules of nameStoredSpellings, each case two rows an older build stored for one log through two links: which one
// keeps the name, and when the keeper's copy is set aside (mutants the tests above left alive).
func TestStoredSpellingsKeeperAndCopy(t *testing.T) {
	type row struct {
		readTo int
		copy   string // raw-relative place, "" none
	}
	cases := []struct {
		name          string
		raw           string // the raw folder given, "" none
		a, b          row
		keeper        int // 0: a, 1: b
		restartKeeper bool
	}{
		{"read furthest keeps it", "raw", row{10, "p/x.gz"}, row{50, "p/y.gz"}, 1, false},
		{"first stored on a tie", "raw", row{10, "p/x.gz"}, row{10, "p/y.gz"}, 0, false},
		{"the canonical holder stored second keeps it", "raw", row{50, "p/y.gz"}, row{10, ".claude/history.jsonl.gz"}, 1, false},
		{"the canonical holder keeps it over one read further", "raw", row{10, ".claude/history.jsonl.gz"}, row{50, "p/y.gz"}, 0, false},
		{"no canonical place without a raw folder", "", row{10, ".claude/history.jsonl.gz"}, row{50, "p/y.gz"}, 1, true},
		{"one copy shared: set aside", "raw", row{10, "p/x.gz"}, row{50, "p/x.gz"}, 1, true},
		{"the other has no copy", "raw", row{10, ""}, row{50, "p/x.gz"}, 1, false},
		{"the keeper has no copy", "raw", row{10, "p/x.gz"}, row{50, ""}, 1, false},
		// without the raw folder a copy recorded under a raw folder moved since cannot be told apart (review 810b1ec2dd488d57)
		{"no raw folder: two copies may be one", "", row{10, "p/x.gz"}, row{50, "p/y.gz"}, 1, true},
		// both recorded under raw folders moved since, neither the current one: they cannot be told apart (advise trace-262h)
		{"two older raw folders", "raw", row{10, "../A/p/x.gz"}, row{50, "../B/p/x.gz"}, 1, true},
		{"one copy in this raw folder and one elsewhere", "raw", row{10, "../A/p/x.gz"}, row{50, "p/y.gz"}, 1, false},
		{"no raw folder: the same place is one", "", row{10, "p/x.gz"}, row{50, "p/x.gz"}, 1, true},
	}
	// renamed, both rows stored through links: the keeper is read as a new file, its copy, if any, set aside whole
	// (advise trace-262n); under the name, a already there: it keeps the name, its offset, and its copy unless shared
	for _, c := range cases {
		for _, underName := range []bool{false, true} {
			t.Run(strings.ReplaceAll(c.name, " ", "_")+map[bool]string{true: "/under_the_name"}[underName], func(t *testing.T) {
				dir, db, _ := setup(t)
				var ids []int64
				for i, r := range []row{c.a, c.b} {
					j := filepath.Join(t.TempDir(), "j")
					link262(t, j, dir)
					var as any
					if r.copy != "" {
						as = filepath.Join(dir, "raw", r.copy)
					}
					path := filepath.Join(j, "history.jsonl")
					if underName && i == 0 {
						path = filepath.Join(dir, "history.jsonl")
					}
					res, err := db.Exec("insert into source_file(host, path, read_to_byte, archived_as, archive_bytes, spelled) values ('prompt-log', ?, ?, ?, 20, 1)",
						path, r.readTo, as)
					if err != nil {
						t.Fatal(err)
					}
					id, _ := res.LastInsertId()
					ids = append(ids, id)
				}
				keeperAt, restart, readTo := c.keeper, c.restartKeeper, []row{c.a, c.b}[c.keeper].readTo
				if underName {
					keeperAt, readTo = 0, c.a.readTo
				} else {
					restart, readTo = []row{c.a, c.b}[c.keeper].copy != "", 0
				}
				// a relative row in the same pass is left as it was and the others are still named
				db.Exec("insert into source_file(host, path, spelled) values ('prompt-log', 'history.jsonl', 1)")
				raw := ""
				if c.raw != "" {
					raw = filepath.Join(dir, c.raw)
				}
				if err := nameStoredSpellings(db, raw); err != nil {
					t.Fatal(err)
				}
				keeper, other := ids[keeperAt], ids[1-keeperAt]
				if n := count(t, db, "select count(*) from source_file where id = ? and path = ? and skipped is null and spelled = 0 and read_to_byte = ?", keeper, filepath.Join(dir, "history.jsonl"), readTo); n != 1 {
					t.Errorf("the wrong row keeps the name, or its offset is not %d", readTo)
				}
				if n := count(t, db, "select count(*) from source_file where id = ? and skipped like 'another spelling of %' and spelled = 0", other); n != 1 {
					t.Error("the other row is not kept as another spelling")
				}
				if got := count(t, db, "select count(*) from source_file where id = ? and archive_bytes = -1", keeper) == 1; got != restart {
					t.Errorf("keeper's copy set aside: %v, want %v", got, restart)
				}
				if n := count(t, db, "select count(*) from source_file where path = 'history.jsonl' and spelled = 0 and skipped is null"); n != 1 {
					t.Error("the relative row was named or left waiting")
				}
			})
		}
	}
}

func TestSplitName(t *testing.T) {
	cases := map[string][3]string{"h.jsonl": {"", "", "false"}}
	if runtime.GOOS == "windows" {
		cases[`C:\a\b\h.jsonl`] = [3]string{`C:\a\b`, "h.jsonl", "true"}
		cases[`C:\h.jsonl`] = [3]string{`C:\`, "h.jsonl", "true"}
		cases[`C:/a/h.jsonl`] = [3]string{`C:/a`, "h.jsonl", "true"}
		cases[`C:\a/h.jsonl`] = [3]string{`C:\a`, "h.jsonl", "true"}
		cases[`C:/a\h.jsonl`] = [3]string{`C:/a`, "h.jsonl", "true"}
	} else {
		cases["/a/b/h.jsonl"] = [3]string{"/a/b", "h.jsonl", "true"}
		cases["/h.jsonl"] = [3]string{"/", "h.jsonl", "true"}
		cases["/a/l/../h.jsonl"] = [3]string{"/a/l/..", "h.jsonl", "true"}
	}
	for in, want := range cases {
		f, n, ok := splitName(in)
		if got := [3]string{f, n, fmt.Sprint(ok)}; got != want {
			t.Errorf("splitName(%q) = %q, want %q", in, got, want)
		}
	}
}

// O2 (advise trace-262d): a file at an alias place no row records (an import cut short) is never written: the row
// takes the next alias, the file is left as it was.
func TestOrphanAliasFileIsNeverWritten(t *testing.T) {
	dir, db, _ := setup(t)
	t.Chdir(dir)
	legacyImport262(t, db, dir, "projects", filepath.Join("projects", proj, "s1.jsonl"))
	orphan := filepath.Join(dir, "raw", proj, "s1.jsonl.alias-1.gz")
	os.WriteFile(orphan, []byte("left by an import cut short"), 0o644)
	if err := runImport(db, filepath.Join(dir, "projects"), "", "", filepath.Join(dir, "raw"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(orphan); string(b) != "left by an import cut short" {
		t.Error("the orphan alias file was written")
	}
	whole, _ := os.ReadFile(filepath.Join(dir, "projects", proj, "s1.jsonl"))
	if got := gunzipAll(t, filepath.Join(dir, "raw", proj, "s1.jsonl.alias-2.gz")); got != string(whole) {
		t.Errorf("alias-2 holds %d bytes, want the file whole (%d)", len(got), len(whole))
	}
}

// Advise trace-262d: two live rows an older build left on one copy (two logs, one hashed place). The first to write
// after task 262 finds it held, moves to a place of its own and copies its file there whole, from byte 0, though it had
// read and copied before; the other goes on where it was.
func TestLegacySharedCopyFirstWriterMovesWhole(t *testing.T) {
	dir, db, _ := setup(t)
	a, b := filepath.Join(dir, "a.jsonl"), filepath.Join(dir, "b.jsonl")
	line := func(text string) string {
		return `{"display":"` + text + `","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"` + text + `"}` + "\n"
	}
	os.WriteFile(a, []byte(line("a1")), 0o644)
	os.WriteFile(b, []byte(line("b1")), 0o644)
	raw := filepath.Join(dir, "raw")
	for _, l := range []string{a, b} {
		if err := runImport(db, "", l, "", raw, "acme", "test"); err != nil {
			t.Fatal(err)
		}
	}
	var bAs string
	db.QueryRow("select archived_as from source_file where path = ?", b).Scan(&bAs)
	// the bug before task 262: a's row recorded b's copy as its own
	if _, err := db.Exec("update source_file set archived_as = ?, archive_bytes = (select archive_bytes from source_file where path = ?) where path = ?", bAs, b, a); err != nil {
		t.Fatal(err)
	}
	// and b's row recorded less than the copy holds (a wrote last): an append by b would cut it (review 810b1ec2dd488d57)
	if _, err := db.Exec("update source_file set archive_bytes = archive_bytes - 5 where path = ?", b); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(a, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(line("a2"))
	f.Close()
	if err := runImport(db, "", a, "", raw, "acme", "test"); err != nil {
		t.Fatal(err)
	}
	var aAs string
	db.QueryRow("select archived_as from source_file where path = ?", a).Scan(&aAs)
	if aAs == bAs {
		t.Fatal("a's row still writes b's copy")
	}
	if got := gunzipAll(t, aAs); !strings.Contains(got, "a1") || !strings.Contains(got, "a2") {
		t.Errorf("a's own copy holds %q, want its file whole", got)
	}
	if got := gunzipAll(t, bAs); strings.Contains(got, "a2") {
		t.Errorf("b's copy got a's line: %q", got)
	}
	before := rawFiles262(t, raw)
	f, _ = os.OpenFile(b, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(line("b2"))
	f.Close()
	if err := runImport(db, "", b, "", raw, "acme", "test"); err != nil {
		t.Fatal(err)
	}
	keptWhole(t, before, rawFiles262(t, raw))
}

// Review 810b1ec2dd488d57: a path kept as another spelling that names a file of its own again (the junction replaced
// by a folder) is read as a live source: no longer skipped, read from its start, its old copy set aside whole.
func TestSkippedSpellingLiveAgain(t *testing.T) {
	dir, db, _ := setup(t)
	j, j2 := filepath.Join(t.TempDir(), "j"), filepath.Join(t.TempDir(), "j2")
	link262(t, j, dir)
	link262(t, j2, dir)
	legacyRun262(t, db, dir, j)
	if _, err := db.Exec("insert into source_file(host, path, read_to_byte, archived_as, archive_bytes, spelled) select host, ?, 10, archived_as, archive_bytes, 1 from source_file where host = 'prompt-log'",
		filepath.Join(j2, "history.jsonl")); err != nil {
		t.Fatal(err)
	}
	if err := nameStoredSpellings(db, filepath.Join(dir, "raw")); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(j2, "history.jsonl")
	if n := count(t, db, "select count(*) from source_file where path = ? and skipped is not null", other); n != 1 {
		t.Fatalf("setup: %d skipped rows at the second spelling", n)
	}
	os.Remove(j2)
	os.MkdirAll(j2, 0o755)
	os.WriteFile(other, []byte(`{"display":"un log propio","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"own"}`+"\n"), 0o644)
	raw := filepath.Join(dir, "raw")
	before := rawFiles262(t, raw)
	if err := runImport(db, "", other, "", raw, "acme", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where path = ? and skipped is null", other); n != 1 {
		t.Error("the path is still skipped after its own file was read")
	}
	if n := count(t, db, "select count(*) from event where text like '%un log propio%'"); n != 1 {
		t.Error("the file's prompt was not read")
	}
	keptWhole(t, before, rawFiles262(t, raw))
}

// Advise trace-262i: a row's recorded length never lets it delete bytes its copy holds past that length, whoever
// wrote them (another row's whole member, then a torn one): the copy is set aside whole and made again from byte 0;
// restore reads the set-aside copy up to its torn end, every prompt once.
func TestLongerCopyIsSetAsideWhole(t *testing.T) {
	dir, db, run := setup(t)
	run()
	raw := filepath.Join(dir, "raw", ".claude", "history.jsonl.gz")
	foreign := gzipText(t, `{"display":"de otro escritor","timestamp":1762768801000,"project":"D:\\Work\\acme","sessionId":"f1"}`+"\n")
	torn := gzipText(t, `{"display":"cortado","timestamp":1762768802000,"project":"D:\\Work\\acme","sessionId":"f2"}`+"\n")
	f, _ := os.OpenFile(raw, os.O_APPEND|os.O_WRONLY, 0)
	f.Write(foreign)
	f.Write(torn[:len(torn)/2])
	f.Close()
	before := rawFiles262(t, filepath.Join(dir, "raw"))
	addPrompt(t, dir, "despues-del-largo")
	run()
	// the read rolled back to set the copy aside is not counted (review 13ed15c7dcc4dc48)
	if n := count(t, db, "select events_added from ingest_run order by id desc limit 1"); n != 1 {
		t.Errorf("the run reports %d events added, want 1", n)
	}
	keptWhole(t, before, rawFiles262(t, filepath.Join(dir, "raw")))
	if got := gunzipAll(t, raw); !strings.Contains(got, "despues-del-largo") || !strings.Contains(got, "sesión perdida") || strings.Contains(got, "de otro escritor") {
		t.Errorf("the new copy holds %q, want the log whole and nothing else", got)
	}
	got := h264Restore(t, filepath.Join(dir, "raw"), "acme")
	for _, p := range []string{"de otro escritor", "despues-del-largo", "sesión perdida"} {
		if strings.Count(got, p) != 1 {
			t.Errorf("restore gave %q %d times", p, strings.Count(got, p))
		}
	}
}

// Review 7103f87294f01911: where names fold case, acme and ACME below two projects folders are one copy: the second
// row finds it held and takes a place of its own.
func TestOwnerFoundInAnotherCase(t *testing.T) {
	dir, db, _ := setup(t)
	if !fileExists(filepath.Join(dir, "PROJECTS")) {
		t.Skip("names are case-sensitive here")
	}
	other := filepath.Join(dir, "other")
	os.MkdirAll(filepath.Join(other, strings.ToUpper(proj)), 0o755)
	body, _ := os.ReadFile(filepath.Join(dir, "projects", proj, "s1.jsonl"))
	os.WriteFile(filepath.Join(other, strings.ToUpper(proj), "s1.jsonl"), append(body, []byte(`{"type":"user","uuid":"u-other","timestamp":"2026-11-10T10:50:00.000Z","sessionId":"s1","message":{"role":"user","content":"otra carpeta"}}`+"\n")...), 0o644)
	raw := filepath.Join(dir, "raw")
	if err := runImport(db, filepath.Join(dir, "projects"), "", "", raw, "", "test"); err != nil {
		t.Fatal(err)
	}
	held := filepath.Join(raw, proj, "s1.jsonl.gz")
	was, _ := os.ReadFile(held)
	if err := runImport(db, other, "", "", raw, "", "test"); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.ReadFile(held); !bytes.Equal(now, was) {
		t.Error("the first row's copy was written by the row of the other case")
	}
	if got := gunzipAll(t, filepath.Join(raw, strings.ToUpper(proj), "s1.jsonl.alias-1.gz")); !strings.Contains(got, "otra carpeta") {
		t.Errorf("the other row's own copy holds %q", got)
	}
}

// Review a82325cf9710283c: appendMember adds to a copy only at the length recorded, checked on the copy it opened: a
// longer one (bytes another writer added since any earlier look) is refused as such, untouched.
func TestAppendRefusesALongerCopy(t *testing.T) {
	dir := t.TempDir()
	raw, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	body := gzipText(t, "una línea\n")
	os.WriteFile(filepath.Join(dir, "c.jsonl.gz"), body, 0o644)
	src := strings.NewReader("otra línea\n")
	_, err = appendMember(raw, "c.jsonl.gz", src, 0, int64(src.Len()), int64(len(body))-5, nil)
	if !errors.Is(err, errLongerCopy) {
		t.Errorf("appendMember gave %v, want errLongerCopy", err)
	}
	if now, _ := os.ReadFile(filepath.Join(dir, "c.jsonl.gz")); !bytes.Equal(now, body) {
		t.Error("the longer copy was changed")
	}
}

// Review a82325cf9710283c: on Windows a prompt log given relative to a drive (D:history.jsonl) is read where that
// drive's current folder is.
func TestDriveRelativeLog(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("drive-relative paths are Windows'")
	}
	dir, db, _ := setup(t)
	t.Chdir(dir)
	if err := runImport(db, "", dir[:2]+"history.jsonl", "", filepath.Join(dir, "raw"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where path = ? and read_to_byte > 0", filepath.Join(dir, "history.jsonl")); n != 1 {
		t.Error("the drive-relative log was not read under its name")
	}
}

// Review b3961f346937d160: a copy inside this raw folder is the place it is exactly; only one recorded under another
// raw folder is matched by its end. A deeper copy ending in the same names neither holds a place nor loses its length.
func TestDeeperCopyHoldsNoOtherPlace(t *testing.T) {
	_, db, _ := setup(t)
	raw := filepath.Join(t.TempDir(), "raw")
	deep := filepath.Join(raw, "p", "s", "subagents", "x.jsonl.gz")
	if _, err := db.Exec("insert into source_file(host, path, archived_as, archive_bytes) values ('claude-code', '/a', ?, 99)", deep); err != nil {
		t.Fatal(err)
	}
	im := &importer{db: db, archiveDir: raw}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	place := filepath.Join(raw, "subagents", "x.jsonl.gz")
	got, fresh, err := im.ownPlace(tx, transcriptRow{id: -1, host: "claude-code"}, place)
	if err != nil || got != place || fresh {
		t.Errorf("ownPlace = %q %v %v, want the place itself", got, fresh, err)
	}
	var n int
	tx.QueryRow("select archive_bytes from source_file where path = '/a'").Scan(&n)
	if n != 99 {
		t.Errorf("the deeper copy's length became %d", n)
	}
}

// Review b3961f346937d160: off Windows a relative log with ".." from a folder reached through a link is the file the
// kernel opens from the physical folder, not the one the logical $PWD names.
func TestRelativeDotDotFromALinkedFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves .. by name")
	}
	dir, db, _ := setup(t)
	os.MkdirAll(filepath.Join(dir, "data", "project"), 0o755)
	os.MkdirAll(filepath.Join(dir, "work"), 0o755)
	os.Symlink(filepath.Join(dir, "data", "project"), filepath.Join(dir, "work", "link"))
	line := func(text string) []byte {
		return []byte(`{"display":"` + text + `","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"` + text + `"}` + "\n")
	}
	os.WriteFile(filepath.Join(dir, "data", "history.jsonl"), line("kernel"), 0o644)
	os.WriteFile(filepath.Join(dir, "work", "history.jsonl"), line("logical"), 0o644)
	t.Chdir(filepath.Join(dir, "work", "link")) // sets $PWD to the logical path too
	if err := runImport(db, "", "../history.jsonl", "", "", "acme", "test"); err != nil {
		t.Fatal(err)
	}
	if count(t, db, "select count(*) from event where text like '%kernel%'") != 1 || count(t, db, "select count(*) from event where text like '%logical%'") != 0 {
		t.Error("the import read the log the logical folder names, not the kernel's")
	}
}

// Review f96d26ca595ccb69: a Codex rollout's row has no tail hash to prove its file is still the one it read, so a
// row the pass gives a new name is read again from its start (its events are keyed: nothing doubles); a row already
// under its name keeps its offset.
func TestRenamedRolloutIsReadAgain(t *testing.T) {
	dir, db, _ := setup(t)
	j := filepath.Join(t.TempDir(), "j")
	link262(t, j, dir)
	os.MkdirAll(filepath.Join(dir, "sessions"), 0o755)
	os.WriteFile(filepath.Join(dir, "sessions", "r.jsonl"), []byte("{}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "sessions", "s.jsonl"), []byte("{}\n"), 0o644)
	for _, p := range []string{filepath.Join(j, "sessions", "r.jsonl"), filepath.Join(dir, "sessions", "s.jsonl")} {
		if _, err := db.Exec("insert into source_file(host, path, read_to_byte, size, mtime, skipped, bad_lines, spelled) values ('codex', ?, 3, 3, 'then', 'scope:acme', 1, 1)", p); err != nil {
			t.Fatal(err)
		}
	}
	if err := nameStoredSpellings(db, ""); err != nil {
		t.Fatal(err)
	}
	// read as a new file: no offset, no scope mark, no broken lines counted (review 71ce10a0a7ba0a77)
	if n := count(t, db, "select count(*) from source_file where path = ? and read_to_byte = 0 and size is null and mtime is null and skipped is null and bad_lines = 0", filepath.Join(dir, "sessions", "r.jsonl")); n != 1 {
		t.Error("the renamed rollout keeps what it read under another file's name")
	}
	if n := count(t, db, "select count(*) from source_file where path = ? and read_to_byte = 3", filepath.Join(dir, "sessions", "s.jsonl")); n != 1 {
		t.Error("a rollout already under its name lost its offset")
	}
}

// Review f96d26ca595ccb69: off Windows a backslash is part of a name: a copy named a\b.jsonl.gz is found as its owner's.
func TestBackslashNameHasItsOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a backslash separates names on Windows")
	}
	_, db, _ := setup(t)
	raw := filepath.Join(t.TempDir(), "raw")
	place := filepath.Join(raw, "p", `a\b.jsonl.gz`)
	if _, err := db.Exec("insert into source_file(host, path, archived_as, archive_bytes) values ('claude-code', '/a', ?, 9)", place); err != nil {
		t.Fatal(err)
	}
	im := &importer{db: db, archiveDir: raw}
	tx, _ := db.Begin()
	defer tx.Rollback()
	if held, err := im.recorded(tx, -1, place, true); err != nil || !held {
		t.Errorf("recorded = %v %v, want the copy held", held, err)
	}
}

// Review 71ce10a0a7ba0a77: restore reads the raw folder as given: a .claude folder in it that is a link to another
// folder is refused as before task 262, never resolved into a plain folder whose prompt logs would be read.
func TestRestoreRefusesALinkedClaudeFolder(t *testing.T) {
	dir := t.TempDir()
	raw, elsewhere := filepath.Join(dir, "raw"), filepath.Join(dir, "elsewhere")
	os.MkdirAll(filepath.Join(elsewhere, promptLogsDir), 0o755)
	os.MkdirAll(raw, 0o755)
	line := func(text string) []byte {
		return gzipText(t, `{"display":"`+text+`","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"`+text+`"}`+"\n")
	}
	os.WriteFile(filepath.Join(elsewhere, promptLogsDir, "0123456789abcdef.gz"), line("ajeno"), 0o644)
	os.WriteFile(filepath.Join(elsewhere, "history.jsonl.gz"), line("ajeno2"), 0o644) // the log's own copy too (review 5cc17a681669)
	link262(t, filepath.Join(raw, ".claude"), elsewhere)
	db := h264DB(t, filepath.Join(t.TempDir(), "restored.db"))
	if err := runImport(db, raw, filepath.Join(raw, ".claude", "history.jsonl.gz"), "", "", "", "restore"); err == nil || !strings.Contains(err.Error(), "a link") {
		t.Errorf("restore ended with %v, want the linked .claude refused", err)
	}
	if got := mutStr(t, db, `select coalesce(group_concat(text, ' | '), '') from event`); strings.Contains(got, "ajeno") {
		t.Errorf("restore read a prompt log from the folder .claude leads to: %q", got)
	}
}

// Review e7a9351676d53f2b: a row kept as another spelling is read no more, so it keeps no broken-line count a later
// read of a new file there (clearMark for a rollout) would add to.
func TestSpellingKeepsNoBrokenLines(t *testing.T) {
	dir, db, _ := setup(t)
	os.MkdirAll(filepath.Join(dir, "sessions"), 0o755)
	os.WriteFile(filepath.Join(dir, "sessions", "r.jsonl"), []byte("{}\n"), 0o644)
	for i, n := range []string{"j", "j2"} {
		j := filepath.Join(t.TempDir(), n)
		link262(t, j, dir)
		if _, err := db.Exec("insert into source_file(host, path, read_to_byte, bad_lines, spelled) values ('codex', ?, ?, 1, 1)", filepath.Join(j, "sessions", "r.jsonl"), 10-i); err != nil {
			t.Fatal(err)
		}
	}
	if err := nameStoredSpellings(db, ""); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where skipped like 'another spelling of %' and bad_lines = 0"); n != 1 {
		t.Error("the row kept as another spelling keeps its broken-line count")
	}
}

// Review 0ef6956664705194: a path kept as another spelling that names a file again claims nothing of what it held:
// not the canonical place, nor the pin of the default prompt log.
func TestSkippedSpellingLiveAgainIsNotTheDefault(t *testing.T) {
	_, db, _ := setup(t)
	p := filepath.Join(t.TempDir(), "history.jsonl")
	if _, err := db.Exec("insert into source_file(host, path, skipped, default_log) values ('prompt-log', ?, 'another spelling of x', 1)", p); err != nil {
		t.Fatal(err)
	}
	tx, _ := db.Begin()
	defer tx.Rollback()
	if _, err := loadTranscriptRow(tx, "prompt-log", p); err != nil {
		t.Fatal(err)
	}
	var pinned int
	tx.QueryRow("select default_log from source_file where path = ?", p).Scan(&pinned)
	if pinned != 0 {
		t.Error("the row read again keeps the default prompt log's pin")
	}
}

// Review 0ef6956664705194: off Windows a root the kernel cannot open (more links in a row than it follows) is not
// resolved by EvalSymlinks into one it reads: reported, nothing read.
func TestRootTheKernelCannotOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the link chain limit is the Unix kernel's")
	}
	dir, db, _ := setup(t)
	prev := filepath.Join(dir, "projects")
	for i := 0; i < 41; i++ {
		l := filepath.Join(dir, fmt.Sprintf("l%d", i))
		if err := os.Symlink(prev, l); err != nil {
			t.Fatal(err)
		}
		prev = l
	}
	if _, err := os.Stat(prev); err == nil {
		t.Skip("this kernel follows 41 links")
	}
	err := runImport(db, prev, "", "", filepath.Join(dir, "raw"), "acme", "test")
	if err == nil {
		t.Error("a root the kernel cannot open was not reported")
	}
	if n := count(t, db, "select count(*) from source_file"); n != 0 {
		t.Errorf("%d rows read through it", n)
	}
}

// Review 5bfa3116bdd68537: a path the kernel refuses for another reason than not being there keeps its spelling, so
// what reads it fails closed (the prompt log's identity unknown: no transcript read), never as no path at all.
func TestRefusedPathKeepsItsSpelling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the link chain limit is the Unix kernel's")
	}
	dir := t.TempDir()
	prev := filepath.Join(dir, "real")
	os.MkdirAll(prev, 0o755)
	for i := 0; i < 41; i++ {
		l := filepath.Join(dir, fmt.Sprintf("l%d", i))
		os.Symlink(prev, l)
		prev = l
	}
	if _, err := os.Stat(prev); err == nil {
		t.Skip("this kernel follows 41 links")
	}
	got, err := sourcePath(prev)
	if err == nil || got != prev {
		t.Errorf("sourcePath = %q, %v; want the spelling kept and the error", got, err)
	}
	if got, _ := sourceFile(filepath.Join(prev, "history.jsonl")); got == "" {
		t.Error("the prompt log under a refused folder became no log at all")
	}
}

// Review 05fceeaad038313f: a prompt log under a ".." the kernel refuses (a link loop) keeps its spelling too, never
// becomes no log at all: its identity check fails closed.
func TestRefusedDotDotLogKeepsItsSpelling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves .. by name")
	}
	dir := t.TempDir()
	loop := filepath.Join(dir, "loop")
	os.Symlink(loop, loop)
	p := loop + "/../history.jsonl"
	if got, err := sourceFile(p); got != p || err == nil {
		t.Errorf("sourceFile = %q, %v; want the spelling kept and the error", got, err)
	}
}

// log262 writes a prompt log: first, then enough shared lines that its last 4 KB (tailHash's window) are shared.
func log262(t *testing.T, folder, first string) {
	t.Helper()
	os.MkdirAll(folder, 0o755)
	var b strings.Builder
	b.WriteString(`{"display":"` + first + `","timestamp":1762768800000,"project":"D:\\Work\\acme","sessionId":"` + first + `"}` + "\n")
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&b, `{"display":"compartida-%03d","timestamp":%d,"project":"D:\\Work\\acme","sessionId":"c%03d"}`+"\n", i, 1762768900000+i, i)
	}
	if err := os.WriteFile(filepath.Join(folder, "history.jsonl"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Review ce4d8f45dd7fc7a2 (advise trace-262m, 262n): the pass knows where a stored spelling leads now, never where it
// led when its row was read. A row given a new name is read as a new file: nothing of another file's offset skips
// this one's prompts, and the copy it made is set aside whole. Two ways to a new file under an old spelling: a
// junction retargeted, a junction replaced by a folder (reached by a spelling the pass renames).
func TestRenamedRowIsReadAsANewFile(t *testing.T) {
	for _, c := range []struct{ name, way string }{{"retargeted", "retarget"}, {"now a folder", "folder"}} {
		t.Run(c.name, func(t *testing.T) {
			_, db, _ := setup(t)
			base := t.TempDir()
			a, b, j, raw := filepath.Join(base, "a"), filepath.Join(base, "b"), filepath.Join(base, "j"), filepath.Join(base, "raw")
			log262(t, a, "alfa-primera")
			link262(t, j, a)
			stored := filepath.Join(j, "history.jsonl")
			if c.way == "folder" {
				os.MkdirAll(filepath.Join(base, "x"), 0o755)
				stored = filepath.Join(base, "x") + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Join("j", "history.jsonl")
			}
			im := &importer{db: db, archiveDir: raw, scope: "acme", touched: map[string]struct{}{}, unmapped: map[string]int{},
				beats: newStamper(activeHome, time.Now())}
			if err := im.importFile(stored, "prompt-log"); err != nil {
				t.Fatal(err)
			}
			im.closeRaw()
			db.Exec("update source_file set spelled = 1")
			before := rawFiles262(t, raw)
			os.Remove(j)
			log := filepath.Join(b, "history.jsonl")
			if c.way == "retarget" { // as long as alfa-primera: the same length, the same last 4 KB
				log262(t, b, "beta-primera")
				link262(t, j, b)
			} else {
				log262(t, j, "beta-primera")
				log = filepath.Join(j, "history.jsonl")
			}
			if err := runImport(db, filepath.Join(base, "none"), log, "", raw, "acme", "test"); err != nil {
				t.Fatal(err)
			}
			if n := count(t, db, "select count(*) from event where text like '%beta-primera%'"); n != 1 {
				t.Fatalf("the new file's first prompt stored %d times, want 1: the old offset skipped it", n)
			}
			keptWhole(t, before, rawFiles262(t, raw))
			got := h264Restore(t, raw, "acme")
			for _, p := range []string{"alfa-primera", "beta-primera", "compartida-079"} {
				if n := strings.Count(got, p); n != 1 {
					t.Errorf("restore gave %q %d times, want 1", p, n)
				}
			}
		})
	}
}

// Reviews c22799700d065162, 23e233e5ab90bfcc (advise trace-262o): -projects and -codex over one folder name one row
// per file, and one row holds one reader's progress. In one import a rollout is the Codex reader's: the transcript
// walk leaves it (no row read as a transcript, no copy in raw), so nothing is read again at each import; a file there
// with no session_meta is no rollout and stays the walk's. Imports that alternate the readers read it from its start
// each time (the task 290 rule), never skip it as unchanged.
func TestRolloutReadByBothReaders(t *testing.T) {
	setupHome := func(t *testing.T) (db *sql.DB, home, raw string) {
		_, db, _ = setup(t)
		base := t.TempDir()
		home, raw = filepath.Join(base, "home"), filepath.Join(base, "raw")
		os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
		os.WriteFile(filepath.Join(home, "sessions", "rollout-1.jsonl"), []byte(rolloutText("r262", home, "NONCE_BOTH", 1)), 0o644)
		t.Chdir(base)
		return db, home, raw
	}
	turn := func(t *testing.T, db *sql.DB, run int) {
		t.Helper()
		if n := count(t, db, "select count(*) from event where text like '%NONCE_BOTH%'"); n != 1 {
			t.Fatalf("run %d: the rollout's turn stored %d times, want 1", run, n)
		}
	}
	t.Run("one import, both roots", func(t *testing.T) {
		db, home, raw := setupHome(t)
		os.WriteFile(filepath.Join(home, "sessions", "rollout-example.jsonl"), []byte(`{"type":"user","uuid":"u262r","timestamp":"2026-11-10T10:40:00.000Z","sessionId":"s262r","message":{"role":"user","content":"NONCE_CLAUDE"}}`+"\n"), 0o644)
		for i := 1; i <= 2; i++ {
			if err := runImport(db, "home", "", home, raw, "", "test"); err != nil {
				t.Fatal(err)
			}
			turn(t, db, i)
		}
		if n := count(t, db, "select count(*) from source_file where path like '%rollout-1.jsonl' and coalesce(read_as, host) = 'codex'"); n != 1 {
			t.Error("the rollout was read as a transcript")
		}
		files := rawFiles262(t, raw)
		for p := range files {
			if strings.Contains(p, "rollout-1") {
				t.Errorf("the rollout has a copy in raw: %s", p)
			}
		}
		if n := count(t, db, "select count(*) from event where text like '%NONCE_CLAUDE%'"); n != 1 || len(files) != 1 {
			t.Errorf("a transcript named like a rollout: %d events, %d copies; want 1 and 1", n, len(files))
		}
	})
	t.Run("imports alternating the readers", func(t *testing.T) {
		db, home, _ := setupHome(t)
		if err := runImport(db, "home", "", "", "", "", "test"); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 2; i++ {
			if err := runImport(db, "", "", home, "", "", "test"); err != nil {
				t.Fatal(err)
			}
			turn(t, db, i)
		}
		if n := count(t, db, "select count(*) from source_file where path like '%rollout-1.jsonl'"); n != 1 {
			t.Errorf("%d rows for the rollout, want 1", n)
		}
	})
}

// Review 23e233e5ab90bfcc: a row scope-marked by the Codex reader still owns the copy the transcript walk made; only a
// row kept as another spelling holds none.
func TestScopeMarkedRowKeepsItsCopy(t *testing.T) {
	_, db, _ := setup(t)
	raw := filepath.Join(t.TempDir(), "raw")
	place := filepath.Join(raw, "p", "s.jsonl.gz")
	if _, err := db.Exec("insert into source_file(host, path, archived_as, archive_bytes, skipped) values ('codex', '/a', ?, 9, 'scope:acme')", place); err != nil {
		t.Fatal(err)
	}
	im := &importer{db: db, archiveDir: raw}
	tx, _ := db.Begin()
	defer tx.Rollback()
	if held, err := im.recorded(tx, -1, place, true); err != nil || !held {
		t.Errorf("recorded = %v %v, want the copy held by the scope-marked row", held, err)
	}
	if ids, _, err := im.holders(tx, -1); err != nil || len(ids) != 0 {
		t.Fatalf("holders: %v %v", ids, err)
	}
	canon := filepath.Join(raw, ".claude", "history.jsonl.gz")
	tx.Exec("update source_file set archived_as = ?", canon)
	if ids, _, err := im.holders(tx, -1); err != nil || len(ids) != 1 {
		t.Errorf("holders of the canonical place = %v %v, want the scope-marked row", ids, err)
	}
}

// Review d4a9b1015c9c93f2: imports alternating the readers over one folder with raw copies on: the copy the
// transcript walk made is set aside whole when the other reader takes the row, never appended the file again.
func TestAlternatingReadersNeverDoubleACopy(t *testing.T) {
	_, db, _ := setup(t)
	base := t.TempDir()
	home, raw := filepath.Join(base, "home"), filepath.Join(base, "raw")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	os.WriteFile(filepath.Join(home, "sessions", "rollout-1.jsonl"), []byte(rolloutText("r262a", home, "NONCE_ALT", 1)), 0o644)
	for _, codex := range []bool{false, true, false, true, false} {
		projects, c := home, ""
		if codex {
			projects, c = "", home
		}
		if err := runImport(db, projects, "", c, raw, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	whole, _ := os.ReadFile(filepath.Join(home, "sessions", "rollout-1.jsonl"))
	files := rawFiles262(t, raw)
	if got := gunzipAll(t, filepath.Join(raw, "sessions", "rollout-1.jsonl.gz")); got != string(whole) {
		t.Errorf("the live copy holds %d bytes, want the rollout whole (%d)", len(got), len(whole))
	}
	for p := range files { // the copies set aside at each turn: each the file once (advise trace-262p)
		if got := gunzipAll(t, p); got != string(whole) {
			t.Errorf("%s holds %d bytes, want the rollout once (%d)", filepath.Base(p), len(got), len(whole))
		}
	}
}

// Review 472663374c52c81e: the Codex reader taking a row the transcript walk copied reads it as a new file and keeps
// that copy with an unknown length, as a renamed row does: a transcript import without raw copies in between never
// leaves a length that later copies go on from, skipping what was read meanwhile.
func TestReaderSwitchLeavesNoStaleCopyLength(t *testing.T) {
	_, db, _ := setup(t)
	base := t.TempDir()
	home, raw := filepath.Join(base, "home"), filepath.Join(base, "raw")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	log := filepath.Join(home, "sessions", "rollout-1.jsonl")
	os.WriteFile(log, []byte(rolloutText("r262s", home, "NONCE_S1", 1)), 0o644)
	steps := []struct {
		projects, codex, raw string
		add                  string
	}{{home, "", raw, "NONCE_S2"}, {"", home, "", "NONCE_S3"}, {home, "", "", "NONCE_S4"}, {home, "", raw, ""}}
	for i, s := range steps {
		if err := runImport(db, s.projects, "", s.codex, s.raw, "", "test"); err != nil {
			t.Fatal(err)
		}
		if s.add != "" {
			appendUser(t, log, s.add, i+2)
		}
	}
	whole, _ := os.ReadFile(log)
	if got := gunzipAll(t, filepath.Join(raw, "sessions", "rollout-1.jsonl.gz")); got != string(whole) {
		t.Errorf("the live copy holds %d bytes, want the file whole (%d): %q", len(got), len(whole), got)
	}
}

// Review 472663374c52c81e: a rollout made after the Codex walk listed its folder, found by the transcript walk of the
// same import, is still the Codex reader's: left by the walk, read by the Codex reader in that import.
func TestRolloutMadeBetweenTheWalks(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	late := filepath.Join(home, "sessions", "rollout-late.jsonl")
	os.WriteFile(late, []byte(rolloutText("r262l", home, "NONCE_LATE", 1)), 0o644)
	im := &importer{db: db, scope: "", touched: map[string]struct{}{}, unmapped: map[string]int{}, beats: newStamper(activeHome, time.Now()),
		codexHome: home, rollouts: map[string]bool{}} // listed before the file was made
	im.importTranscripts([]string{late}, nil)
	if n := count(t, db, "select count(*) from source_file where path = ?", late); n != 0 {
		t.Error("the transcript walk read a rollout of this import")
	}
	if len(im.late) != 1 || im.late[0] != late {
		t.Errorf("late rollouts %v, want the one the walk left", im.late)
	}
}

// Review b271325760b7554e: a transcript read clears a scope mark the Codex reader left on the row: the file is read.
func TestTranscriptReadClearsAScopeMark(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	os.WriteFile(filepath.Join(home, "sessions", "rollout-1.jsonl"), []byte(rolloutText("r262m", filepath.Join(home, "elsewhere"), "NONCE_MARK", 1)), 0o644)
	if err := runImport(db, "", "", home, "", "acme", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where skipped = 'scope:acme'"); n != 1 {
		t.Fatalf("the rollout out of scope was not marked: %d", n)
	}
	if err := runImport(db, home, "", "", "", "", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where path like '%rollout-1.jsonl' and skipped is null"); n != 1 {
		t.Error("the row the transcript walk read keeps the Codex reader's scope mark")
	}
}

// Review 4e987f793ddd53ba: where names fold case, a log given in another case is named by the entry its folder lists
// in any case before one found by identity alone, so a hard link beside it with another name (aaa.gz, listed first)
// never names it.
func TestOwnNamePrefersTheCaseFoldedEntry(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "history.jsonl")
	os.WriteFile(log, []byte("{}\n"), 0o644)
	if !fileExists(filepath.Join(dir, "HISTORY.JSONL")) {
		t.Skip("names are case-sensitive here")
	}
	if err := os.Link(log, filepath.Join(dir, "aaa.gz")); err != nil {
		t.Skip(err)
	}
	if got := ownName(dir, "HISTORY.JSONL"); got != "history.jsonl" {
		t.Errorf("ownName = %q, want history.jsonl", got)
	}
}

// Review e1ea1864a7e0418c (advise trace-262q): a log given by its 8.3 name, a hard link beside it under another name
// (aaa.gz, listed first): the log is named by its long name, never by the link, and its prompts are read. Identity
// alone names it only when one entry has it.
func TestShortNameBesideAHardLink(t *testing.T) {
	dir, db, _ := setup(t)
	log := filepath.Join(dir, "history.jsonl")
	s := short262(log)
	if s == "" || filepath.Base(s) == "history.jsonl" {
		t.Skip("the volume keeps no 8.3 names")
	}
	if err := os.Link(log, filepath.Join(dir, "aaa.gz")); err != nil {
		t.Skip(err)
	}
	if got := ownName(dir, filepath.Base(s)); got != "history.jsonl" {
		t.Errorf("ownName(%s) = %q, want history.jsonl", filepath.Base(s), got)
	}
	if err := runImport(db, filepath.Join(dir, "projects"), filepath.Join(dir, filepath.Base(s)), "", filepath.Join(dir, "raw"), "acme", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from event where text like '%sesión perdida%'"); n != 1 {
		t.Errorf("the log's prompt stored %d times, want 1", n)
	}
}

// The walk leaves to the Codex reader only what that reader lists: a file named like a rollout, under the Codex
// folder's rollout folders, opening with a session_meta; a missing one is none (mutants ownRollout, isRollout left).
func TestOwnRolloutOnlyUnderItsFolders(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	meta := []byte(rolloutText("r262o", home, "NONCE_OWN", 1))
	cases := map[string]bool{
		filepath.Join(home, "sessions", "rollout-1.jsonl"): true,
		filepath.Join(home, "sessions", "other.jsonl"):     false, // not named like one
		filepath.Join(home, "rollout-2.jsonl"):             false, // not under sessions or archived_sessions
	}
	for p := range cases {
		os.WriteFile(p, meta, 0o644)
	}
	cases[filepath.Join(home, "sessions", "rollout-gone.jsonl")] = false
	im := &importer{codexHome: home}
	for p, want := range cases {
		if listed, got := im.ownRollout(p); got != want || got && listed != p {
			t.Errorf("ownRollout(%s) = %q, %v; want %v", filepath.Base(p), listed, got, want)
		}
	}
	if _, own := (&importer{}).ownRollout(filepath.Join(home, "sessions", "rollout-1.jsonl")); own {
		t.Error("a rollout left to a Codex reader this import does not run")
	}
}

// Review trace-d4bd9fcb4c10-8ab5ce9c3880: sessions and archived_sessions linked to one folder are walked once: each
// rollout listed once.
func TestRolloutFoldersLinkedToOne(t *testing.T) {
	base := t.TempDir()
	real, home := filepath.Join(base, "real"), filepath.Join(base, "home")
	os.MkdirAll(real, 0o755)
	os.MkdirAll(home, 0o755)
	os.WriteFile(filepath.Join(real, "rollout-1.jsonl"), []byte(rolloutText("r262d", home, "NONCE_ONCE", 1)), 0o644)
	link262(t, filepath.Join(home, "sessions"), real)
	link262(t, filepath.Join(home, "archived_sessions"), real)
	if got, _ := codexFiles(home); len(got) != 1 {
		t.Errorf("listed %v, want the rollout once", got)
	}
}

// A rollout the Codex walk listed is left to it once, never added again as found late (mutant listRollouts left).
func TestListedRolloutIsNotLate(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	p := filepath.Join(home, "sessions", "rollout-1.jsonl")
	os.WriteFile(p, []byte(rolloutText("r262n", home, "NONCE_LISTED", 1)), 0o644)
	im := &importer{}
	if got := im.listRollouts(home); len(got) != 1 || got[0] != p {
		t.Fatalf("listed %v", got)
	}
	if !im.leftToCodex(p) || len(im.late) != 0 {
		t.Errorf("a listed rollout: left %v, late %v; want left, not late", im.leftToCodex(p), im.late)
	}
}

// appendFrom, where a write starts: a copy started over is set aside whole first, if it holds a byte; an append goes
// on at the recorded length (mutants left, review of the batch's UB pass).
func TestAppendFromStartsOver(t *testing.T) {
	cases := []struct {
		name  string
		held  []byte // the copy there before, nil none
		s     span
		size  int64
		want  int64
		aside bool
	}{
		{"a rewrite", gzipText(t, "abc"), span{from: 0, end: 3, restart: true}, 9, 0, true},
		{"from byte 0, one byte held", gzipText(t, "x"), span{from: 0, end: 3}, 9, 0, true},
		{"from byte 0, nothing held", gzipText(t, ""), span{from: 0, end: 3}, 9, 0, false},
		{"from byte 0, no copy", nil, span{from: 0, end: 3}, 9, 0, false},
		{"an append", gzipText(t, "abc"), span{from: 5, end: 8}, 9, 9, false},
	}
	for _, c := range cases {
		t.Run(strings.ReplaceAll(c.name, " ", "_"), func(t *testing.T) {
			dir := t.TempDir()
			os.MkdirAll(filepath.Join(dir, "p"), 0o755)
			if c.held != nil {
				os.WriteFile(filepath.Join(dir, "p", "s.jsonl.gz"), c.held, 0o644)
			}
			raw, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			got, err := appendFrom(raw, filepath.Join("p", "s.jsonl.gz"), c.s, c.size)
			aside, _ := filepath.Glob(filepath.Join(dir, "p", "*.replaced-*"))
			if err != nil || got != c.want || (len(aside) == 1) != c.aside {
				t.Errorf("appendFrom = %d, %v, set aside %v; want %d, set aside %v", got, err, aside, c.want, c.aside)
			}
		})
	}
}

// unknownLength marks every live row left on a copy whose recorded length is not what the copy holds, or any length
// when the copy is gone; a row kept as another spelling holds none and is left as it is.
func TestUnknownLengthMarksTheRowsLeft(t *testing.T) {
	_, db, _ := setup(t)
	rawDir := filepath.Join(t.TempDir(), "raw")
	os.MkdirAll(filepath.Join(rawDir, "p"), 0o755)
	place, gone := filepath.Join(rawDir, "p", "s.jsonl.gz"), filepath.Join(rawDir, "p", "t.jsonl.gz")
	os.WriteFile(place, []byte("12345"), 0o644)
	rows := []struct {
		at      string
		length  int
		skipped any
		want    int
	}{
		{place, 3, nil, -1}, {place, 5, nil, 5}, {place, 7, nil, -1}, {place, 3, "another spelling of x", 3},
		{gone, 1, nil, -1}, {gone, 0, nil, -1},
	}
	var ids []int64
	for i, r := range rows {
		res, err := db.Exec("insert into source_file(host, path, archived_as, archive_bytes, skipped) values ('claude-code', ?, ?, ?, ?)", fmt.Sprintf("/f%d", i), r.at, r.length, r.skipped)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		ids = append(ids, id)
	}
	im := &importer{db: db, archiveDir: rawDir}
	defer im.closeRaw()
	tx, _ := db.Begin()
	for _, p := range []string{place, gone} {
		if err := im.unknownLength(tx, -1, p); err != nil {
			t.Fatal(err)
		}
	}
	tx.Commit()
	for i, r := range rows {
		if got := count(t, db, "select archive_bytes from source_file where id = ?", ids[i]); got != r.want {
			t.Errorf("row %d (length %d at %s): archive_bytes %d, want %d", i, r.length, filepath.Base(r.at), got, r.want)
		}
	}
}

// samePlace takes a place it cannot place against the raw folder as the same; foldName folds A to Z where names fold.
func TestSamePlaceAndFoldNameEdges(t *testing.T) {
	im := &importer{archiveDir: "raw"} // relative: no path from it to an absolute place
	if !im.samePlace("x.jsonl.gz", filepath.Join(t.TempDir(), "x.jsonl.gz")) {
		t.Error("a place outside any path from the raw folder was not taken as the same")
	}
	want := "AZaz"
	if foldsCase {
		want = "azaz"
	}
	if got := foldName("AZaz"); got != want {
		t.Errorf("foldName = %q, want %q", got, want)
	}
}

// A name the folder lists in no case but that opens the file (macOS: a name given in NFC, listed in NFD): the one
// entry with its identity names it; with a hard link beside it under another name, neither names it and the name
// given stays (advise trace-262q: identity alone only when one entry has it).
func TestOwnNameByIdentityAlone(t *testing.T) {
	dir := t.TempDir()
	nfd, nfc := "cafe\u0301.jsonl", "caf\u00e9.jsonl"
	os.WriteFile(filepath.Join(dir, nfd), []byte("{}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "zzz.txt"), nil, 0o644) // another file: not the log's
	entries, _ := os.ReadDir(dir)
	if _, err := os.Lstat(filepath.Join(dir, nfc)); err != nil || entries[0].Name() != nfd {
		t.Skip("this file system does not open one form of a name by the other")
	}
	if got := ownName(dir, nfc); got != nfd {
		t.Errorf("ownName = %q, want the entry with its identity %q", got, nfd)
	}
	if err := os.Link(filepath.Join(dir, nfd), filepath.Join(dir, "aaa.gz")); err != nil {
		t.Skip(err)
	}
	if got := ownName(dir, nfc); got != nfc {
		t.Errorf("ownName with a hard link beside it = %q, want the name given %q", got, nfc)
	}
}

// Review c34a2cf6e16a2ae5 (advise trace-262t): an import that dies right after setting a longer copy aside leaves no
// recorded length without a copy: the copy's length was marked unknown and committed first, so the next import
// starts it whole. The death is a Goexit in the hook before the write after the set-aside: deferred rollbacks run,
// the files stay as they are.
func TestLongerCopySetAsideSurvivesACrash(t *testing.T) {
	dir, db, run := setup(t)
	run()
	raw := filepath.Join(dir, "raw", ".claude", "history.jsonl.gz")
	f, _ := os.OpenFile(raw, os.O_APPEND|os.O_WRONLY, 0)
	f.Write(gzipText(t, `{"display":"de otro escritor","timestamp":1762768801000,"project":"D:\\Work\\acme","sessionId":"f1"}`+"\n"))
	f.Close()
	addPrompt(t, dir, "tras-la-caida")
	calls := 0
	beforeRawWrite = func(rel string) {
		if strings.Contains(rel, "history.jsonl") {
			if calls++; calls == 2 { // the write after the set-aside
				runtime.Goexit()
			}
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runImport(db, filepath.Join(dir, "projects"), filepath.Join(dir, "history.jsonl"), filepath.Join(dir, "codex"), filepath.Join(dir, "raw"), "acme", "test")
	}()
	<-done
	beforeRawWrite = func(string) {}
	if calls < 2 {
		t.Fatalf("the hook ran %d times: the import never reached the write after the set-aside", calls)
	}
	if err := runImport(db, filepath.Join(dir, "projects"), filepath.Join(dir, "history.jsonl"), filepath.Join(dir, "codex"), filepath.Join(dir, "raw"), "acme", "test"); err != nil {
		t.Fatalf("the import after the crash: %v", err)
	}
	if got := gunzipAll(t, raw); !strings.Contains(got, "tras-la-caida") || !strings.Contains(got, "sesión perdida") || strings.Contains(got, "de otro escritor") {
		t.Errorf("the copy made after the crash holds %q, want the log whole", got)
	}
	if got := h264Restore(t, filepath.Join(dir, "raw"), "acme"); !strings.Contains(got, "de otro escritor") {
		t.Errorf("restore lost the longer copy's extra bytes: %q", got)
	}
}

// Review f51b9591ba318b9d: a store from before holds a rollout under sessions while the folder is named Sessions: the
// stored-row pass and the Codex walk name it the same way, by the rule each system's names follow, so it stays one row.
func TestStoredRolloutInAFolderOfAnotherCase(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "Sessions"), 0o755)
	body := rolloutText("r262u", home, "NONCE_UPGRADE", 1)
	os.WriteFile(filepath.Join(home, "Sessions", "rollout-1.jsonl"), []byte(body), 0o644)
	if !fileExists(filepath.Join(home, "sessions", "rollout-1.jsonl")) {
		t.Skip("names are case-sensitive here")
	}
	if _, err := db.Exec("insert into source_file(host, path, read_to_byte, size, read_as, spelled) values ('codex', ?, ?, ?, 'codex', 1)",
		filepath.Join(home, "sessions", "rollout-1.jsonl"), len(body), len(body)); err != nil {
		t.Fatal(err)
	}
	if err := runImport(db, "", "", home, "", "", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from source_file where path like '%rollout-1.jsonl'"); n != 1 {
		t.Errorf("%d rows for the rollout, want 1", n)
	}
}

// Review cc3832d7a2ac9377: a Codex sessions folder that is a link into the projects folder: the Codex walk lists the
// rollouts where the link leads, and the transcript walk leaves them there too: one row, no transcript copy.
func TestLinkedSessionsFolderIsTheCodexReaders(t *testing.T) {
	_, db, _ := setup(t)
	base := t.TempDir()
	projects, home, raw := filepath.Join(base, "projects"), filepath.Join(base, "home"), filepath.Join(base, "raw")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	os.MkdirAll(home, 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "rollout-1.jsonl"), []byte(rolloutText("r262k", projects, "NONCE_LINKED", 1)), 0o644)
	link262(t, filepath.Join(home, "sessions"), filepath.Join(projects, "acme"))
	for i := 0; i < 2; i++ {
		if err := runImport(db, projects, "", home, raw, "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, db, "select count(*) from source_file where path like '%rollout-1.jsonl'"); n != 1 {
		t.Errorf("%d rows for the rollout, want 1", n)
	}
	for p := range rawFiles262(t, raw) {
		if strings.Contains(p, "rollout-1") {
			t.Errorf("the rollout has a transcript copy: %s", p)
		}
	}
}

// Review f49cb59b3e8d0c69: a rollout folder the kernel cannot open (more links in a row than it follows) is named as
// the roots are, kernel first: nothing read through it.
func TestRolloutFolderTheKernelCannotOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the link chain limit is the Unix kernel's")
	}
	_, db, _ := setup(t)
	base := t.TempDir()
	real, home := filepath.Join(base, "real"), filepath.Join(base, "home")
	os.MkdirAll(real, 0o755)
	os.MkdirAll(home, 0o755)
	os.WriteFile(filepath.Join(real, "rollout-1.jsonl"), []byte(rolloutText("r262e", home, "NONCE_ELOOP", 1)), 0o644)
	prev := real
	for i := 0; i < 41; i++ {
		l := filepath.Join(base, fmt.Sprintf("l%d", i))
		os.Symlink(prev, l)
		prev = l
	}
	os.Symlink(prev, filepath.Join(home, "sessions"))
	if _, err := os.Stat(filepath.Join(home, "sessions")); err == nil {
		t.Skip("this kernel follows 42 links")
	}
	runImport(db, "", "", home, "", "", "test")
	if n := count(t, db, "select count(*) from source_file where path like '%rollout-1.jsonl'"); n != 0 {
		t.Errorf("%d rows read through a folder the kernel refuses", n)
	}
}

// Review trace-d4bd9fcb4c10-8ab5ce9c3880: on a volume that tells case apart, Sessions beside sessions is another
// folder: its rollout-named file is no rollout of the Codex folder, and the transcript walk keeps it (one row each).
func TestSessionsBesideSessionsOnACaseSensitiveVolume(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	os.MkdirAll(filepath.Join(home, "Sessions"), 0o755)
	lower, upper := filepath.Join(home, "sessions", "rollout-1.jsonl"), filepath.Join(home, "Sessions", "rollout-1.jsonl")
	os.WriteFile(lower, []byte(rolloutText("r262l", home, "NONCE_LOWER", 1)), 0o644)
	os.WriteFile(upper, []byte(rolloutText("r262u2", home, "NONCE_UPPER", 1)), 0o644)
	if a, b := fileText(t, lower), fileText(t, upper); a == b {
		t.Skip("names fold case on this volume")
	}
	for i := 0; i < 2; i++ {
		if err := runImport(db, home, "", home, "", "", "test"); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{lower, upper} {
		if n := count(t, db, "select count(*) from source_file where path = '"+strings.ReplaceAll(p, "'", "''")+"'"); n != 1 {
			t.Errorf("%d rows for %s, want 1", n, p)
		}
	}
}

func fileText(t *testing.T, p string) string { b, _ := os.ReadFile(p); return string(b) }

// Review 70293024e3040330: a rollout folder that is a volume root ends in its separator: a file in it lies below it.
func TestBelowAVolumeRoot(t *testing.T) {
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	f := filepath.Join(root, "rollout-1.jsonl")
	if listed, ok := spelledUnder(root, f); !ok || listed != f {
		t.Errorf("spelledUnder(%s, %s) = %q, %v; want the file", root, f, listed, ok)
	}
	if _, ok := spelledUnder(filepath.Join(root, "sessions"), f); ok {
		t.Errorf("%s taken as below %s", f, filepath.Join(root, "sessions"))
	}
}

// Review c45add8784283fe8: archived_sessions linked inside sessions resolves to the path the sessions walk lists: each
// rollout is listed once. One folder linked under two spellings (macOS case) is listed under each: a known limit
// (advise trace-262w; tasks 315, 319).
func TestOverlappingRolloutFoldersListOnce(t *testing.T) {
	t.Run("archived inside sessions", func(t *testing.T) {
		home := filepath.Join(t.TempDir(), "home")
		inner := filepath.Join(home, "sessions", "archive")
		os.MkdirAll(inner, 0o755)
		os.WriteFile(filepath.Join(inner, "rollout-1.jsonl"), []byte(rolloutText("r262n", home, "NONCE_NESTED", 1)), 0o644)
		link262(t, filepath.Join(home, "archived_sessions"), inner)
		if got, _ := codexFiles(home); len(got) != 1 {
			t.Errorf("listed %v, want the rollout once", got)
		}
	})
}

// Review 031a35a249fb76be: on a volume that tells case apart, Work and work inside a rollout folder are two folders,
// both walked.
func TestRolloutSubfoldersDifferingInCase(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	for _, sub := range []string{"Work", "work"} {
		os.MkdirAll(filepath.Join(home, "sessions", sub), 0o755)
		os.WriteFile(filepath.Join(home, "sessions", sub, "rollout-1.jsonl"), []byte(rolloutText("r262"+sub, home, "NONCE_"+sub, 1)), 0o644)
	}
	if fileText(t, filepath.Join(home, "sessions", "Work", "rollout-1.jsonl")) == fileText(t, filepath.Join(home, "sessions", "work", "rollout-1.jsonl")) {
		t.Skip("names fold case on this volume")
	}
	// archived_sessions linked to one of them is still walked once (review a896775885850df6)
	link262(t, filepath.Join(home, "archived_sessions"), filepath.Join(home, "sessions", "Work"))
	if got, _ := codexFiles(home); len(got) != 2 {
		t.Errorf("listed %v, want both rollouts once", got)
	}
}

// Advise trace-262w: a rollout the Codex walk listed under the second rollout folder's spelling only is not late:
// the transcript walk's copy is matched under every folder holding it, each spelling checked to reach that file.
func TestListedUnderTheSecondFolderIsNotLate(t *testing.T) {
	_, db, _ := setup(t)
	base := t.TempDir()
	real, home := filepath.Join(base, "Real"), filepath.Join(base, "home")
	os.MkdirAll(real, 0o755)
	os.MkdirAll(home, 0o755)
	f := filepath.Join(real, "rollout-1.jsonl")
	os.WriteFile(f, []byte(rolloutText("r262w", home, "NONCE_SECOND", 1)), 0o644)
	link262(t, filepath.Join(home, "sessions"), real)
	link262(t, filepath.Join(home, "archived_sessions"), filepath.Join(base, "real"))
	roots, _ := rolloutRoots(home)
	if len(roots) != 2 || roots[0] == roots[1] || !fileExists(filepath.Join(roots[1], "rollout-1.jsonl")) {
		t.Skip("the two folders resolve to one spelling here, or are two folders")
	}
	second := filepath.Join(roots[1], "rollout-1.jsonl")
	im := &importer{db: db, touched: map[string]struct{}{}, unmapped: map[string]int{}, beats: newStamper(activeHome, time.Now()),
		codexHome: home, rollouts: map[string]bool{second: true}}
	if !im.leftToCodex(f) || len(im.late) != 0 {
		t.Errorf("late %v, want none: %s is listed as %s", im.late, f, second)
	}
}

// Review 2c935e282acb357a: where names fold case, a transcript root spelled sessions/work finds the rollout the Codex
// walk listed under sessions/Work: the same file, so it is not late.
func TestListedUnderAnotherCaseIsNotLate(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	dir := filepath.Join(home, "sessions", "Work", "project")
	os.MkdirAll(dir, 0o755)
	if !fileExists(filepath.Join(home, "sessions", "work")) {
		t.Skip("names are case-sensitive here")
	}
	listed := filepath.Join(dir, "rollout-1.jsonl")
	os.WriteFile(listed, []byte(rolloutText("r262c2", home, "NONCE_FOLDED", 1)), 0o644)
	f := filepath.Join(home, "sessions", "work", "project", "rollout-1.jsonl")
	im := &importer{db: db, touched: map[string]struct{}{}, unmapped: map[string]int{}, beats: newStamper(activeHome, time.Now()),
		codexHome: home, rollouts: map[string]bool{listed: true}}
	if !im.leftToCodex(f) || len(im.late) != 0 {
		t.Errorf("late %v, want none: %s is listed as %s", im.late, f, listed)
	}
}

// Mutator on listed(): a late rollout whose name a listed rollout of another day's folder shares is still late: the
// name alone is no match.
func TestLateRolloutBesideOneOfItsName(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	other := filepath.Join(home, "sessions", "2026", "01", "rollout-1.jsonl")
	late := filepath.Join(home, "sessions", "2026", "02", "rollout-1.jsonl")
	for i, p := range []string{other, late} {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(rolloutText(fmt.Sprintf("r262d%d", i), home, "NONCE_DAY", 1)), 0o644)
	}
	im := &importer{db: db, touched: map[string]struct{}{}, unmapped: map[string]int{}, beats: newStamper(activeHome, time.Now()),
		codexHome: home, rollouts: map[string]bool{other: true}}
	if !im.leftToCodex(late) || len(im.late) != 1 || im.late[0] != late {
		t.Errorf("late %v, want %s", im.late, late)
	}
}

// Advise trace-262y: a rollout folder reached through a link is walked (task 262), but a rollout there that is itself a
// link to a rollout outside is not read: the leaf is looked at, not followed.
func TestRolloutLinkInALinkedFolderIsNotRead(t *testing.T) {
	_, db, _ := setup(t)
	base := t.TempDir()
	real, home, outside := filepath.Join(base, "real"), filepath.Join(base, "home"), filepath.Join(base, "outside")
	for _, d := range []string{real, home, outside} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(outside, "rollout-x.jsonl"), []byte(rolloutText("r262x2", outside, "NONCE_OUTSIDE", 1)), 0o644)
	if err := os.Symlink(filepath.Join(outside, "rollout-x.jsonl"), filepath.Join(real, "rollout-1.jsonl")); err != nil {
		t.Skip("cannot make a file link here:", err)
	}
	link262(t, filepath.Join(home, "sessions"), real)
	if err := runImport(db, "", "", home, "", "", "test"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "select count(*) from event where text like '%NONCE_OUTSIDE%'"); n != 0 {
		t.Errorf("%d events read through a rollout link", n)
	}
	// the late path hands importCodex the path itself
	im := &importer{db: db, touched: map[string]struct{}{}, unmapped: map[string]int{}, beats: newStamper(activeHome, time.Now()), codexHome: home}
	if err := im.importCodex(filepath.Join(real, "rollout-1.jsonl")); err == nil {
		t.Error("importCodex read a rollout link")
	}
	// a link swapped in after the file was looked at: the open itself refuses it (review 0fa2fe2c4dcc613a)
	if f, err := openRollout(filepath.Join(real, "rollout-1.jsonl")); err == nil {
		f.Close()
		t.Error("openRollout opened a rollout link")
	}
	// a rollout folder that is a link to a file: the file is no rollout of it (review 0fa2fe2c4dcc613a)
	home2 := filepath.Join(base, "home2")
	os.MkdirAll(home2, 0o755)
	if err := os.Symlink(filepath.Join(outside, "rollout-x.jsonl"), filepath.Join(home2, "sessions")); err != nil {
		t.Fatal(err)
	}
	if got, _ := codexFiles(home2); len(got) != 0 {
		t.Errorf("listed %v through a rollout folder that is a file", got)
	}
}

// Review c62965be9942b6c1: a listed rollout moved between the walks, its old path left as a link to the new one: the
// link is no listing of the new file (the Codex reader refuses it), so the new one is late and read.
func TestListedLinkIsNoListingOfItsTarget(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "sessions", "a"), 0o755)
	os.MkdirAll(filepath.Join(home, "sessions", "b"), 0o755)
	moved := filepath.Join(home, "sessions", "b", "rollout-1.jsonl")
	old := filepath.Join(home, "sessions", "a", "rollout-1.jsonl")
	os.WriteFile(moved, []byte(rolloutText("r262mv", home, "NONCE_MOVED", 1)), 0o644)
	if err := os.Symlink(moved, old); err != nil {
		t.Skip("cannot make a file link here:", err)
	}
	im := &importer{db: db, touched: map[string]struct{}{}, unmapped: map[string]int{}, beats: newStamper(activeHome, time.Now()),
		codexHome: home, rollouts: map[string]bool{old: true}}
	if !im.leftToCodex(moved) || len(im.late) != 1 || im.late[0] != moved {
		t.Errorf("late %v, want %s", im.late, moved)
	}
}

// Review eae9af627f016b78: a prompt log path ending in a separator names the folder, never a file inside it named
// like the folder.
func TestLogPathEndingInASeparator(t *testing.T) {
	logs := filepath.Join(t.TempDir(), "logs")
	os.MkdirAll(logs, 0o755)
	os.WriteFile(filepath.Join(logs, "logs"), []byte("{}\n"), 0o644)
	given := []string{logs + string(filepath.Separator)}
	if runtime.GOOS == "windows" {
		given = append(given, logs+`\...`) // Win32 reads it as the folder (review 5943548db39c1fea)
	}
	for _, p := range given {
		if got, _ := sourceFile(p); got == filepath.Join(logs, "logs") {
			t.Errorf("sourceFile(%s) = %s, a file inside the folder given", p, got)
		}
	}
}
