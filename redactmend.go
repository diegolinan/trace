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
const mendVersion = "16" //16: a key after a data option counted across - and _ (task 229), a complete escape glued to a marker outside JSON (task 230), a cookie array with arrays inside (task 231), no ? or # in a database URL's credentials (task 247), a spaced URL and an API key quoted with blanks (task 189); 15: an answer stored before its format was marked made again from its line (task 228); 2: an unreadable cached instructions record is emptied; 3: overlapping matches; 4: project roles made again from their paths (task 211); 5: a cookie header read to its line's end (task 214); 6: a JSON text's escapes spelled out (task 217); 7: a key glued to a one-letter option (task 215); 8: session titles and names (task 210); 9: marked events made again from their lines (task 213); 10: a JSON key keeps its name, its value a marker string (task 216); 11: a JSON string holding escaped quotes read decoded (task 221); 12: a secret's key in escaped quotes in a text that is not JSON (task 222); 13: a JSON string whose quotes are \u0022 read decoded (review 2a2b2911); 14: one with any escape too (reviews 9a371270, 8aa57f6e); a JSON string value taken whole, a run glued through an escape (b49c4181); a quoted key's value with blanks, a tool call's JSON (54a76891, 62fcf564)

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
	fmt.Fprintln(h, "json", plainCookieJSON.String(), quotedOldMarkerJSON.String())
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
	if fp, err := tablesFingerprint(db); err != nil || fp == patternFingerprint {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := redactTables(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`insert into mend_state(scope, fingerprint) values ('tables', ?) on conflict(scope) do update set fingerprint = excluded.fingerprint`, patternFingerprint); err != nil {
		return err
	}
	return tx.Commit()
}

// tablesFingerprint is the fingerprint the small tables were last mended with, "" if never; a new store's events are
// marked as written with the current patterns.
func tablesFingerprint(db *sql.DB) (string, error) {
	if _, err := db.Exec(mendSchema); err != nil {
		return "", err
	}
	// Read first: a write takes the lock even when it changes nothing, and a command that only reads must open while
	// another process writes (task 157).
	var fresh bool
	var fp string
	if err := db.QueryRow(`select not exists (select 1 from mend_state where scope = 'event') and not exists (select 1 from event),
		coalesce((select fingerprint from mend_state where scope = 'tables'), '')`).Scan(&fresh, &fp); err != nil || !fresh {
		return fp, err
	}
	_, err := db.Exec(`insert or ignore into mend_state(scope, fingerprint) values ('event', ?)`, patternFingerprint)
	return fp, err
}

// redactTables redacts the small tables' text and the session names, and folds the stored roles.
func redactTables(tx *sql.Tx) error {
	for _, tc := range [][2]string{{"check_run", "target"}, {"check_run", "output"}, {"loaded_text", "text"},
		{"codex_instructions", "text"}, {"card", "text"},
		{"lesson", "text"}, {"lesson", "evidence"}, {"rule", "quote"}, {"rule", "reading"}, {"task", "text"},
		{"task_condition", "needs"}, {"task_condition", "done_when"}, {"task_note", "text"}, {"sprint", "goal"},
		{"session", "title"}} {
		if err := redactColumn(tx, tc[0], tc[1]); err != nil {
			return err
		}
	}
	if err := redactNames(tx); err != nil {
		return err
	}
	if err := redactInstructionFiles(tx); err != nil {
		return err
	}
	return foldRoles(tx)
}

// redactNames redacts a session's names (task 210). A name is part of its row's key, so a redacted name joins its twin,
// if the session has one, keeping the older date: SQLite's min of two is null when either is, hence the coalesce.
func redactNames(tx *sql.Tx) error {
	rows, err := tx.Query(`select rowid, session_id, name, first_seen from session_name`)
	if err != nil {
		return err
	}
	type name struct {
		id         int64
		sid, to    string
		first_seen sql.NullString
	}
	var fixes []name
	for rows.Next() {
		var n name
		var s string
		if rows.Scan(&n.id, &n.sid, &s, &n.first_seen) != nil {
			continue
		}
		if n.to = redacted(s); n.to != s {
			fixes = append(fixes, n)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, n := range fixes {
		if _, err := tx.Exec(`delete from session_name where rowid = ?`, n.id); err != nil {
			return err
		}
		// the old rowid kept: readers order names of one date by it, so their order stays (ponytail review)
		if _, err := tx.Exec(`insert into session_name(rowid, session_id, name, first_seen) values (?, ?, ?, ?)
			on conflict(session_id, name) do update set first_seen = coalesce(min(first_seen, excluded.first_seen), first_seen, excluded.first_seen)`,
			n.id, n.sid, n.to, n.first_seen); err != nil {
			return err
		}
	}
	return nil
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


// mendEvents redacts the events stored before the current patterns, batch events at a time, until all are or stop
// says so after a batch. Each write commits with the cursor at its last row, so a killed run resumes where it stopped.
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
	ls := newLineSources(db)
	defer ls.close()
	for cursor < top {
		next, err := mendBatch(db, ls, cursor, top, batch, stop)
		if err != nil {
			return err
		}
		cursor = next
		if stop() { // a deadline passed: no pause added to it (publish review of v0.3.122)
			return nil
		}
		if cursor < top {
			time.Sleep(mendGap) // between two batches too: one write each would leave a waiting hook no gap (publish review of v0.3.122)
		}
		if stop() { // after the pause: a deadline passed in it starts no batch (review 367d1d59)
			return nil
		}
	}
	return nil
}

type mendRow struct {
	id                                     int64
	text, input, kinds, kind, tool, speaker string
	uuid, sid, host, path, archive          string // where its line is (task 213)
	offset                                 int64
	was, wasInput                          string // as read: the write takes only a row still so (review 2a2b2911)
	formatted                              bool   // an answer marked with its format, or another event (task 228)
}

// unformatted is an answer stored before its format was marked: made again from its line, it is marked (task 228).
func (r *mendRow) unformatted() bool { return r.kind == "answer" && !r.formatted }

// mendBatch mends the events after cursor up to top, at most batch of them, and returns the new cursor.
// The events are read and redacted outside any write transaction, and the changed ones written in short ones, each
// with the cursor at its last row: a writer holds the store's lock for a moment, never for a batch (task 218: a
// batch of recent events held it 30 s, and rule add, waiting 10 s, failed). stop is asked between two writes: an
// import past its time ends there, at the cursor the last write stored (review 0400a430: the pauses alone can take
// 80 s for 2,000 changed events).
func mendBatch(db *sql.DB, ls *lineSources, cursor, top int64, batch int, stop func() bool) (int64, error) {
	changed, last, err := mendRead(db, ls, cursor, top, batch)
	if err != nil {
		return cursor, err
	}
	if last == cursor {
		last = top // no row left in the range (ids have gaps)
	}
	if len(changed) == 0 {
		return last, mendCursor(db, last) // the batch's one write
	}
	for {
		n, err := mendWriteTo(db, changed, last) // the last one stores last itself
		if err != nil {
			return cursor, err
		}
		cursor = changed[n-1].id // stored by that write
		if changed = changed[n:]; len(changed) == 0 {
			return last, nil
		}
		if stop() { // a deadline passed: no pause added to it (review 2c0e3a93)
			return cursor, nil
		}
		time.Sleep(mendGap) // a writer waiting for the lock gets it between two writes (task 246)
		if stop() {         // after the pause: a deadline passed in it starts no write (review 991cd8e3)
			return cursor, nil
		}
	}
}

// mendRead reads the events after cursor up to top, at most batch of them, and redacts them: the ones the current
// patterns change, and the id of the last read (cursor when none is). A marked event is redacted as its line gives it,
// else with what is glued to its markers joined to them (task 213).
func mendRead(db *sql.DB, ls *lineSources, cursor, top int64, batch int) ([]mendRow, int64, error) {
	read, err := mendRows(db, cursor, top, batch)
	if err != nil || len(read) == 0 {
		return nil, cursor, err
	}
	lines := ls.originals(read)
	var changed []mendRow
	for _, r := range read {
		r.was, r.wasInput = r.text, r.input
		text, input := r.text, r.input
		if e, ok := lines[r.id]; ok {
			text, input = e.text, e.toolInput
		} else if r.marked() {
			text, input = swallowGlued(text), swallowGlued(input)
		}
		_, fromLine := lines[r.id]
		plain := !fromLine // no line: its text was made from the input by an older version, marked or not (review 4b9ae99d)
		text, k1 := redact(text)
		input, k2 := redact(input)
		if plain && r.kind == "tool_call" && r.tool != "" && strings.HasPrefix(text, r.tool+" ") && input != "" {
			text = redacted(r.tool + " " + clip(input, 4000)) // with no line, made again from the input it now redacts, as an import makes it: an older version read it less (reviews 54a76891, 4b9ae99d)
		}
		marks := fromLine && r.unformatted()
		if text != r.text || input != r.input || marks {
			r.text, r.input, r.kinds = text, input, kindsIn(r.kinds+","+k1+","+k2) // every kind removed, old and new (SPEC P2)
			r.formatted = r.formatted || marks
			changed = append(changed, r)
		}
	}
	return changed, read[len(read)-1].id, nil
}

// mendRows reads the events after cursor up to top, at most batch of them, with where their lines are.
func mendRows(db *sql.DB, cursor, top int64, batch int) ([]mendRow, error) {
	rows, err := db.Query(`select e.id, coalesce(e.text, ''), coalesce(e.tool_input, ''), coalesce(e.redacted, ''), e.kind, coalesce(e.tool_name, ''), e.speaker,
		coalesce(e.uuid, ''), e.session_id, coalesce(s.host, ''), coalesce(f.path, ''), coalesce(f.archived_as, ''), coalesce(e.byte_offset, -1),
		e.kind != 'answer' or e.answer_format is not null
		from event e left join session s on s.id = e.session_id left join source_file f on f.id = e.file_id
		where e.id > ? and e.id <= ? order by e.id limit ?`, cursor, top, batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var read []mendRow
	for rows.Next() {
		var r mendRow
		if err := rows.Scan(&r.id, &r.text, &r.input, &r.kinds, &r.kind, &r.tool, &r.speaker,
			&r.uuid, &r.sid, &r.host, &r.path, &r.archive, &r.offset, &r.formatted); err != nil {
			return nil, err
		}
		read = append(read, r)
	}
	return read, rows.Err()
}

// mendGap is the pause between two of a background job's writes: longer than a waiting writer's poll (5 ms, the hooks'
// busy handler), so back-to-back writes never keep it out for its whole second (task 246: with pieces, a batch's
// writes took long enough that a hook's write failed). 40 ms: a 5 ms sleep on Windows lasts up to a 15.6 ms clock tick,
// and with 10 ms a hook's write still failed on GitHub's Windows runner (v0.3.121 CI).
const mendGap = 40 * time.Millisecond

// writeSlice is how long a background job keeps adding rows to one write transaction (the mend, the pieces' build):
// with its last row (some 20 ms with three indexes) and its commit (40-85 ms, FTS merges), it held the lock 70-105 ms
// here, against 113-138 ms at 100 ms (v0.3.121 CI: a hook's write failed).
var writeSlice = 20 * time.Millisecond // a variable so a test of batching does not depend on the machine's speed

// longestWrite is the longest a background job's write transaction took, from its start to its commit, a wait for
// another writer's lock included (review 8b608ee1): TestMendLetsOthersWrite reports it, so a slow machine shows about
// what a waiting hook met.
var longestWrite time.Duration

// wrote notes how long a write transaction begun at start took.
func wrote(start time.Time) { longestWrite = max(longestWrite, time.Since(start)) }

// mendWrite writes the changed rows in one transaction, taking no more after writeSlice, the cursor at the last written,
// and says how many it wrote.
func mendWrite(db *sql.DB, changed []mendRow) (int, error) { return mendWriteTo(db, changed, 0) }

// mendWriteTo is mendWrite with end, when not 0, as the cursor once every row is written: a batch's last write stores
// the batch's end, so no lone cursor write follows it without a pause (publish review of v0.3.122).
func mendWriteTo(db *sql.DB, changed []mendRow, end int64) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	start, n := time.Now(), 0
	defer wrote(start)
	for n < len(changed) && (n == 0 || time.Since(start) < writeSlice) {
		r := changed[n]
		// The text update fires event_au, which takes the old words out of both indexes (SPEC Q).
		// Only the row as it was read: an id a concurrent import reused (no AUTOINCREMENT) holds another event.
		res, err := tx.Exec(`update event set text = nullif(?, ''), tool_input = nullif(?, ''), redacted = nullif(?, ''),
			answer_format = case when kind = 'answer' and ? then 1 else answer_format end
			where id = ? and session_id = ? and coalesce(text, '') = ? and coalesce(tool_input, '') = ?`,
			r.text, r.input, r.kinds, r.formatted, r.id, r.sid, r.was, r.wasInput)
		if err != nil {
			return 0, err
		}
		if k, _ := res.RowsAffected(); k == 1 { // an event deleted since it was read has no anchors to take
			if err := mendAnchors(tx, r); err != nil {
				return 0, err
			}
		}
		n++
	}
	at := changed[n-1].id
	if n == len(changed) && end != 0 {
		at = end
	}
	if _, err := tx.Exec(`update mend_state set cursor = ? where scope = 'event'`, at); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// mendCursor stores the cursor after a batch.
func mendCursor(db *sql.DB, cursor int64) error {
	_, err := db.Exec(`update mend_state set cursor = ? where scope = 'event'`, cursor)
	return err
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

// mendedColumn is a column that is 1 for an event mended or written with the current patterns (searchMended's
// clause), with its arguments.
func mendedColumn(db *sql.DB) (string, []any) {
	clause, args := mendedClause(db)
	return `(1` + clause + `)`, args
}

// shownText is an event's text as a read shows it: one not yet mended with what is glued to its markers joined to
// them (task 213).
func shownText(text string, mended bool) string {
	if !mended {
		text = swallowGlued(text)
	}
	return redacted(text)
}

// searchMended is the clause that keeps search to events mended or written with the current patterns, read in the
// search's own statement; and how many it leaves out, for the line that says so. A store without the table (opened
// read-only before any import of this version) leaves out every event.
func searchMended(db *sql.DB) (string, []any, int) {
	clause, args := mendedClause(db)
	var left int
	db.QueryRow(`select count(*) from event e where not (1`+clause+`)`, args...).Scan(&left)
	return clause, args, left
}

// mendedClause is searchMended's clause alone, without the count a window or show has no use for.
func mendedClause(db *sql.DB) (string, []any) {
	var has bool
	db.QueryRow(`select exists (select 1 from sqlite_master where name = 'mend_state')`).Scan(&has)
	if !has {
		return " and 0", nil
	}
	const clause = ` and (e.id <= coalesce((select case when fingerprint = ? then cursor end from mend_state where scope = 'event'), 0)
		or e.id > coalesce((select case when fingerprint = ? then top end from mend_state where scope = 'event'), (select max(id) from event)))`
	return clause, []any{patternFingerprint, patternFingerprint}
}
