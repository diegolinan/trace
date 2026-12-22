package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"
)

// kinds are a story's kinds; story is the default, stored as none (SPEC T14, kindSQL).
var kinds = map[string]bool{"story": true, "bug": true, "chore": true, "spike": true, "impediment": true}

// kindSQL stores a kind given as ?: story, the default, as none.
const kindSQL = "nullif(nullif(?, ''), 'story')"

// fibonacci are the points a story can carry (SPEC T15).
var fibonacci = map[int]bool{1: true, 2: true, 3: true, 5: true, 8: true, 13: true}

// sized says why a task at level cannot have kind ("" for none) and points (0 for none), or nil when it can: only a
// story has a kind or points, and a spike or an impediment has no points (SPEC T14, T15).
func sized(level, kind string, points int) error {
	switch {
	case kind != "" && !kinds[kind]:
		return fmt.Errorf("%q is not a kind: story, bug, chore, spike or impediment", kind)
	case kind != "" && level != "story":
		return errors.New("only a story has a kind")
	case points == 0:
		return nil
	}
	return pointed(level, kind, points)
}

// pointed says why a task at level with kind cannot carry points, not 0, or nil when it can (SPEC T15).
func pointed(level, kind string, points int) error {
	switch {
	case !fibonacci[points]:
		return fmt.Errorf("%d is not a point: 1, 2, 3, 5, 8 or 13", points)
	case level != "story":
		return errors.New("only a story carries points")
	case kind == "spike":
		return errors.New("a spike has no points: bound it by its time (-at)")
	case kind == "impediment":
		return errors.New("an impediment has no points")
	}
	return nil
}

// readPoints reads -points or task points' number: "" is none, and a word is not a point.
func readPoints(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n == 0 {
		return n, fmt.Errorf("%s is not a point: 1, 2, 3, 5, 8 or 13", s)
	}
	return n, nil
}

// openSize is an open task's level, kind ("" for story or none) and points (0 for none, -1 for points stored not as a
// number, which keptSize refuses and task points replaces: task 161).
func openSize(db *sql.DB, id string) (level, kind string, points int, err error) {
	err = db.QueryRow(`select level, coalesce(kind, ''), case when points is null then 0 when typeof(points) = 'integer' then points else -1 end from task where id = ? and closed_at is null`, id).Scan(&level, &kind, &points)
	if err != nil {
		err = fmt.Errorf("task %s is not an open task", id)
	}
	return level, kind, points, err
}

// taskKind changes an open story's kind (SPEC T14).
func taskKind(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 3 {
		return usageError{errors.New("task kind needs a task id and a kind")}
	}
	return resize(db, args[1], w, func(level, _ string, points int) (string, any, string, error) {
		if err := keptSize(args[1], "", points); err != nil {
			return "", nil, "", err
		}
		return "kind = " + kindSQL, args[2], args[2], sized(level, args[2], points)
	})
}

// taskPoints changes an open story's points (SPEC T15).
func taskPoints(db *sql.DB, args []string, w io.Writer) error {
	if len(args) < 3 {
		return usageError{errors.New("task points needs a task id and points")}
	}
	return resize(db, args[1], w, func(level, kind string, _ int) (string, any, string, error) {
		s := args[2]
		if s == "none" { // PowerShell 5.1 drops an empty argument, so "" cannot always be typed
			s = ""
		}
		n, err := readPoints(s)
		if err == nil {
			err = keptSize(args[1], kind, 0)
		}
		if err == nil {
			err = sized(level, kind, n)
		}
		if n == 0 { // cleared: no points, stored as task add stores none, so task sizes leaves it out
			return "points = ?", nil, "no points", err
		}
		return "points = ?", n, pointsText(n), err
	})
}

// resize sets one size column of an open task as change says (set, "<column> = <expression of ?>", with value), unless
// change refuses, and prints what it said, in one write transaction, so the level it checks does not change meanwhile.
func resize(db *sql.DB, id string, w io.Writer, change func(level, kind string, points int) (set string, value any, said string, err error)) error {
	return checkedTx(db, w, func(w io.Writer) error { return setSize(db, id, w, change) })
}

func setSize(db *sql.DB, id string, w io.Writer, change func(level, kind string, points int) (set string, value any, said string, err error)) error {
	level, kind, points, err := openSize(db, id)
	if err != nil {
		return fmt.Errorf("%v; nothing changed", err)
	}
	set, value, said, err := change(level, kind, points)
	if err != nil {
		return fmt.Errorf("%v; nothing changed", err)
	}
	if _, err := db.Exec(`update task set `+set+` where id = ?`, value, id); err != nil {
		return err
	}
	// T15a: a story in progress stays refined; a kind that needs points, or points cleared, would leave it not refined
	// (Codex review ecd4a84e); the write transaction rolls the change back
	var started bool
	if err := db.QueryRow(`select started_at is not null from task where id = ?`, id).Scan(&started); err != nil {
		return err
	}
	if n, _ := strconv.ParseInt(id, 10, 64); started {
		if lacks, err := unrefined(db, n); err != nil {
			return err
		} else if lacks != "" {
			return fmt.Errorf("task %s is in progress and would be %s; stop it first (task stop %s); nothing changed", id, lacks, id)
		}
	}
	fmt.Fprintf(w, "task %s: %s\n", id, said)
	return nil
}

// pointsText is "1 point" or "<n> points".
func pointsText(n int) string {
	if n == 1 {
		return "1 point"
	}
	return fmt.Sprintf("%d points", n)
}

// taskSizes prints the last 20 stories closed as done with points, for the agent to estimate against (SPEC T15).
func taskSizes(db *sql.DB, w io.Writer) error {
	rows, err := db.Query(`select id, points, coalesce(kind, 'story'), text, coalesce(started_at, created_at), closed_at,
		case when started_at is null then 'added' else 'started' end from task
		where level = 'story' and closed_how = 'done' and closed_at is not null and points in (1, 2, 3, 5, 8, 13) order by cast(closed_at as text) desc, id desc`) // a blob sorts above every text
	if err != nil {
		return err
	}
	defer rows.Close()
	var lines []string
	for len(lines) < 20 && rows.Next() { // 20 it can read: malformed rows do not use them up
		var id int64
		var points int
		var kind, text, created, closed, from string
		if rows.Scan(&id, &points, &kind, &text, &created, &closed, &from) != nil {
			continue // a row it cannot read is no size to estimate against (task 161)
		}
		c, err1 := time.Parse(time.RFC3339, created)
		d, err2 := time.Parse(time.RFC3339, closed)
		if err1 != nil || err2 != nil || d.Before(c) || d.Sub(c) == time.Duration(math.MaxInt64) {
			continue // a time it cannot read, or a span a Duration cannot hold, would show ~292 years (task 161)
		}
		lines = append(lines, fmt.Sprintf("- task %d (%s, %s): %q, %s from %s to done", id, known(kind, storedKind(kind)), pointsText(points), clip(text, 300), d.Sub(c).Round(time.Minute), from))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(lines) == 0 {
		lines = []string{"No story closed as done with points yet."}
	}
	_, err = fmt.Fprintln(w, strings.Join(lines, "\n"))
	return err
}
