package main

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// startWork puts a ready task in progress with when and the session, keeping an earlier start; outside the open sprint
// a story is refused while another story outside it is in progress (SPEC T16, T18).
func startWork(db *sql.DB, id int64, level string) error {
	if level == "story" {
		if err := storyInProgress(db, id); err != nil {
			return err
		}
	}
	_, err := db.Exec(`update task set started_session = case when started_at is null then nullif(?2, '') else started_session end,
		started_at = coalesce(started_at, ?1) where id = ?3`, clockNow().UTC().Format(time.RFC3339), callerSession(db), id)
	return err
}

// startOpen rereads an open task's level and starts it, inside task start's write transaction, so a task level to story
// meanwhile cannot slip past the one story in progress (SPEC T9, T16).
func startOpen(db *sql.DB, id int64) error {
	level, err := openLevel(db, fmt.Sprint(id))
	if err != nil {
		return fmt.Errorf("%v; nothing changed", err)
	}
	return startWork(db, id, level)
}

// storyInProgress refuses putting story id in progress while another story outside the open sprint is, naming it
// (SPEC T16, T18).
func storyInProgress(db *sql.DB, id any) error {
	var other int64
	var g taskTag
	err := db.QueryRow(`select t.id, `+tagSQL+` from task t left join task p on p.id = t.parent_id
		where t.level = 'story' and t.closed_at is null and t.started_at is not null and t.id != ?1 and `+outsideSprintSQL("t.sprint_id")+`
		and `+outsideSprintSQL("(select sprint_id from task where id = ?1)")+` limit 1`, id).Scan(append([]any{&other}, g.dest()...)...)
	if err == nil {
		return fmt.Errorf("%s is in progress: finish it, stop it (task stop %d) or ask the user first; nothing changed", tagged(other, g.String()), other)
	}
	if err != sql.ErrNoRows {
		return errors.New("a story in progress cannot be read; nothing changed") // never err: it can quote a stored value; no proof of none, so it rolls back
	}
	return nil
}
