package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 290: a file read under one role (a transcript of the walk, or the prompt log given as -history) and then under
// the other is read again from its start, so what the new role finds reaches the store, once.
func TestRoleChangeReadsAgainFromTheStart(t *testing.T) {
	for _, order := range []string{"transcript first", "prompt log first"} {
		t.Run(order, func(t *testing.T) {
			dir := t.TempDir()
			raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
			file := filepath.Join(projects, "acme", "s1.jsonl")
			os.MkdirAll(filepath.Dir(file), 0o755)
			// one line each role reads: a transcript record and a prompt-log line
			os.WriteFile(file, []byte(h289Rec("u1", "s1", "sesion uno")+h264Line("pedido uno", `D:\Work\acme`, "s9", 1)), 0o644)
			db := h264DB(t, filepath.Join(dir, "m.db"))
			roles := []string{"", file, ""} // the walk's transcript, the -history log, the transcript again
			if order == "prompt log first" {
				roles = []string{file, "", file}
			}
			for _, history := range roles {
				h289Import(t, db, projects, history, raw)
			}
			for _, text := range []string{"sesion uno", "pedido uno"} {
				if n := h289Q(t, db, `select count(*) from event where text = ?`, text); n != "1" {
					t.Errorf("%s events hold %q, want 1", n, text)
				}
			}
		})
	}
}

// Review 96faaf38030ae460: a transcript with one broken line read as transcript, prompt log and transcript again counts
// that line once.
func TestRoleChangeCountsBrokenLinesOnce(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	file := filepath.Join(projects, "acme", "s1.jsonl")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte(h289Rec("u1", "s1", "sesion uno")+"{roto\n"), 0o644)
	db := h264DB(t, filepath.Join(dir, "m.db"))
	for i, history := range []string{"", file, ""} {
		h289Import(t, db, projects, history, raw)
		if n := h289Q(t, db, `select bad_lines from source_file where path = ?`, file); n != "1" {
			t.Errorf("after import %d bad_lines %s, want 1", i+1, n)
		}
	}
}

// Review 11042a0ffff09312: a role change keeps the stored offset and hash, so a file rewritten meanwhile is still
// seen as rewritten (its copy set aside), and one not rewritten is parsed from byte 0.
func TestRoleChangeKeepsTheRewriteCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	old := h289Rec("u1", "s1", "sesion vieja")
	os.WriteFile(path, []byte(old), 0o644)
	f, _ := os.Open(path)
	row := transcriptRow{from: int64(len(old)), otherRole: true}
	row.tailSha.String, row.tailSha.Valid = tailHash(f, row.from), true
	f.Close()
	f, _ = os.Open(path)
	if s, changed := row.start(f, int64(len(old)), false); s.restart || s.from != 0 || !changed {
		t.Errorf("unchanged file under the other role: %+v %v, want a read from 0", s, changed)
	}
	f.Close()
	os.WriteFile(path, []byte(h289Rec("u2", "s1", "sesion nueva y distinta")), 0o644)
	f, _ = os.Open(path)
	defer f.Close()
	st, _ := f.Stat()
	if s, _ := row.start(f, st.Size(), false); !s.restart {
		t.Errorf("a rewritten file under the other role was not seen as rewritten: %+v", s)
	}
}

// Publish review trace-c00dc88c80bd-60f42b294b82: a prompt read from a file that was a transcript before does not make
// its session a Claude Code one, on reopening the store or at the transcript's finish, so the session's later prompts
// are stored too.
func TestRoleChangePromptKeepsItsSessionAPromptLogOne(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	file := filepath.Join(projects, "acme", "s1.jsonl")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte(h289Rec("u1", "s1", "sesion uno")+h264Line("pedido uno", `D:\Work\acme`, "s9", 1)), 0o644)
	path := filepath.Join(dir, "m.db")
	db := h264DB(t, path)
	h289Import(t, db, projects, "", raw)
	h289Import(t, db, projects, file, raw)
	db.Close()
	db = h264DB(t, path) // reopened: the store's checks run again
	h289Append(t, file, h264Line("pedido dos", `D:\Work\acme`, "s9", 2))
	h289Import(t, db, projects, file, raw)
	if n := h289Q(t, db, `select count(*) from event where session_id = 's9'`); n != "2" {
		t.Errorf("%s prompts of s9 stored, want 2", n)
	}
	if h := h289Q(t, db, `select host from session where id = 's9'`); h != "prompt-log" {
		t.Errorf("session s9 is %s, want prompt-log", h)
	}
}

// Review 33beb83a17e46265: a store where an earlier version made a session Claude Code's only by prompts read from a
// file once a transcript gets it back as a prompt-log one when opened; a session with a transcript event stays.
func TestPromptOnlySessionIsMendedOnOpen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "m.db")
	db, err := openDB(p)
	if err != nil {
		t.Fatal(err)
	}
	rzExec(t, db, "insert into session(id, host, role, cwd, started_at, ended_at) values ('s9', 'claude-code', 'r', 'c', 'x', 'x'), ('s1', 'claude-code', 'r', 'c', 'x', 'x')")
	rzExec(t, db, "insert into source_file(id, host, path) values (1, 'claude-code', 'p/s1.jsonl')")
	rzExec(t, db, "insert into event(uuid, session_id, seq, ts, speaker, kind, text, file_id) values ('hist:s9:1', 's9', 1, 'x', 'user', 'prompt', 'pedido', 1), ('u1', 's1', 1, 'x', 'user', 'prompt', 'sesion', 1), ('hist:s1:2', 's1', 2, 'x', 'user', 'prompt', 'otro', 1)")
	db.Close()
	if db, err = openDB(p); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := mutStr(t, db, "select group_concat(id || '=' || host) from (select id, host from session order by id)"); got != "s1=claude-code,s9=prompt-log" {
		t.Errorf("hosts = %s", got)
	}
}

// Review eb921b2c2e434726: the prompts an earlier version skipped for such a session, with the log read past them,
// come in once the store gives the session back.
func TestPromptOnlySessionGetsItsSkippedPrompts(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	log := filepath.Join(dir, "h", "history.jsonl")
	h289Append(t, log, h264Line("pedido uno", `D:\Work\acme`, "s9", 1)+h264Line("pedido dos", `D:\Work\acme`, "s9", 2))
	path := filepath.Join(dir, "m.db")
	db := h264DB(t, path)
	h289Import(t, db, projects, log, raw)
	// as an earlier version left it: the session taken for Claude Code's, its second prompt skipped, the log read to its end
	rzExec(t, db, "delete from event where text = 'pedido dos'")
	rzExec(t, db, "update session set host = 'claude-code' where id = 's9'")
	db.Close()
	db = h264DB(t, path)
	h289Import(t, db, projects, log, raw)
	if n := h289Q(t, db, `select count(*) from event where session_id = 's9'`); n != "2" {
		t.Errorf("%s prompts of s9 stored, want 2", n)
	}
}

// Review 62fec43907a369ec 1: the session's prompts skipped in another log, one holding none of its stored prompts,
// come in too.
func TestPromptOnlySessionGetsSkippedPromptsOfAnotherLog(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	a, b := filepath.Join(dir, "a", "history.jsonl"), filepath.Join(dir, "b", "history.jsonl")
	h289Append(t, a, h264Line("pedido uno", `D:\Work\acme`, "s9", 1))
	h289Append(t, b, h264Line("pedido dos", `D:\Work\acme`, "s9", 2))
	path := filepath.Join(dir, "m.db")
	db := h264DB(t, path)
	h289Import(t, db, projects, a, raw)
	h289Import(t, db, projects, b, raw)
	rzExec(t, db, "delete from event where text = 'pedido dos'") // as an earlier version left it: b read, its prompt skipped
	rzExec(t, db, "update session set host = 'claude-code' where id = 's9'")
	db.Close()
	db = h264DB(t, path)
	h289Import(t, db, projects, b, raw)
	if n := h289Q(t, db, `select count(*) from event where session_id = 's9'`); n != "2" {
		t.Errorf("%s prompts of s9 stored, want 2", n)
	}
}

// Review 62fec43907a369ec 2: a file read first as a prompt log and then as a transcript makes its session Claude
// Code's, by the transcript's events.
func TestPromptLogFirstThenTranscriptIsClaudeCode(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	file := filepath.Join(projects, "acme", "s1.jsonl")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte(h264Line("pedido uno", `D:\Work\acme`, "s1", 1)+h289Rec("u1", "s1", "sesion uno")), 0o644)
	path := filepath.Join(dir, "m.db")
	db := h264DB(t, path)
	h289Import(t, db, projects, file, raw)
	h289Import(t, db, projects, "", raw)
	if h := h289Q(t, db, `select host from session where id = 's1'`); h != "claude-code" {
		t.Errorf("session s1 is %s, want claude-code", h)
	}
}

// Review 6731a2e90f009d94: the mend's reread keeps each log's offset and hash, so a log rewritten meanwhile is still
// seen as rewritten.
func TestPromptOnlyMendKeepsTheRewriteCheck(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	log := filepath.Join(dir, "h", "history.jsonl")
	h289Append(t, log, h264Line("pedido uno", `D:\Work\acme`, "s9", 1))
	path := filepath.Join(dir, "m.db")
	db := h264DB(t, path)
	h289Import(t, db, projects, log, raw)
	before := h289Q(t, db, `select read_to_byte || '|' || coalesce(tail_sha, '') from source_file where path = ?`, log)
	rzExec(t, db, "update session set host = 'claude-code' where id = 's9'")
	db.Close()
	db = h264DB(t, path)
	if after := h289Q(t, db, `select read_to_byte || '|' || coalesce(tail_sha, '') from source_file where path = ?`, log); after != before {
		t.Errorf("the mend changed the log's offset and hash: %s, was %s", after, before)
	}
}

// Publish review trace-c00dc88c80bd-15942ce15c09 P2: a store from before read_as, where a file read as a transcript
// was then read as a prompt log, has the prompt log's offset under host claude-code; the column's fill marks such a
// file for one reread, so the transcript records appended between the two reads come in.
// Publish review trace-c00dc88c80bd-f704c96a761b P2: with no prompt in it, the prompt log's read leaves no event; its
// raw copy, in the prompt logs' place, says how it was read last.
// Review 670b0977cdf01779 P2: with no raw folder either, nothing says how it was read last: read again.
// Review 1504701671ee3b88 P2: a raw folder ending in .claude/projects puts the canonical prompt log's copy where a
// .claude project's history.jsonl transcript goes: that place tells nothing either.
func TestLegacyRoleChangeIsReadAgain(t *testing.T) {
	for name, c := range map[string]struct {
		prompt, raw, file string
	}{
		"with a prompt":                      {h264Line("pedido uno", `D:\Work\acme`, "s9", 1), "raw", "s1.jsonl"},
		"with none":                          {"", "raw", "s1.jsonl"},
		"with none and no raw copy":          {"", "", "s1.jsonl"},
		"with none, raw in .claude/projects": {"", ".claude/projects", "history.jsonl"},
	} {
		t.Run(name, func(t *testing.T) {
			prompt, dir := c.prompt, t.TempDir()
			raw, projects := filepath.Join(dir, filepath.FromSlash(c.raw)), filepath.Join(dir, "projects")
			if c.raw == "" {
				raw = ""
			}
			file := filepath.Join(projects, "acme", c.file)
			os.MkdirAll(filepath.Dir(file), 0o755)
			os.WriteFile(file, []byte(h289Rec("u1", "s1", "sesion uno")+prompt), 0o644)
			path := filepath.Join(dir, "m.db")
			db := h264DB(t, path)
			h289Import(t, db, projects, "", raw)
			h289Append(t, file, h289Rec("u2", "s1", "sesion dos"))
			h289Import(t, db, projects, file, raw)
			rzExec(t, db, "alter table source_file drop column read_as") // the store as an earlier version left it
			db.Close()
			db = h264DB(t, path)
			h289Import(t, db, projects, "", raw)
			if n := h289Q(t, db, `select count(*) from event where text = 'sesion dos'`); n != "1" {
				t.Errorf("%s events hold the record appended between the two roles, want 1", n)
			}
		})
	}
}

// Publish review trace-c00dc88c80bd-15942ce15c09 P2: a transcript with a broken line, rewritten as a prompt log and read
// as one, counts no broken line: the count belonged to the contents the rewrite replaced.
func TestRewriteReadAsPromptLogClearsBrokenLines(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	file := filepath.Join(projects, "acme", "s1.jsonl")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte(h289Rec("u1", "s1", "sesion uno")+"{roto\n"), 0o644)
	db := h264DB(t, filepath.Join(dir, "m.db"))
	h289Import(t, db, projects, "", raw)
	os.WriteFile(file, []byte(h264Line("pedido uno", `D:\Work\acme`, "s9", 1)), 0o644)
	h289Import(t, db, projects, file, raw)
	if n := h289Q(t, db, `select bad_lines from source_file where path = ?`, file); n != "0" {
		t.Errorf("bad_lines %s after the rewrite read as a prompt log, want 0", n)
	}
}

// The other way (publish review trace-c00dc88c80bd-f704c96a761b): a prompt log read last as a transcript, which stores
// no event of it, has its raw copy in a transcript's place; the fill marks it, so the prompts appended come in.
// Review 670b0977cdf01779 P2: a project named .claude whose transcript is history.jsonl is copied to
// .claude/projects/.claude/history.jsonl.gz, a transcript's place, not the prompt log's.
// Publish review trace-c00dc88c80bd-a010c700049c: a raw folder whose own path holds .claude/prompt-logs/ does not make
// every copy in it a prompt log's.
func TestLegacyTranscriptReadOfAPromptLogIsReadAgain(t *testing.T) {
	for _, c := range []struct{ rel, raw string }{
		{"acme/s1.jsonl", "raw"}, {".claude/history.jsonl", "raw"}, {"acme/s1.jsonl", ".claude/prompt-logs/raw"},
		{"acme/s1/subagents/.claude/history.jsonl", "raw"}, // review 79d9d8b40f3d0194
	} {
		rel := c.rel
		t.Run(rel+" in "+c.raw, func(t *testing.T) {
			dir := t.TempDir()
			raw, projects, none := filepath.Join(dir, filepath.FromSlash(c.raw)), filepath.Join(dir, "projects"), filepath.Join(dir, "none")
			file := filepath.Join(projects, filepath.FromSlash(rel))
			os.MkdirAll(filepath.Dir(file), 0o755)
			os.MkdirAll(none, 0o755)
			os.WriteFile(file, []byte(h264Line("pedido uno", `D:\Work\acme`, "s9", 1)), 0o644)
			path := filepath.Join(dir, "m.db")
			db := h264DB(t, path)
			h289Import(t, db, none, file, raw)
			h289Append(t, file, h264Line("pedido dos", `D:\Work\acme`, "s9", 2))
			h289Import(t, db, projects, "", raw)
			rzExec(t, db, "alter table source_file drop column read_as") // the store as an earlier version left it
			db.Close()
			db = h264DB(t, path)
			h289Import(t, db, none, file, raw)
			if n := h289Q(t, db, `select count(*) from event where text = 'pedido dos'`); n != "1" {
				t.Errorf("%s events hold the prompt appended between the two roles, want 1", n)
			}
		})
	}
}

// Publish review trace-c00dc88c80bd-b80bf07e3609 P2: a legacy transcript rewritten and read as a prompt log with no raw
// folder keeps its old copy's place, its length marked unknown (-1): that copy tells nothing of the last read.
func TestLegacyUncopiedRewriteIsReadAgain(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	file := filepath.Join(projects, "acme", "s1.jsonl")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte(h289Rec("u1", "s1", "sesion uno")), 0o644)
	path := filepath.Join(dir, "m.db")
	db := h264DB(t, path)
	h289Import(t, db, projects, "", raw)
	os.WriteFile(file, []byte(h289Rec("u2", "s1", "sesion dos, otra version del archivo")), 0o644)
	h289Import(t, db, filepath.Join(dir, "none"), file, "")
	if n := h289Q(t, db, `select archive_bytes from source_file where path = ?`, file); n != "-1" {
		t.Fatalf("archive_bytes %s after the uncopied rewrite, want -1", n)
	}
	rzExec(t, db, "alter table source_file drop column read_as") // the store as an earlier version left it
	db.Close()
	db = h264DB(t, path)
	h289Import(t, db, projects, "", raw)
	if n := h289Q(t, db, `select count(*) from event where text like 'sesion dos%'`); n != "1" {
		t.Errorf("%s events hold the record the prompt log's read passed, want 1", n)
	}
}

// Publish review trace-c00dc88c80bd-8c4a6342b1e1 P2: a copy recorded with length 0 is of unknown length too
// (copyUnknown), so it tells nothing of the last read either.
func TestLegacyCopyOfUnknownLengthIsReadAgain(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	file := filepath.Join(projects, "acme", "s1.jsonl")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte(h289Rec("u1", "s1", "sesion uno")), 0o644)
	path := filepath.Join(dir, "m.db")
	db := h264DB(t, path)
	h289Import(t, db, projects, "", raw)
	h289Append(t, file, h289Rec("u2", "s1", "sesion dos"))
	h289Import(t, db, filepath.Join(dir, "none"), file, "")
	rzExec(t, db, "update source_file set archive_bytes = 0")    // recorded before its length was kept
	rzExec(t, db, "alter table source_file drop column read_as") // the store as an earlier version left it
	db.Close()
	db = h264DB(t, path)
	h289Import(t, db, projects, "", raw)
	if n := h289Q(t, db, `select count(*) from event where text = 'sesion dos'`); n != "1" {
		t.Errorf("%s events hold the record the prompt log's read passed, want 1", n)
	}
}

// Review a73bfc36718a4283 P2: with -archive . a copy's recorded place is relative (.claude/...), with no folder before
// it; the fill reads it as a place all the same.
func TestLegacyRelativeCopyPlaceIsRead(t *testing.T) {
	for _, name := range []string{"s1.jsonl", "history.jsonl"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
			file := filepath.Join(projects, "acme", name)
			os.MkdirAll(filepath.Dir(file), 0o755)
			os.WriteFile(file, []byte(h289Rec("u1", "s1", "sesion uno")), 0o644)
			path := filepath.Join(dir, "m.db")
			db := h264DB(t, path)
			h289Import(t, db, projects, "", raw)
			h289Append(t, file, h289Rec("u2", "s1", "sesion dos"))
			h289Import(t, db, filepath.Join(dir, "none"), file, raw)
			// as -archive . records it: the raw folder's own path left out
			rzExec(t, db, "update source_file set archived_as = substr(archived_as, length(?) + 2)", raw)
			if p := h289Q(t, db, `select archived_as from source_file where path = ?`, file); !strings.HasPrefix(filepath.ToSlash(p), ".claude/") {
				t.Fatalf("archived_as %q, want a relative .claude place", p)
			}
			rzExec(t, db, "alter table source_file drop column read_as") // the store as an earlier version left it
			db.Close()
			db = h264DB(t, path)
			h289Import(t, db, projects, "", raw)
			if n := h289Q(t, db, `select count(*) from event where text = 'sesion dos'`); n != "1" {
				t.Errorf("%s events hold the record the prompt log's read passed, want 1", n)
			}
		})
	}
}

// Publish review trace-c00dc88c80bd-e5ab0050efc3 P2: a prompt log with broken lines counted was read as a transcript,
// since a prompt log's read counts none: its copy in the prompt logs' place does not tell its last read.
// Review 77b7d3c3f3a7fcf7 P2: with no broken line either, nothing tells; prompt logs are few, so every one from before
// read_as is read again.
func TestLegacyPromptLogWithBrokenLinesIsReadAgain(t *testing.T) {
	for name, broken := range map[string]string{"with a broken line": "{roto\n", "with none": ""} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			raw, projects, none := filepath.Join(dir, "raw"), filepath.Join(dir, "projects"), filepath.Join(dir, "none")
			file := filepath.Join(projects, "acme", "s1.jsonl")
			os.MkdirAll(filepath.Dir(file), 0o755)
			os.MkdirAll(none, 0o755)
			os.WriteFile(file, []byte(h264Line("pedido uno", `D:\Work\acme`, "s9", 1)), 0o644)
			path := filepath.Join(dir, "m.db")
			db := h264DB(t, path)
			h289Import(t, db, none, file, raw)
			h289Append(t, file, broken+h264Line("pedido dos", `D:\Work\acme`, "s9", 2))
			h289Import(t, db, projects, "", "")
			rzExec(t, db, "alter table source_file drop column read_as") // the store as an earlier version left it
			db.Close()
			db = h264DB(t, path)
			h289Import(t, db, none, file, raw)
			if n := h289Q(t, db, `select count(*) from event where text = 'pedido dos'`); n != "1" {
				t.Errorf("%s events hold the prompt appended between the two roles, want 1", n)
			}
		})
	}
}

// Publish review trace-c00dc88c80bd-401735bca123 P2: a transcript row pinned as the default prompt log (default_log)
// was read as a prompt log once: its copy's place does not tell its last read.
func TestLegacyPinnedDefaultLogIsReadAgain(t *testing.T) {
	dir := t.TempDir()
	raw, projects := filepath.Join(dir, "raw"), filepath.Join(dir, "projects")
	file := filepath.Join(projects, "acme", "s1.jsonl")
	os.MkdirAll(filepath.Dir(file), 0o755)
	os.WriteFile(file, []byte(h289Rec("u1", "s1", "sesion uno")), 0o644)
	path := filepath.Join(dir, "m.db")
	db := h264DB(t, path)
	h289Import(t, db, projects, "", raw)
	h289Append(t, file, h289Rec("u2", "s1", "sesion dos"))
	h289Import(t, db, filepath.Join(dir, "none"), file, "")
	rzExec(t, db, "update source_file set default_log = 1 where path = ?", file) // pinned by a read as the default log
	rzExec(t, db, "alter table source_file drop column read_as")                 // the store as an earlier version left it
	db.Close()
	db = h264DB(t, path)
	h289Import(t, db, projects, "", raw)
	if n := h289Q(t, db, `select count(*) from event where text = 'sesion dos'`); n != "1" {
		t.Errorf("%s events hold the record the prompt log's read passed, want 1", n)
	}
}
