package main

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SPEC T30 to T32: a task shown whole, its time changed, and tasks that repeat.

// woken runs a command that may have given a task a time and, when it worked, starts the alarm before printing what the
// command said (SPEC A1): on Unix a write to a closed stdout kills the process (SIGPIPE), so printing first could skip
// the start. A start that fails is said and the task stays stored: the next session start starts the alarm.
func woken(dbPath string, run func(w io.Writer) error) error {
	var out bytes.Buffer
	err := run(&out)
	if err == nil {
		if werr := wakeAlarm(dbPath); werr != nil {
			fmt.Fprintln(os.Stderr, "trace: the task is stored; the alarm did not start, the next session start will start it:", werr)
		}
	}
	os.Stdout.Write(out.Bytes())
	return err
}

// dueZone is a time as a task stores it: its UTC instant, and the offset it was said in (SPEC A10); "" for no time.
func dueZone(due time.Time) (at, zone string) {
	if due.IsZero() {
		return "", ""
	}
	_, off := due.Zone()
	return due.UTC().Format(time.RFC3339), offsetName(off) // UTC, so times compare as text
}

var everyForm = regexp.MustCompile(`^([1-9]\d{0,3})([dh])$`)

// everyStep is -every's interval (SPEC T32): day, week, <n>d or <n>h, n from 1.
func everyStep(s string) (time.Duration, error) {
	switch s {
	case "day":
		return 24 * time.Hour, nil
	case "week":
		return 7 * 24 * time.Hour, nil
	}
	m := everyForm.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("-every %q: give day, week, <n>d or <n>h; nothing stored", s)
	}
	n, _ := strconv.Atoi(m[1])
	unit := time.Hour
	if m[2] == "d" {
		unit = 24 * time.Hour
	}
	return time.Duration(n) * unit, nil
}

// nextOf adds, when task id just closed as done repeats, its next time as a new open task with the old one's words,
// place and ask, its time advanced past now (SPEC T32).
func nextOf(db *sql.DB, id string, w io.Writer) error {
	var due sql.NullString
	var zone, every string
	err := db.QueryRow(`select due, coalesce(zone, ''), every from task where id = ? and every is not null`, id).Scan(&due, &zone, &every)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	step, err := everyStep(every)
	if err != nil {
		return unread(id, "its stored repeat") // never err: it quotes the stored value
	}
	if !due.Valid { // a series whose time is gone (a hand edit) is not ended in silence: the transaction rolls back (task 161)
		return unread(id, "its stored due time")
	}
	next, err := time.Parse(time.RFC3339, due.String)
	if err != nil {
		return unread(id, "its stored due time") // a next one centuries back is worse than none: the transaction rolls back
	}
	next = next.Add(step)
	for now := clockNow(); !next.After(now); { // in steps a Duration holds: from centuries back the product overflows (task 161)
		next = next.Add(min(now.Sub(next)/step+1, math.MaxInt64/step) * step)
	}
	if next.UTC().Year() > 9999 { // RFC 3339 has four-digit years: no reader would parse it
		return fmt.Errorf("task %s: its next time would pass the year 9999", id)
	}
	at := next.UTC().Format(time.RFC3339)
	res, err := db.Exec(`insert into task(text, due, zone, self, asked_event, created_at, added_session, level, parent_id, kind, every, rank)
		select text, ?1, zone, self, asked_event, ?2, added_session, level, parent_id, kind, every, `+rankSQL+` from task where id = ?3`,
		at, clockNow().UTC().Format(time.RFC3339), id)
	if err != nil {
		return err
	}
	added, _ := res.LastInsertId()
	_, err = fmt.Fprintf(w, "task %d added for %s (every %s)\n", added, dueText(at, zone, ""), every)
	return err
}

// endSeries says, when task id just closed by done -final repeats, that no next one was added (SPEC T32).
func endSeries(db *sql.DB, id string, w io.Writer) error {
	var every string
	err := db.QueryRow(`select every from task where id = ? and every is not null`, id).Scan(&every)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "series ended (was every %s); no next task\n", everyShown(every))
	return err
}

// taskShow prints one task whole, one field per line, then every note oldest first (SPEC T30).
func taskShow(db *sql.DB, args []string, w io.Writer) error {
	if len(args) != 2 {
		return usageError{errors.New("task show needs a task id")}
	}
	if _, err := strconv.ParseInt(args[1], 10, 64); err != nil { // SQLite would read 2.0 as task 2 (Codex review b361bc6a)
		return usageError{errors.New("task show needs a whole task id")}
	}
	var text, state, due, zone, level, kind, parent, every string
	err := db.QueryRow(`select text, case when closed_at is null then 'open' || case when started_at is not null then ', in progress' else '' end
		when closed_how = 'drop' then 'dropped' when closed_how = 'done' then 'done' else '(cannot be read)' end, coalesce(due, ''), coalesce(zone, ''), level, coalesce(kind, ''),
		case when parent_id is null then '' when typeof(parent_id) = 'integer' and exists (select 1 from task p where p.id = task.parent_id) then cast(parent_id as text) else '(cannot be read)' end, coalesce(every, '') from task where id = ?`, args[1]).Scan(&text, &state, &due, &zone, &level, &kind, &parent, &every)
	if err == sql.ErrNoRows {
		return fmt.Errorf("task %s: no such task", args[1])
	}
	if err != nil {
		return err
	}
	// a stored enum is shown only as a value TRACE writes; the text and notes are the user's and shown whole (task 161)
	state = known(state, slices.Contains([]string{"open", "open, in progress", "done", "dropped"}, state))
	level, kind = known(level, storedLevel(level)), known(kind, storedKind(kind))
	if every != "" {
		every = everyShown(every)
	}
	if level == "task" {
		level = ""
	}
	lines := []string{fmt.Sprintf("task %s (%s): %s", args[1], state, text)}
	for _, f := range [][2]string{{"due ", dueText(due, zone, "")}, {"level ", level}, {"kind ", kind}, {"under task ", parent}, {"every ", every}} {
		if f[1] != "" {
			lines = append(lines, f[0]+f[1])
		}
	}
	if id, err := strconv.ParseInt(args[1], 10, 64); err == nil { // SPEC T33
		if links, err := linksOf(db, id, "related to "); err != nil {
			return err
		} else if links != "" {
			lines = append(lines, links)
		}
	}
	rows, err := db.Query(`select added_at, text from task_note where task_id = ? order by id`, args[1])
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at, note string
		if rows.Scan(&at, &note) != nil {
			lines = append(lines, "- (a note of it cannot be read)") // never the driver's error: it quotes the value (task 162)
			continue
		}
		when := "(its time cannot be read)"
		if added, err := time.Parse(time.RFC3339, at); err == nil {
			when = added.In(time.Local).Format(atLayout)
		}
		lines = append(lines, "- "+when+" "+note)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, strings.Join(lines, "\n"))
	return err
}

// taskAt gives an open task the time t holds, read as task add reads -at and -zone, or none, and clears its fire so
// the alarm and the prompt hook fire it again (SPEC T31).
func taskAt(db *sql.DB, args []string, t newTask, w io.Writer) error {
	if len(args) != 3 {
		return usageError{errors.New(`task at needs a task id and the time, quoted: task at <id> "<when>" ("" for none); nothing changed`)}
	}
	at, zone := dueZone(t.due)
	var every string
	if err := db.QueryRow(`select coalesce(every, '') from task where id = ?`, args[1]).Scan(&every); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s cannot be read: %v; nothing changed", args[1], err) // a repeating task must not lose its time
	} else if at == "" && every != "" {
		return fmt.Errorf("task %s repeats every %s, so it needs a time; drop it to end the series; nothing changed", args[1], everyShown(every))
	}
	if at == "" { // a loose reminder without its time would be a loose task on a board with epics (T11a; Codex review 5f8ee085)
		var loose bool
		err := db.QueryRow(`select parent_id is null and level != 'epic' from task where id = ? and closed_at is null`, args[1]).Scan(&loose)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("task %s cannot be read: %v; nothing changed", args[1], err) // Codex review 2d17a21e
		}
		if loose {
			if err := needsParent(db, "put it under one first (task under <id> <parent>); nothing changed", args[1]); err != nil {
				return err
			}
		}
	}
	res, err := db.Exec(`update task set due = nullif(?1, ''), zone = nullif(?2, ''), announced_at = null, told_at = null, fire_state = null,
		fire_session = null, fire_reason = null, holds = 0, marker = null where id = ?3 and closed_at is null`, at, zone, args[1])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("task %s is not an open task; nothing changed", args[1])
	}
	if _, err := db.Exec(`delete from task_named where task_id = ?`, args[1]); err != nil {
		return err
	}
	var left int // a delete a trigger ignored would keep the old naming, and the new time would not be said (Codex)
	if err := db.QueryRow(`select count(*) from task_named where task_id = ?`, args[1]).Scan(&left); err != nil || left > 0 {
		return fmt.Errorf("task %s: its old reminders could not be cleared; nothing changed", args[1])
	}
	if at == "" { // T15a: a started reminder story without its time is a story, so it must be refined (Codex review 385d0712)
		var started bool
		if err := db.QueryRow(`select started_at is not null from task where id = ?`, args[1]).Scan(&started); err != nil {
			return err
		}
		if n, _ := strconv.ParseInt(args[1], 10, 64); started {
			if lacks, err := unrefined(db, n); err != nil {
				return err
			} else if lacks != "" {
				return fmt.Errorf("task %s is in progress and would be %s; stop it first (task stop %s); nothing changed", args[1], lacks, args[1])
			}
		}
	}
	if at == "" {
		_, err = fmt.Fprintf(w, "task %s: no time\n", args[1])
		return err
	}
	_, err = fmt.Fprintf(w, "task %s at %s\n", args[1], dueText(at, zone, ""))
	return err
}
