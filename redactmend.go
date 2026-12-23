package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Task 207: the text TRACE stored before redact learned a kind is redacted again, once per set of patterns. The set is
// told by its fingerprint, so adding a pattern needs no new migration. The small tables are mended when a store opens;
// the events, a store's bulk (1.1 GB, about 2 minutes to scan), by `trace import` a batch at a time, which the hooks
// run detached; until an event is mended, search leaves it out (searchMended).

// mendVersion changes when what a mend does changes, so a store mended the old way is mended again.
const mendVersion = "4" // 2: an unreadable cached instructions record is emptied; 3: overlapping matches; 4: project roles made again from their paths (task 211)

// patternFingerprint names the current redaction: every pattern, whole and folded, in order.
var patternFingerprint = func() string {
	h := sha256.New()
	fmt.Fprintln(h, mendVersion)
	for _, p := range secretPatterns {
		fmt.Fprintln(h, p.name, p.re.String())
	}
	for _, p := range foldedPatterns {
		fmt.Fprintln(h, "folded", p.name, p.re.String())
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}()

const mendSchema = `
-- Where each redo of redaction stands (task 207): for 'event', the events up to cursor are mended and those above top
-- were written with these patterns; cursor >= top is done. For 'tables', only the fingerprint is used.
create table if not exists mend_state (
  scope text primary key,
  fingerprint text not null,
  cursor integer not null default 0,
  top integer not null default 0
);`

// mendTables redacts the small tables' text again when the patterns changed since their last mend, and folds the
// stored roles; a new store's events are marked as written with the current patterns.
func mendTables(db *sql.DB) error {
	if _, err := db.Exec(mendSchema); err != nil {
		return err
	}
	// Read first: a write takes the lock even when it changes nothing, and a command that only reads must open while
	// another process writes (task 157).
	var fresh bool
	var fp string
	if err := db.QueryRow(`select not exists (select 1 from mend_state where scope = 'event') and not exists (select 1 from event),
		coalesce((select fingerprint from mend_state where scope = 'tables'), '')`).Scan(&fresh, &fp); err != nil {
		return err
	}
	if fresh {
		if _, err := db.Exec(`insert or ignore into mend_state(scope, fingerprint) values ('event', ?)`, patternFingerprint); err != nil {
			return err
		}
	}
	if fp == patternFingerprint {
		return nil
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
	if err := foldRoles(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`insert into mend_state(scope, fingerprint) values ('tables', ?) on conflict(scope) do update set fingerprint = excluded.fingerprint`, patternFingerprint); err != nil {
		return err
	}
	return tx.Commit()
}

// foldRoles makes a project role again without a secret (task 207), in the sessions and in the lessons that copied
// theirs (Codex): from the row's path while whole when the role was made from it, which tells every kind (a password
// too), else by the token kinds it spells folded.
func foldRoles(tx *sql.Tx) error {
	if err := foldRolesOf(tx, "session", "host", ""); err != nil {
		return err
	}
	// A lesson's role is a copy of its session's (lessonCaller): it takes the mended one; a lesson whose session is gone
	// is mended as a session would be (Codex, 211).
	const hasSession = `exists (select 1 from session s where s.id = lesson.session_id and s.role like 'project:%')`
	if _, err := tx.Exec(`update lesson set role = (select s.role from session s where s.id = lesson.session_id)
		where role like 'project:%' and ` + hasSession); err != nil {
		return err
	}
	return foldRolesOf(tx, "lesson", "''", ` and not `+hasSession)
}

func foldRolesOf(tx *sql.Tx, table, host, where string) error {
	rows, err := tx.Query(`select distinct role, coalesce(cwd, ''), ` + host + ` from ` + table + ` where role like 'project:%'` + where)
	if err != nil {
		return err
	}
	type fix struct{ role, cwd, host, to string }
	var fixes []fix
	for rows.Next() {
		var f fix
		if rows.Scan(&f.role, &f.cwd, &f.host) != nil {
			continue
		}
		if f.to = remadeRole(f.role, f.cwd, f.host); f.to != f.role {
			fixes = append(fixes, f)
		}
	}
	rows.Close()
	for _, f := range fixes {
		if _, err := tx.Exec(`update `+table+` set role = ? where role = ? and coalesce(cwd, '') = ? and `+host+` = ?`+where,
			f.to, f.role, f.cwd, f.host); err != nil {
			return err
		}
	}
	return rows.Err()
}

// remadeRole is a stored project role made again without a secret. A configured role's name is kept (a generated role
// spelled the same is told from it by nothing: kept too), and so is the role this TRACE makes from the path. A role an
// earlier release made from its path, spelled exactly as it made it (before task 207, the path folded; v0.3.116, with
// its markers), is made again from it (Codex, 211: a v0.3.116 role can hold part of a key today's patterns cannot tell
// folded, and a whole fold would merge two projects). Any other, such as a configured name since removed, is only
// folded, so it keeps its project.
func remadeRole(role, cwd, host string) string {
	switch {
	case slices.ContainsFunc(cfg.Roles, func(r roleRule) bool { return r.Name == role }):
		return role
	case cwd != "" && role == projectRole(cwd):
		return role
	case cwd != "" && (role == "project:"+folderName(cwd) || role == v0116Role(cwd)):
		return projectRole(cwd)
	}
	return foldRedacted(role)
}


// mendEvents redacts the events stored before the current patterns, batch events per transaction, until all are or
// stop says so after a batch. Each batch and the cursor commit together, so a killed run resumes where it stopped.
func mendEvents(db *sql.DB, batch int, stop func() bool) error {
	var fp string
	var cursor, top int64
	db.QueryRow(`select fingerprint, cursor, top from mend_state where scope = 'event'`).Scan(&fp, &cursor, &top)
	if fp != patternFingerprint {
		cursor = 0
		if err := db.QueryRow(`select coalesce(max(id), 0) from event`).Scan(&top); err != nil {
			return err
		}
		if _, err := db.Exec(`insert into mend_state(scope, fingerprint, cursor, top) values ('event', ?, 0, ?)
			on conflict(scope) do update set fingerprint = excluded.fingerprint, cursor = 0, top = excluded.top`, patternFingerprint, top); err != nil {
			return err
		}
	}
	for cursor < top {
		next, err := mendBatch(db, cursor, top, batch)
		if err != nil {
			return err
		}
		cursor = next
		if stop() {
			return nil
		}
	}
	return nil
}

type mendRow struct {
	id                                     int64
	text, input, kinds, kind, tool, speaker string
}

// mendBatch mends the events after cursor up to top, at most batch of them, and returns the new cursor.
func mendBatch(db *sql.DB, cursor, top int64, batch int) (int64, error) {
	tx, err := db.Begin()
	if err != nil {
		return cursor, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`select id, coalesce(text, ''), coalesce(tool_input, ''), coalesce(redacted, ''), kind, coalesce(tool_name, ''), speaker
		from event where id > ? and id <= ? order by id limit ?`, cursor, top, batch)
	if err != nil {
		return cursor, err
	}
	var changed []mendRow
	last := cursor
	for rows.Next() {
		var r mendRow
		if err := rows.Scan(&r.id, &r.text, &r.input, &r.kinds, &r.kind, &r.tool, &r.speaker); err != nil {
			rows.Close()
			return cursor, err
		}
		last = r.id
		text, k1 := redact(r.text)
		input, k2 := redact(r.input)
		if text != r.text || input != r.input {
			r.text, r.input, r.kinds = text, input, kindsIn(r.kinds+","+k1+","+k2) // every kind removed, old and new (SPEC P2)
			changed = append(changed, r)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return cursor, err
	}
	if len(changed) == 0 && last == cursor {
		last = top // no row left in the range (ids have gaps)
	}
	for _, r := range changed {
		// The text update fires event_au, which takes the old words out of both indexes (SPEC Q).
		if _, err := tx.Exec(`update event set text = nullif(?, ''), tool_input = nullif(?, ''), redacted = nullif(?, '') where id = ?`,
			r.text, r.input, r.kinds, r.id); err != nil {
			return cursor, err
		}
		if err := mendAnchors(tx, r); err != nil {
			return cursor, err
		}
	}
	if _, err := tx.Exec(`update mend_state set cursor = ? where scope = 'event'`, last); err != nil {
		return cursor, err
	}
	return last, tx.Commit()
}

// mendAnchors takes an event's anchors again from its redacted text, as the import does: one taken alone can keep a
// secret only the text around it showed (a quoted password that is a URL; Codex). Only the import writes anchors.
func mendAnchors(tx *sql.Tx, r mendRow) error {
	if _, err := tx.Exec(`delete from anchor where event_id = ?`, r.id); err != nil {
		return err
	}
	return putAnchors(tx, r.id, r.text, r.kind, r.tool, r.speaker)
}

// rolesMended says whether the stored roles were mended with the current patterns. A store opened read-only before
// that (another import holds the lock, or none of this version ran yet) may hold a project role spelling a password
// folded, which only the whole path tells (Codex's review of 207).
func rolesMended(db *sql.DB) bool {
	var fp string
	db.QueryRow(`select fingerprint from mend_state where scope = 'tables'`).Scan(&fp)
	return fp == patternFingerprint
}

// shownRole is role as a read may show it: a project role of a store not yet mended is not.
func shownRole(role string, mended bool) string {
	if !mended && strings.HasPrefix(role, "project:") {
		return unreadWord
	}
	return role
}

// mendFor is how long one `trace import` mends events: a detached one is waited on by nothing, but holds the import
// lock; a manual one mends until done.
func mendFor(trigger string) time.Duration {
	if trigger == "manual" {
		return 24 * time.Hour
	}
	return 20 * time.Second
}

// searchMended is the clause that keeps search to events mended or written with the current patterns, read in the
// search's own statement; and how many it leaves out, for the line that says so. A store without the table (opened
// read-only before any import of this version) leaves out every event.
func searchMended(db *sql.DB) (string, []any, int) {
	var has bool
	db.QueryRow(`select exists (select 1 from sqlite_master where name = 'mend_state')`).Scan(&has)
	if !has {
		var n int
		db.QueryRow(`select count(*) from event`).Scan(&n)
		return " and 0", nil, n
	}
	const clause = ` and (e.id <= coalesce((select case when fingerprint = ? then cursor end from mend_state where scope = 'event'), 0)
		or e.id > coalesce((select case when fingerprint = ? then top end from mend_state where scope = 'event'), (select max(id) from event)))`
	var left int
	db.QueryRow(`select count(*) from event e where not (1`+clause+`)`, patternFingerprint, patternFingerprint).Scan(&left)
	return clause, []any{patternFingerprint, patternFingerprint}, left
}
