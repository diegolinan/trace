package main

import (
	"database/sql"
	"fmt"
	"time"
)

// Stale tasks (SPEC T34, Diego #132: "hay tareas que quedan de por vida"): an open task with no movement for
// staleAfter is marked, never closed.

const staleAfter = 14 * 24 * time.Hour

// staleOf is " stale: no movement for N days" for an open task, not an epic and with no time, whose newest movement
// is staleAfter old or more; "" otherwise. shortcut: task then and task points leave no time, so they do not count as
// movement; record one if agents refine old tasks without noting them.
func staleOf(db *sql.DB, id int64) string {
	var last string
	err := db.QueryRow(`select max(t.created_at, coalesce(t.moved_at, ''), coalesce(t.started_at, ''), coalesce(t.stopped_at, ''),
		coalesce((select max(added_at) from task_note n where n.task_id = t.id), ''),
		coalesce((select max(met_at) from task_condition c where c.task_id = t.id), ''),
		coalesce((select max(created_at) from task_link l where l.a = t.id or l.b = t.id), ''))
		from task t where t.id = ? and t.closed_at is null and t.due is null and t.level != 'epic'`, id).Scan(&last)
	if err != nil {
		return ""
	}
	at, err := time.Parse(time.RFC3339, last)
	if err != nil {
		return ""
	}
	if quiet := clockNow().Sub(at); quiet >= staleAfter {
		return fmt.Sprintf(" stale: no movement for %d days", int(quiet/(24*time.Hour)))
	}
	return ""
}
