package main

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"time"
)

// SPEC T35: trace doctor reports what TRACE did not write, never repairs it (task 204).

// doctorTime is a time column and how a row of it is named: by ids only, a reference shown only as an integer.
type doctorTime struct{ table, column, where string }

// whole is a reference column as an integer, or "?" when it is none: its stored value is never shown.
func whole(c string) string {
	return `case when typeof(` + c + `) = 'integer' then ` + c + ` else '?' end`
}

var doctorTimes = func() []doctorTime {
	var out []doctorTime
	for _, c := range []string{"due", "closed_at", "started_at", "stopped_at", "moved_at", "announced_at", "told_at", "created_at"} {
		out = append(out, doctorTime{"task", c, `'task ' || id`})
	}
	return append(out,
		doctorTime{"task_condition", "met_at", `'task ' || ` + whole("task_id") + ` || ', condition ' || case when typeof(task_id) = 'integer' and typeof(n) = 'integer'
			then n else '? (row ' || rowid || ')' end`}, // two unreadable keys stay apart (Codex)
		doctorTime{"task_note", "added_at", `'task ' || ` + whole("task_id") + ` || ', note ' || id`},
		doctorTime{"task_link", "created_at", `'link ' || ` + whole("a") + ` || '-' || ` + whole("b") + ` || ' (row ' || rowid || ')'`}) // two kinds can join one pair (Codex)
}()

// written is whether a stored time is one TRACE writes: text, RFC 3339, in UTC to the second (dueZone).
func written(isText bool, v string) bool {
	t, err := time.Parse(time.RFC3339, v)
	return isText && err == nil && t.UTC().Format(time.RFC3339) == v
}

// doctor writes one line per finding and a count; a read that fails is an error, never a finding.
func doctor(db *sql.DB, w io.Writer) (int, error) {
	found := 0
	tx, err := db.Begin() // one snapshot: a value moved between columns meanwhile is not missed by both reads (Codex)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for _, d := range doctorTimes {
		rows, err := tx.Query(`select ` + d.where + `, typeof(` + d.column + `) = 'text', cast(` + d.column + ` as text) from ` + d.table +
			` where ` + d.column + ` is not null order by rowid`)
		if err != nil {
			return found, fmt.Errorf("%s.%s cannot be read: %w", d.table, d.column, err)
		}
		for rows.Next() {
			var at, v string
			var isText bool
			if err := rows.Scan(&at, &isText, &v); err != nil {
				rows.Close()
				return found, fmt.Errorf("%s.%s cannot be read: %w", d.table, d.column, err)
			}
			if !written(isText, v) {
				found++
				if _, err := fmt.Fprintf(w, "%s: %s is not a time TRACE writes\n", at, d.column); err != nil {
					rows.Close() // a report cut short is no report: never exit 3 on findings not printed (Codex)
					return found, err
				}
			}
		}
		if err := rows.Close(); err != nil {
			return found, err
		}
		if err := rows.Err(); err != nil {
			return found, fmt.Errorf("%s.%s cannot be read: %w", d.table, d.column, err)
		}
	}
	queries := []string{`select 'task ' || id || ': its id is negative, so commands read it as a flag' from task where id < 0 order by id`}
	var linked bool // doctor never migrates: a store without review_of is told so, its other checks kept (Codex)
	if err := tx.QueryRow(`select count(*) from pragma_table_xinfo('task') where name = 'review_of' collate nocase`).Scan(&linked); err != nil { // as SQLite names columns
		return found, err
	}
	if linked { // a sprint and its review name each other (task 205): a link broken from either side, in any sprint
		queries = append(queries,
			`select 'sprint ' || s.id || ': its review is not its own' from sprint s `+reviewJoin+` where r.id is null order by s.id`,
			`select 'task ' || t.id || case when exists (select 1 from sprint s where s.id = t.review_of and typeof(t.review_of) = 'integer')
					then ': it is the review of sprint ' || t.review_of || ', which names another' else ': it is the review of no sprint there is' end from task t
				where t.review_of is not null and not exists (select 1 from sprint s where s.id = t.review_of and typeof(t.review_of) = 'integer' and s.review_task = t.id and typeof(s.review_task) = 'integer')
				order by t.id`)
	} else if _, err := fmt.Fprintln(w, "Sprint ownership not checked: this store has no review_of column. Run a TRACE task command, then rerun doctor."); err != nil {
		return found, err
	}
	for _, q := range queries {
		n, err := doctorLines(tx, q, w)
		found += n
		if err != nil {
			return found, err
		}
	}
	if found == 0 {
		_, err = fmt.Fprintln(w, "no findings")
	} else {
		_, err = fmt.Fprintf(w, "%d findings; nothing changed: repair them by hand\n", found)
	}
	return found, err
}

// doctorLines writes each line a finding query returns and counts them.
func doctorLines(tx *sql.Tx, query string, w io.Writer) (int, error) {
	rows, err := tx.Query(query)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return n, err
		}
		n++
		if _, err := fmt.Fprintln(w, line); err != nil {
			return n, err
		}
	}
	return n, rows.Err()
}

// cmdDoctor runs doctor on the store read-only: exit 0 with no findings, 3 with some, 1 when it cannot read.
func cmdDoctor(o opts) error {
	db, err := openReadOnly(o.dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	found, err := doctor(db, os.Stdout)
	if err == nil && found > 0 {
		return exitCodeError{3, fmt.Errorf("the store has %d findings", found)}
	}
	return err
}
