package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Links between tasks (SPEC T33, Diego #132: "tampoco hay tareas relacionadas"). related is stored in task_link and
// shown on both tasks; blocks is T5's -after added to an open task; duplicates is stored and noted on both, and closing
// the copy is left to the agent after asking the user (A8).

var linkKinds = []string{"related", "blocks", "duplicates"}

// taskLink links open task a to open task b: task link <a> <b> [related|blocks|duplicates].
func taskLink(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 3 || len(args) > 4 {
		return usageError{errors.New("task link needs two task ids and, optionally, related (the default), blocks or duplicates; nothing stored")}
	}
	kind := "related"
	if len(args) == 4 {
		kind = args[3]
	}
	if !slices.Contains(linkKinds, kind) {
		return fmt.Errorf("%q is not a link: related, blocks or duplicates; nothing stored", kind)
	}
	a, errA := strconv.ParseInt(args[1], 10, 64)
	b, errB := strconv.ParseInt(args[2], 10, 64)
	if errA != nil || errB != nil || a == b {
		return errors.New("task link needs two different task ids; nothing stored")
	}
	return checkedTx(db, w, func(w io.Writer) error {
		var open int
		if err := db.QueryRow(`select count(*) from task where id in (?, ?) and closed_at is null`, a, b).Scan(&open); err != nil {
			return err
		}
		if open != 2 {
			return fmt.Errorf("task %d and task %d are not both open tasks; nothing stored", a, b)
		}
		now, session := clockNow().UTC().Format(time.RFC3339), callerSession(db)
		switch kind {
		case "blocks":
			if loop, err := dependsOn(db, a, b); err != nil {
				return err
			} else if loop { // b would wait on a, which already ends up waiting on b
				return fmt.Errorf("task %d already depends on task %d (it waits on it, or closes only after it), so it cannot block it; nothing stored", a, b)
			}
			var started, linked bool // a task in progress cannot start waiting: it would hold its slot unready (Codex review a34704fe)
			if err := db.QueryRow(`select t.started_at is not null, exists (select 1 from task_link where a = ?1 and b = ?2 and kind = 'blocks')
				from task t where t.id = ?2`, a, b).Scan(&started, &linked); err != nil {
				return err
			}
			if started && !linked {
				return fmt.Errorf("task %d is in progress; stop it first (task stop %d), then link it; nothing stored", b, b)
			}
			if _, err := db.Exec(`insert into task_condition(task_id, n, after_id) select ?1, (select coalesce(max(n), 0) + 1 from task_condition where task_id = ?1), ?2
				where not exists (select 1 from task_condition where task_id = ?1 and after_id = ?2 and met_at is null)`, b, a); err != nil {
				return err // linked twice: one condition
			}
			// the link's row is its time, which T34 counts as movement for both
			if _, err := db.Exec(`insert or ignore into task_link(a, b, kind, created_at, session_id) values (?, ?, 'blocks', ?, nullif(?, ''))`, a, b, now, session); err != nil {
				return err
			}
			_, err := fmt.Fprintf(w, "task %d now waits on task %d\n", b, a)
			return err
		case "related":
			if a > b { // one row per pair, whichever way it was given
				a, b = b, a
			}
			if _, err := db.Exec(`insert or ignore into task_link(a, b, kind, created_at, session_id) values (?, ?, 'related', ?, nullif(?, ''))`, a, b, now, session); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "task %d and task %d: related\n", a, b); err != nil {
				return err
			}
			// stored all the same: only a word that an epic is the wrong end (task 199)
			rows, err := db.Query(`select id from task where id in (?, ?) and level = 'epic' order by id`, a, b)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var epic int64
				if err := rows.Scan(&epic); err != nil {
					return err
				}
				fmt.Fprintf(w, "task %d is an epic: it holds its stories already (task under); link the story this is about instead\n", epic)
			}
			return rows.Err()
		}
		if _, err := db.Exec(`insert or ignore into task_link(a, b, kind, created_at, session_id) values (?, ?, 'duplicates', ?, nullif(?, ''))`, a, b, now, session); err != nil {
			return err
		}
		_, err := fmt.Fprintf(w, "task %d duplicates task %d; ask the user, then trace task drop %d\n", a, b, a)
		return err
	})
}

// linksOf is how a task's links read beside it: "related: task 3, task 9", "duplicates task 7", "task 4 duplicates
// it", each part with its open tasks only; "" when it has none.
func linksOf(db *sql.DB, id int64, related string) (string, error) {
	rows, err := db.Query(`select l.kind, case when l.a = ?1 then l.b else l.a end, l.a = ?1 from task_link l
		join task o on o.id = case when l.a = ?1 then l.b else l.a end
		where (l.a = ?1 or l.b = ?1) and o.closed_at is null order by l.kind, 2`, id)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var rel, parts []string
	for rows.Next() {
		var kind string
		var other int64
		var mine bool
		if err := rows.Scan(&kind, &other, &mine); err != nil {
			return "", unread(id, "its links") // never err: it can quote a stored value
		}
		switch {
		case kind == "related":
			rel = append(rel, fmt.Sprintf("task %d", other))
		case kind == "duplicates" && mine:
			parts = append(parts, fmt.Sprintf("duplicates task %d", other))
		case kind == "duplicates":
			parts = append(parts, fmt.Sprintf("task %d duplicates it", other))
		}
	}
	if len(rel) > 0 {
		parts = append([]string{related + strings.Join(rel, ", ")}, parts...)
	}
	return strings.Join(parts, "; "), rows.Err()
}

// linkedIDs is the open tasks related to id, for the board's card.
func linkedIDs(db *sql.DB, id int64) []int64 {
	rows, err := db.Query(`select case when a = ?1 then b else a end from task_link where (a = ?1 or b = ?1) and kind = 'related' order by 1`, id)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var other int64
		if rows.Scan(&other) == nil {
			ids = append(ids, other)
		}
	}
	return ids
}

// dependsOn says whether task from can close only after task to: through its unmet -after conditions (T5) and the open
// tasks under it (T12), followed as far as they go. A new wait or parent that makes to depend on from would close a loop
// that nothing could open (SPEC T33; Codex reviews f21a8812 and 0e3595b3).
func dependsOn(db *sql.DB, from, to int64) (bool, error) {
	var found bool
	err := db.QueryRow(`with recursive d(id) as (select ?1
		union select c.after_id from task_condition c join d on c.task_id = d.id join task a on a.id = c.after_id
			where c.met_at is null and a.closed_at is null -- a closed task holds nothing: its waiter is met by hand (9eaf2b32)
		union select t.id from task t join d on t.parent_id = d.id where t.closed_at is null)
		select exists (select 1 from d where id = ?2)`, from, to).Scan(&found)
	return found, err
}
