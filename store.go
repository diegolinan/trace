package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
	"github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

// Layer 0 only: what happened, verbatim. Derived records (decisions, rejections, vectors) arrive with the code
// that uses them.
const schema = `
create table if not exists source_file (
  id integer primary key,
  host text not null,
  path text not null unique,
  size integer,
  mtime text,
  read_to_byte integer not null default 0,
  archived_as text,
  last_error text
);
create table if not exists kept_result (
  archive text not null,
  path text not null,
  size integer not null,
  primary key (archive, path)
);
create table if not exists ingest_run (
  id integer primary key,
  started_at text not null,
  ended_at text,
  trigger text,
  files_seen integer,
  events_added integer,
  error text
);
create table if not exists session (
  id text primary key,
  host text not null,
  role text not null,
  parent_id text,
  agent_type text,
  cwd text,
  branch_first text,
  branch_last text,
  version_first text,
  model text,
  title text,
  started_at text,
  ended_at text,
  active_secs integer,
  compactions integer not null default 0,
  excluded text
);
-- Every name a session was given, keyed by its id: sessions get renamed, so the id is who and a name is a label.
create table if not exists session_name (
  session_id text not null,
  name text not null,
  first_seen text,
  primary key (session_id, name)
);
create table if not exists loaded_text (
  sha text primary key,
  first_seen text,
  text text
);
create table if not exists event (
  id integer primary key,
  uuid text unique,
  session_id text not null references session(id),
  seq integer not null,
  ts text not null,
  speaker text not null,
  kind text not null,
  text text,
  tool_name text,
  tool_input text,
  tool_use_id text,
  is_error integer,
  exit_code integer,
  branch text,
  compaction_no integer,
  loaded_sha text,
  file_id integer references source_file(id),
  byte_offset integer,
  redacted text
);
create index if not exists event_session on event(session_id, seq);
create index if not exists event_ts on event(ts);
drop index if exists event_tooluse;
create index if not exists event_call on event(tool_use_id, session_id, seq);
create table if not exists unmapped (
  signature text primary key,
  count integer not null,
  last_seen text
);
create table if not exists anchor (
  event_id integer not null references event(id),
  type text not null,
  value text not null,
  verified integer
);
create index if not exists anchor_value on anchor(type, value);
-- Re-injection (reinject.go): each card text once, and each decision to inject or to restart the count.
create table if not exists card (
  sha text primary key,
  first_seen text,
  text text
);
create table if not exists injection (
  id integer primary key,
  session_id text not null,
  ts text not null,
  ctx_tokens integer not null,
  reason text not null,
  card_sha text,
  chars integer
);
create index if not exists injection_session on injection(session_id, id);
-- The instructions a Codex rollout last recorded, and how far it has been read (codexSources): rollouts only grow.
create table if not exists codex_instructions (
  rollout text primary key,
  offset integer not null,
  text text not null
);
-- The instruction files a Claude Code transcript last recorded as loaded, as JSON, and how far it has been read
-- (claudeSources): transcripts only grow.
create table if not exists claude_instructions (
  transcript text primary key,
  offset integer not null,
  files text not null
);
-- Every run of a configured check (checks.go): passes too, so the failure rate has its denominator.
create table if not exists check_run (
  id integer primary key,
  ts text not null,
  session_id text,
  name text not null,
  tool text,
  target text,
  ok integer not null,
  output text
);
-- The user's tasks (SPEC T): asked_event and closed_event are the typed messages that asked for and closed each one.
-- No foreign key: an event can be removed (mendZstKeys) and its task must stay.
create table if not exists task (
  id integer primary key,
  text text not null,
  due text,
  asked_event integer,
  created_at text not null,
  closed_at text,
  closed_how text,
  closed_event integer,
  announced_at text
);
-- The sessions the prompt hook named each fired, untold task in, so it names it once per session (SPEC A7).
-- The local days stopped tasks were brought up on, one row each, taken by the day's first session (SPEC T34a).
create table if not exists raise_day (
  day text primary key
);
create table if not exists task_named (
  task_id integer not null,
  session_id text not null,
  primary key (task_id, session_id)
);
-- Two tasks linked as related (a < b) or as a duplicate (a duplicates b), by an agent (SPEC T33).
create table if not exists task_link (
  a integer not null,
  b integer not null,
  kind text not null,
  created_at text not null,
  session_id text,
  primary key (a, b, kind)
);
-- A task's conditions of ready (SPEC T5, T6): another task (after_id) or words (needs), numbered per task; met_event is the
-- typed message the user met it with (task met), none when its task was closed as done.
create table if not exists task_condition (
  task_id integer not null,
  n integer not null,
  after_id integer,
  needs text,
  met_at text,
  met_session text,
  met_event integer,
  primary key (task_id, n)
);
-- What came out of a task or where its state lives, as an agent noted it (SPEC T25): every note kept, the newest shown.
create table if not exists task_note (
  id integer primary key,
  task_id integer not null,
  text text not null,
  session_id text,
  added_at text not null
);
create index if not exists task_note_task on task_note(task_id, id);
-- A rule or decision of the user, recorded by the agent (SPEC D): the message that set it, the quote shown from it,
-- and, once out of force, when and what replaced it (none: dropped).
create table if not exists rule (
  id integer primary key,
  event_id integer not null,
  quote text not null,
  decision integer not null default 0,
  session_id text,
  added_at text not null,
  out_at text,
  out_session text,
  replaced_by integer
);
-- A lesson an agent learned by testing (SPEC L): its text and the evidence quoted from the tool result (event_id) that
-- showed it, both redacted and clipped; a machine lesson or one of the folder cwd and role; once out of force, as rule.
create table if not exists lesson (
  id integer primary key,
  text text not null,
  evidence text not null,
  event_id integer not null,
  machine integer not null default 0,
  cwd text not null,
  role text,
  session_id text not null,
  about text,
  added_at text not null,
  out_at text,
  out_session text,
  replaced_by integer
);
-- Each hook call that wrote to the agent: how many characters, for the context TRACE takes (SPEC K2).
create table if not exists hook_out (
  ts text not null,
  session_id text not null,
  event text not null,
  chars integer not null
);
-- The newest typed message the net at a prompt last asked about, per session (SPEC D6).
create table if not exists rule_ask (
  session_id text primary key,
  at text not null
);
-- A rule or lesson shown before a tool call, with the context size then, per session and subagent (SPEC D11).
create table if not exists about_shown (
  session_id text not null,
  agent_id text not null,
  kind text not null,
  item_id integer not null,
  ctx_tokens integer not null,
  primary key (session_id, agent_id, kind, item_id)
);
-- A sprint (SPEC T18): a set of stories the user gave one date, its goal in the user's words, and the task that is its
-- review, due at its end. At most one is open.
create table if not exists sprint (
  id integer primary key,
  goal text not null,
  review_task integer,
  opened_at text not null,
  opened_session text,
  closed_at text,
  closed_session text
);
create virtual table if not exists event_fts using fts5(text, content='event', content_rowid='id', tokenize='unicode61 remove_diacritics 2');
create virtual table if not exists event_tri using fts5(text, content='event', content_rowid='id', tokenize='trigram');
create trigger if not exists event_ai after insert on event begin
  insert into event_fts(rowid, text) values (new.id, new.text);
  insert into event_tri(rowid, text) values (new.id, new.text);
end;
-- A changed or deleted text must leave both indexes too, or old words stay searchable (cass #537); forget needs it.
create trigger if not exists event_ad after delete on event begin
  insert into event_fts(event_fts, rowid, text) values ('delete', old.id, old.text);
  insert into event_tri(event_tri, rowid, text) values ('delete', old.id, old.text);
end;
create trigger if not exists event_au after update of text on event begin
  insert into event_fts(event_fts, rowid, text) values ('delete', old.id, old.text);
  insert into event_tri(event_tri, rowid, text) values ('delete', old.id, old.text);
  insert into event_fts(rowid, text) values (new.id, new.text);
  insert into event_tri(rowid, text) values (new.id, new.text);
end;
`

func openDB(path string) (*sql.DB, error) { return openWaiting(path, 10000, nil) }

// openHookDB is openDB for the hooks that run while the agent works: all its writes together wait at most a second for
// another process's lock and then go without, so a prompt's hook never waits out the host's 10 s limit (SPEC A11a).
func openHookDB(path string) (*sql.DB, error) {
	var waited time.Duration // time spent waiting for the lock, not since opening: a slow check still logs its run
	// the handler replaces busy_timeout once the connection is open (the driver runs the URI pragmas first)
	return openWaiting(path, 1000, func(c *sqlite3.Conn) error {
		return c.BusyHandler(func(ctx context.Context, _ int) bool {
			if ctx.Err() != nil || waited >= time.Second || ctx.Value(noWait{}) != nil {
				return false
			}
			start := time.Now()
			time.Sleep(5 * time.Millisecond)
			waited += time.Since(start)
			return true
		})
	})
}

// noWait marks a statement's context so that it never waits for another process's lock (a check's first log, C3).
type noWait struct{}

func openWaiting(path string, busyMs int, setup func(*sqlite3.Conn) error) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	// busy_timeout first: pragmas run in order, and journal_mode needs the lock that parallel hooks hold.
	db, err := driver.Open(fileURI(path)+fmt.Sprintf("?_pragma=busy_timeout(%d)", busyMs)+"&_pragma=journal_mode(wal)&_pragma=synchronous(normal)&_pragma=foreign_keys(on)&_pragma=journal_size_limit(4194304)",
		func(c *sqlite3.Conn) error {
			if err := fts5.Register(c); err != nil || setup == nil {
				return err
			}
			return setup(c)
		})
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer connection (mnemos; ncruces #404 on Windows pools)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// migrate brings a store of any age to the current schema: the tables, the columns added after the first import,
// and the one-time mends.
// copyFileName is a recorded copy's file name, in SQL: what follows its last separator, / or, on Windows, \ (the rtrim
// idiom: rtrim strips the name's characters, which leaves the folder to replace away); off Windows a \ is part of a
// name (review f96d26ca595ccb69). Indexed as source_file_copy for ownersQuery; a store opened on the other system
// finds the index made there unused, and its lookups scan.
var copyFileName = func() string {
	p := `archived_as`
	if runtime.GOOS == "windows" {
		p = `replace(archived_as, '\', '/')`
	}
	return `replace(` + p + `, rtrim(` + p + `, replace(` + p + `, '/', '')), '')`
}()

func migrate(db *sql.DB) error {
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	if _, err := db.Exec("create index if not exists source_file_copy on source_file(" + copyFileName + ")"); err != nil {
		return err
	}
	if _, err := db.Exec("create index if not exists source_file_copy_folded on source_file(lower(" + copyFileName + "))"); err != nil {
		return err
	}
	if err := addColumns(db); err != nil {
		return err
	}
	if err := startPieces(db); err != nil { // SPEC Q8
		return err
	}
	if err := mendZstKeys(db); err != nil {
		return err
	}
	if err := mendRedaction(db); err != nil {
		return err
	}
	if err := mendWorkerPrompts(db); err != nil {
		return err
	}
	// Sessions the prompt log stored before their transcript kept host prompt-log, so no start block, list or
	// -session found them (SPEC I21): any event read from a Claude Code transcript says whose it is.
	// Read first: an update takes the write lock even when it changes nothing, and a command that only reads must open
	// while another process writes (task 157).
	const promptLogged = `host = 'prompt-log'
		and exists (select 1 from event e join source_file f on f.id = e.file_id where e.session_id = session.id and ` + transcriptEvent + `)`
	var stale bool
	if err := db.QueryRow(`select exists (select 1 from session where ` + promptLogged + `)`).Scan(&stale); err != nil {
		return err
	}
	if stale {
		if _, err := db.Exec(`update session set host = 'claude-code' where ` + promptLogged); err != nil {
			return err
		}
	}
	// The other way (task 290, review 33beb83a17e46265): a session made Claude Code's only by prompts read from a file
	// once a transcript holds no transcript event; as Claude Code's, readHistory skipped its later prompts. The uuid
	// range uses the unique index, so a store with no such prompts reads nothing more.
	const promptOnly = `host = 'claude-code' and id in (select session_id from event where uuid >= 'hist:' and uuid < 'hist;')
		and not exists (select 1 from event e where e.session_id = session.id and coalesce(e.uuid, '') not like 'hist:%')`
	if err := db.QueryRow(`select exists (select 1 from session where ` + promptOnly + `)`).Scan(&stale); err != nil {
		return err
	}
	if stale {
		// every prompt log is read again from its start, so the prompts skipped meanwhile come in, from any log; the stored
		// ones keep their keys (reviews eb921b2c2e434726, 62fec43907a369ec). A role no import has (replay) parses from
		// byte 0 as a role change does, the offset and hash kept for the rewrite check; one transaction, so no import
		// reads a log again while the session is still Claude Code's (review 6731a2e90f009d94).
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`update source_file set read_as = 'replay' where coalesce(read_as, host) = 'prompt-log'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`update session set host = 'prompt-log' where ` + promptOnly); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if err := mendNewSecretKinds(db); err != nil {
		return err
	}
	if err := mendTables(db); err != nil {
		return err
	}
	if err := mendOldAfterConditions(db); err != nil {
		return err
	}
	return mendPathSpellings(db)
}

// mendPathSpellings runs once per store (user_version 6 to 7): a file stored under another spelling of its path
// (C:/x/./h.jsonl for C:\x\h.jsonl) before imports cleaned it (task 258). A lone row takes the clean path and goes on
// from its offset and its copy. Beside a clean twin it stays, unread; the twin's copy, which the other spelling may
// have started over shorter than recorded, gets an unknown length (-1, SPEC I7a): the next import that copies sets it
// aside whole and starts a new one, however many imports without copies come first (review 0cc5abbdb2c0d254).
// Relative paths too, as imports clean them (review 3810f6e7ebf2f735); not
// a path from / that is not absolute here: a Unix store read on Windows keeps its paths.
func mendPathSpellings(db *sql.DB) error {
	var v int
	if err := db.QueryRow("pragma user_version").Scan(&v); err != nil || v >= 7 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query("select id, path from source_file")
	if err != nil {
		return err
	}
	odd := map[int64]string{}
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			rows.Close()
			return err
		}
		if (filepath.IsAbs(p) || !strings.HasPrefix(p, "/")) && cleanPath(p) != p {
			odd[id] = cleanPath(p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for id, clean := range odd {
		res, err := tx.Exec("update source_file set archive_bytes = -1 where path = ?", clean)
		if err != nil {
			return err
		}
		mend := "update source_file set path = ? where id = ?" // alone: it becomes the clean row
		if n, _ := res.RowsAffected(); n > 0 {
			mend = "update source_file set skipped = 'another spelling of ' || ?, last_error = null where id = ?"
		}
		if _, err := tx.Exec(mend, clean, id); err != nil {
			return err
		}
	}
	// A restore before this read the prompt log's set-aside copies as transcripts, to their end and finding nothing:
	// they become prompt logs, read again by the next restore (R1; review 31607c9d6c36bf34).
	// Only .claude/history.jsonl.replaced-<time>[-n].gz: a transcript named myhistory.jsonl... stays (review 01d27666b80272ce).
	rows, err = tx.Query(`select id, path from source_file where host = 'claude-code' and path like '%history.jsonl.replaced-%'`)
	if err != nil {
		return err
	}
	var asides []int64
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			rows.Close()
			return err
		}
		// the whole rest of the name, as promptLogs reads it (review 1b1a1536e5d74b79)
		// a Windows path (C:\ or \\) split at either separator, so a Windows store opened elsewhere first is mended too
		// (review trace-189c48083f8f-d84c75ffaf0a); any other at the system's own, where \ can be in a name (review
		// b5dbc465f3911d05); a Unix path (from a single /) only at /, on any system (review 87bc30a111665284)
		windows := len(p) > 2 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') || strings.HasPrefix(p, `\\`) || // C:/x\y too (review a0e2a5441b58f0a0)
			!strings.Contains(p, "/") && strings.Contains(p, `\`) // a relative Windows path (review ca52f22f0394f577)
		unix := strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//")
		parts := strings.FieldsFunc(p, func(r rune) bool {
			return r == '/' || windows && r == '\\' || !unix && r == filepath.Separator
		})
		if n := len(parts); n >= 2 && isAside(parts[n-1], "history.jsonl.replaced-") && parts[n-2] == ".claude" {
			asides = append(asides, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range asides {
		if _, err := tx.Exec(`update source_file set host = 'prompt-log', tail_sha = 'read as a transcript (task 258)' where id = ?`, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec("pragma user_version = 7"); err != nil {
		return err
	}
	return tx.Commit()
}

// mendOldAfterConditions runs once per store (user_version 5 to 6): an -after condition whose task an older build closed
// as done without meeting it (a sprint review) is met at that close (SPEC T5).
func mendOldAfterConditions(db *sql.DB) error {
	var v int
	if err := db.QueryRow("pragma user_version").Scan(&v); err != nil || v >= 6 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`update task_condition set met_at = (select closed_at from task where id = task_condition.after_id)
		where met_at is null and after_id in (select id from task where closed_how = 'done')`); err != nil {
		return err
	}
	if _, err := tx.Exec("pragma user_version = 6"); err != nil {
		return err
	}
	return tx.Commit()
}

// mendNewSecretKinds runs once per new set of patterns (user_version 3 to 4: the kinds added on 2026-12-09; 4 to 5:
// cookies and whole key values, 2026-12-16): they are removed from the text stored outside events before (SPEC P1).
// shortcut: events stored before keep these kinds; scanning every event of a 1.1 GB store at open took about 2 minutes,
// a hook's whole time, and found none (2026-12-09). Mend events in the background import if one is ever found.
func mendNewSecretKinds(db *sql.DB) error {
	var v int
	if err := db.QueryRow("pragma user_version").Scan(&v); err != nil || v >= 5 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, tc := range [][2]string{{"check_run", "target"}, {"check_run", "output"}, {"loaded_text", "text"},
		{"codex_instructions", "text"}, {"card", "text"},
		{"lesson", "text"}, {"lesson", "evidence"}, {"rule", "quote"}, {"rule", "reading"}, {"task", "text"},
		{"task_condition", "needs"}, {"task_condition", "done_when"}, {"task_note", "text"}, {"sprint", "goal"}} {
		if err := redactColumn(tx, tc[0], tc[1]); err != nil {
			return err
		}
	}
	if err := redactInstructionFiles(tx); err != nil {
		return err
	}
	if _, err := tx.Exec("pragma user_version = 5"); err != nil {
		return err
	}
	return tx.Commit()
}

// mendWorkerPrompts runs once per store (user_version 2 to 3): what a program wrote in a session it started was
// stored as the user's before SPEC I9. MCP-started sessions of that time are not known as such and stay as they are.
func mendWorkerPrompts(db *sql.DB) error {
	var v int
	if err := db.QueryRow("pragma user_version").Scan(&v); err != nil || v >= 3 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`update event set speaker = 'program' where speaker = 'user'
		and session_id in (select id from session where host = 'claude-code' and role = 'worker')`); err != nil {
		return err
	}
	if _, err := tx.Exec("pragma user_version = 3"); err != nil {
		return err
	}
	return tx.Commit()
}

// markNotTypedByUser stores as the program's what the user's sessions hold from the periods config.json says
// someone else typed in the user's terminal (SPEC I10). It runs on every import, so a period added later applies.
func markNotTypedByUser(db *sql.DB) error {
	for _, p := range cfg.NotTypedByUser {
		if _, err := db.Exec(`update event set speaker = 'program' where speaker = 'user' and (session_id = ?
			or substr(ts, 1, 10) between ? and ? and session_id in (select id from session where role <> 'subagent'))`,
			p.Session, p.From, p.To); err != nil {
			return err
		}
	}
	return nil
}

// promptLogCopy says a row's raw copy is in a prompt log's place (archivePath): .claude/prompt-logs/<16 hex digits>.gz,
// as the name ends, not anywhere in the raw folder's own path (publish review trace-c00dc88c80bd-a010c700049c). A copy
// ending in .claude/history.jsonl.gz is the canonical prompt log's or a transcript of that name, at any depth (reviews
// 1504701671ee3b88, 79d9d8b40f3d0194): it tells neither role (ambiguousCopy).
// A leading / lets a relative place (-archive .) match as well (review a73bfc36718a4283).
const promptLogCopy = `(lower('/' || replace(archived_as, '\', '/')) glob '*/.claude/` + promptLogsDir + `/` + hex16 + `.gz')`

const ambiguousCopy = `('/' || replace(archived_as, '\', '/') like '%/.claude/history.jsonl.gz')`

// hex16 is a glob for 16 lower-case hex digits, a prompt log's copy name (archivePath).
const hex16 = `[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f]`

// addColumns adds the columns added after the first import; "duplicate column" means the store already has them.
// A column's fill runs once, when the column is added: the rows from before it get their value then.
func addColumns(db *sql.DB) error {
	for _, c := range []struct {
		alter string
		fill  func(*sql.DB) error
	}{
		{"alter table source_file add column tail_sha text", nil},                        // hash of the bytes just before read_to_byte
		{"alter table source_file add column bad_lines integer not null default 0", nil}, // lines no JSON parse could recover
		// Raw copy length at the last commit; for copies made before the column, their current size.
		{"alter table source_file add column archive_bytes integer not null default 0", backfillArchiveBytes},
		{"alter table source_file add column skipped text", nil}, // why a file is never read (a Codex thread outside scope)
		// 1 on the default prompt log that holds raw/.claude/history.jsonl.gz: no other log takes the place (task 289)
		{"alter table source_file add column default_log integer not null default 0", nil},
		// the role the file was last read as (claude-code or prompt-log); host stays whose its events are (task 290).
		// A file from before it that holds events of the role it was not first stored as, whose raw copy is in the other
		// role's place, or that has no copy to tell (none, or one whose length is unknown: a later read did not reach it),
		// may have been read last as that role: it is read once more, from its start (publish reviews
		// trace-c00dc88c80bd-15942ce15c09, trace-c00dc88c80bd-f704c96a761b, trace-c00dc88c80bd-b80bf07e3609,
		// trace-c00dc88c80bd-8c4a6342b1e1: 0 with a copy recorded is unknown too, as copyUnknown; reviews 670b0977cdf01779,
		// 1504701671ee3b88, 79d9d8b40f3d0194: a copy ending in .claude/history.jsonl.gz is either role's).
		{"alter table source_file add column read_as text", fillWith(`update source_file set read_as = 'replay' where
			host in ('claude-code', 'prompt-log') and (archived_as is null or archive_bytes <= 0 or ` + ambiguousCopy + `)
			or host = 'claude-code' and (id in (select file_id from event where uuid >= 'hist:' and uuid < 'hist;') or ` + promptLogCopy + `
				or default_log = 1) -- pinned by a read as the default prompt log (publish review trace-c00dc88c80bd-401735bca123)
			or host = 'prompt-log'`)}, // prompt logs are few: each is read once more, whatever its signals say (advise trace-290j)
		// The alarm's columns (SPEC A), all at once, so the store's shape is settled before the parts that use them.
		{"alter table task add column added_session text", nil}, // the session that ran task add (A5)
		{"alter table task add column fire_state text", nil},    // announced_at's claim: delivering, then delivered or failed (A2)
		{"alter table task add column fire_session text", nil},  // the session the fire targeted (A2, A5)
		{"alter table task add column fire_reason text", nil},   // why a fire failed (A2, A7)
		// When the user was told (A8); tasks T4 announced before the alarm existed count as told (A2).
		{"alter table task add column told_at text", fillWith("update task set told_at = announced_at where announced_at is not null")},
		{"alter table task add column holds integer not null default 0", nil},               // turns the stop hook held for this task (A8)
		{"alter table task add column marker text", nil},                                    // trace-alarm:<id>:<nonce> of the fire's message (A4, A9)
		{"alter table task add column zone text", nil},                                      // the UTC offset the time was said in (A10)
		{"alter table task add column self integer not null default 0", nil},                // added with -self: no message asked for it (T1)
		{"alter table task_condition add column done_when text", nil},                       // a criterion of done, in words (T8)
		{"alter table task add column level text not null default 'task'", nil},             // epic, story, task or subtask (T10)
		{"alter table task add column parent_id integer", nil},                              // the open task one level up (T11)
		{"alter table task add column moved_at text", nil},                                  // the last move or level change (T11)
		{"alter table task add column moved_session text", nil},                             // the session that ran it (T11)
		{"alter table task add column kind text", nil},                                      // a story's kind; none is story (T14)
		{"alter table task add column points integer", nil},                                 // a story's points, 1 to 13 (T15)
		{"alter table task add column started_at text", nil},                                // in progress since (T16)
		{"alter table task add column started_session text", nil},                           // the session that started it (T16)
		{"alter table task add column stopped_at text", nil},                                // back to to do, the last time (T16)
		{"alter table task add column stopped_session text", nil},                           // the session that stopped it (T16)
		{"alter table task add column rank integer", fillWith("update task set rank = id")}, // the order among siblings (T17); before it, oldest first
		{"alter table task add column sprint_id integer", nil}, // the sprint a story is in (T18)
		{"alter table task add column every text", nil},   // the interval a repeating task comes back at: day, week, <n>d, <n>h (T32)
		{"alter table task add column raised_at text", nil}, // last brought up to the user as stopped (T34a); no movement
		{"alter table rule add column reading text", nil}, // the agent's reading of a short answer (D1b)
		{"alter table rule add column about text", nil},   // the files or commands a record is about, a regexp (D11)
		// An answer's format: 1, a field's further lines indented (task 219); null, stored before the mark, its question
		// not told from its answer until a mend makes it again from its line (task 228).
		{"alter table event add column answer_format integer", nil},
		// The sprint a review belongs to (T18, task 205), filled for sprints from before it by legacyLinks.
		{"alter table task add column review_of integer", fillWith(`with ` + legacyLinks + ` update task set review_of = (select sprint from linked where review = task.id)`)},
		// 1: a source path stored before task 262, as it was spelled, not yet given the name the system gives its file
		// (nameStoredSpellings); a row stored since has that name already.
		{"alter table source_file add column spelled integer not null default 0", fillWith(`update source_file set spelled = 1`)},
	} {
		if err := addColumn(db, c.alter, c.fill); err != nil {
			return err
		}
	}
	return nil
}

// addColumn adds one column and runs its fill as one transaction, so a fill that fails (a busy store, SPEC A11a)
// leaves no column added and empty for the next opening to skip. A plain begin takes no write lock while the column
// exists, so opening a current store still writes nothing (task 157). openDB's single connection runs the fill in it.
func addColumn(db *sql.DB, alter string, fill func(*sql.DB) error) error {
	if _, err := db.Exec("begin"); err != nil {
		return err
	}
	if _, err := db.Exec(alter); err != nil {
		db.Exec("rollback")
		if strings.Contains(err.Error(), "duplicate column") { // the column is there: nothing to add or fill
			return nil
		}
		return err
	}
	var err error
	if fill != nil {
		err = fill(db)
	}
	if err == nil {
		_, err = db.Exec("commit")
	}
	if err != nil {
		db.Exec("rollback")
	}
	return err
}

// fillWith is a migration fill that runs one statement.
func fillWith(statement string) func(*sql.DB) error {
	return func(db *sql.DB) error {
		_, err := db.Exec(statement)
		return err
	}
}

// mendRedaction runs once per store (user_version 1 to 2): text stored outside events before it went through redact
// is redacted now (SPEC P1). Each table is read whole first, then written, so no write runs under an open read.
func mendRedaction(db *sql.DB) error {
	var v int
	if err := db.QueryRow("pragma user_version").Scan(&v); err != nil || v >= 2 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, tc := range [][2]string{{"check_run", "target"}, {"check_run", "output"}, {"loaded_text", "text"},
		{"codex_instructions", "text"}, {"card", "text"}} {
		if err := redactColumn(tx, tc[0], tc[1]); err != nil {
			return err
		}
	}
	if err := redactInstructionFiles(tx); err != nil {
		return err
	}
	if _, err := tx.Exec("pragma user_version = 2"); err != nil {
		return err
	}
	return tx.Commit()
}

// redactInstructionFiles redacts each cached instruction file's content as claudeInstructions does when it stores
// them: decoded, so no pattern can run past a JSON string's end and break the record.
func redactInstructionFiles(tx *sql.Tx) error {
	rows, err := tx.Query("select rowid, files from claude_instructions")
	if err != nil {
		return err
	}
	fixed := map[int64]string{}
	for rows.Next() {
		var id int64
		var s string
		var files []loadedFile
		if rows.Scan(&id, &s) != nil {
			continue
		}
		if json.Unmarshal([]byte(s), &files) != nil { // read as none already (lastRecord's caller), so it is stored as
			if s != "[]" { // none: its escaped text could hide a secret from redact, and failing the open would stop
				fixed[id] = "[]" // every command (207)
			}
			continue
		}
		for i := range files {
			files[i].Content = redacted(files[i].Content)
		}
		if b, _ := json.Marshal(files); string(b) != s {
			fixed[id] = string(b)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil { // a read cut short is no mend: roll back, retry at the next open (207)
		return err
	}
	for id, s := range fixed {
		if _, err := tx.Exec("update claude_instructions set files = ? where rowid = ?", s, id); err != nil {
			return err
		}
	}
	return nil
}

// redactColumn redacts every text in one column of one table: all of it read first, then the changed ones written.
func redactColumn(tx *sql.Tx, table, column string) error {
	rows, err := tx.Query("select rowid, " + column + " from " + table + " where " + column + " is not null")
	if err != nil {
		return err
	}
	fixed := map[int64]string{}
	for rows.Next() {
		var id int64
		var s string
		if rows.Scan(&id, &s) != nil {
			continue // a value that is not text holds no text to redact
		}
		if r := redacted(s); r != s {
			fixed[id] = r
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil { // a read cut short is no mend: roll back, retry at the next open (207)
		return err
	}
	for id, s := range fixed {
		if _, err := tx.Exec("update "+table+" set "+column+" = ? where rowid = ?", s, id); err != nil {
			return err
		}
	}
	return nil
}

// mendZstKeys runs once per store (user_version 0 to 1). Codex rows without an ordinal used to be keyed by the
// compressed file's name too, so one row could be stored twice. Each copy whose plain-keyed twin exists is removed
// with its tags; the rest take the plain-name key (SPEC I3).
func mendZstKeys(db *sql.DB) error {
	var v int
	if err := db.QueryRow("pragma user_version").Scan(&v); err != nil || v >= 1 {
		return err
	}
	const zst = "uuid like 'codex:%:@%.jsonl.zst:%'"
	const twin = "exists (select 1 from event p where p.uuid = replace(event.uuid, '.jsonl.zst:', '.jsonl:'))"
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		"delete from anchor where event_id in (select id from event where " + zst + " and " + twin + ")",
		"delete from event where " + zst + " and " + twin,
		"update event set uuid = replace(uuid, '.jsonl.zst:', '.jsonl:') where " + zst,
		"pragma user_version = 1",
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func backfillArchiveBytes(db *sql.DB) error {
	rows, err := db.Query("select id, archived_as from source_file where archived_as is not null")
	if err != nil {
		return err
	}
	sizes := map[int64]int64{}
	for rows.Next() {
		var id int64
		var p string
		if err := rows.Scan(&id, &p); err != nil {
			rows.Close()
			return err
		}
		st, err := os.Stat(p)
		switch {
		case err == nil:
			sizes[id] = st.Size()
		case !os.IsNotExist(err): // unreadable now: fill later, never a 0 an import would truncate the archive to
			rows.Close()
			return err
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for id, n := range sizes {
		if _, err := db.Exec("update source_file set archive_bytes = ? where id = ?", n, id); err != nil {
			return err
		}
	}
	return nil
}

// openReadOnly is for search and stats: no schema, no migration, never a writer (claude-mem #3233, engram #1967).
func openReadOnly(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	return driver.Open(fileURI(path)+"?mode=ro&_pragma=busy_timeout(3000)",
		func(c *sqlite3.Conn) error { return fts5.Register(c) })
}

// openOtherStore opens another store read-only, as it is (SPEC I8b, task 277): one not there errors and nothing is
// made; one missing a table, a column or a one-time mend this TRACE has is refused, never brought up to date.
// SQLite's own -wal and -shm may appear beside it (sqlite.org/wal.html#read_only_databases); never immutable=1, which
// skips locking on a store a live process may write (advise trace-277).
func openOtherStore(path string) (*sql.DB, error) {
	db, err := openReadOnly(path)
	if err != nil {
		return nil, err
	}
	if err := schemaAsCurrent(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s is not a store this TRACE reads as it is (%v): an older TRACE's, or not a TRACE store; open it with the TRACE that made it, or import it with -archive to bring it up to date; nothing done", path, err)
	}
	return db, nil
}

// schemaAsCurrent says what db lacks of the schema a new store has now: a table, a column, or the one-time mends
// (user_version). More is fine: a newer TRACE's.
func schemaAsCurrent(db *sql.DB) error {
	fresh, err := driver.Open("file::memory:", func(c *sqlite3.Conn) error { return fts5.Register(c) })
	if err != nil {
		return err
	}
	defer fresh.Close()
	fresh.SetMaxOpenConns(1) // one in-memory database, not one per connection
	if err := migrate(fresh); err != nil {
		return err
	}
	want, err := columnsOf(fresh)
	if err != nil {
		return err
	}
	have, err := columnsOf(db)
	if err != nil {
		return err
	}
	for table, cols := range want {
		for col := range cols {
			if _, ok := have[table]; !ok {
				return fmt.Errorf("no table %s", table)
			}
			if !have[table][col] {
				return fmt.Errorf("no column %s.%s", table, col)
			}
		}
	}
	var v, w int
	if err := fresh.QueryRow("pragma user_version").Scan(&w); err != nil {
		return err
	}
	if err := db.QueryRow("pragma user_version").Scan(&v); err != nil {
		return err
	}
	if v < w {
		return fmt.Errorf("version %d, not %d", v, w)
	}
	return nil
}

// columnsOf is every table of db with its columns' names.
func columnsOf(db *sql.DB) (map[string]map[string]bool, error) {
	rows, err := db.Query("select name from sqlite_master where type = 'table'")
	if err != nil {
		return nil, err
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		tables = append(tables, n)
	}
	rows.Close() // before the next queries: one connection
	if err := rows.Err(); err != nil {
		return nil, err
	}
	m := map[string]map[string]bool{}
	for _, t := range tables {
		cols, err := db.Query("select name from pragma_table_info(?)", t)
		if err != nil {
			return nil, err
		}
		m[t] = map[string]bool{}
		for cols.Next() {
			var c string
			if err := cols.Scan(&c); err != nil {
				cols.Close()
				return nil, err
			}
			m[t][c] = true
		}
		cols.Close()
	}
	return m, nil
}

// openBrief opens an existing store for one short write, waiting at most a second for its lock and migrating nothing:
// the stop hook must never hold up the host's turn (SPEC A8).
func openBrief(path string) (*sql.DB, error) {
	return driver.Open(fileURI(path) + "?mode=rw&_pragma=busy_timeout(1000)")
}

// fileURI is path as a SQLite file: URI, with %, ? and # escaped, so a folder named with them is that folder and not
// the part before them read as parameters (Codex review 146b2ca9).
func fileURI(path string) string {
	return "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(filepath.ToSlash(path))
}

// checkedTx is writeTx for a command that checks then writes (SPEC T8): a failed write of what it printed is no error,
// as it was before these commands ran in one transaction, since the change is stored.
func checkedTx(db *sql.DB, w io.Writer, fn func(w io.Writer) error) error {
	var out bytes.Buffer
	err := writeTx(db, &out, fn)
	w.Write(out.Bytes())
	return err
}

// writeTx runs fn's writes as one transaction on the store's single connection, and shows what fn printed only after
// the commit: a write that fails half way stores nothing and announces nothing (Codex review 2026-12-13, TRACE 2-3).
func writeTx(db *sql.DB, w io.Writer, fn func(w io.Writer) error) (err error) {
	if _, err = db.Exec("begin immediate"); err != nil {
		return err
	}
	var out bytes.Buffer
	if err = fn(&out); err != nil {
		db.Exec("rollback")
		return err
	}
	if _, err = db.Exec("commit"); err != nil {
		db.Exec("rollback")
		return err
	}
	_, err = w.Write(out.Bytes())
	return err
}
