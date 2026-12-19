package main

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

const canary = "zz-canary-161"

// pvNum is the canary for a numeric column.
const pvNum = "161161161"

// pvCase stores a malformed value with set, runs the command, and checks it exits as code says (1: any failure) with
// want in its output, and no output carries the value (task 161).
func pvCase(t *testing.T, name string, setup [][]string, set string, code int, want string, cmd ...string) {
	t.Helper()
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	for _, a := range setup {
		tkTrace(t, root, a...)
	}
	mustExec(t, tkStore(t, root), strings.ReplaceAll(set, "CANARY", canary))
	out, errOut, got := rdRun(t, root, cmd...)
	if min(got, 1) != code || !strings.Contains(out+errOut, want) {
		t.Errorf("%s: exit %d, want %d and %q in:\n%s%s", name, got, code, want, out, errOut)
	}
	if strings.Contains(out+errOut, canary) || strings.Contains(out+errOut, pvNum) {
		t.Errorf("%s: a stored value reached the output:\n%s%s", name, out, errOut)
	}
}

func TestStoredValuesStayInTheStore(t *testing.T) {
	story := []string{"task", "add", "-text", "one", "-level", "story"}
	story2 := []string{"task", "add", "-text", "two", "-level", "story"}
	plain := []string{"task", "add", "-text", "one"}
	plain2 := []string{"task", "add", "-text", "two"}
	pvCase(t, "story in progress, points", [][]string{story, story2, {"task", "then", "1", "it works"}, {"task", "points", "1", "3"}, {"task", "then", "2", "it works"}, {"task", "points", "2", "3"}, {"task", "start", "1"}}, `update task set points = 'CANARY' where id = 1`, 1, "task 1 (story, points cannot be read, in progress) is in progress", "task", "start", "2")
	pvCase(t, "parent's level", [][]string{plain, plain2}, `update task set level = 'CANARY' where id = 1`, 1, "task 1: its stored level cannot be read", "task", "under", "2", "1")
	pvCase(t, "own level, under", [][]string{plain}, `update task set level = 'CANARY' where id = 1`, 1, "task 1: its stored level cannot be read", "task", "under", "1", "none")
	pvCase(t, "own level, list", [][]string{plain}, `update task set level = 'CANARY' where id = 1`, 0, "task 1 ((cannot be read))", "task", "list")
	pvCase(t, "kind, points", [][]string{story}, `update task set kind = 'CANARY' where id = 1`, 1, "task 1: its stored kind or points cannot be read", "task", "points", "1", "3")
	pvCase(t, "kind, level", [][]string{story}, `update task set kind = 'CANARY' where id = 1`, 1, "task 1: its stored kind or points cannot be read", "task", "level", "1", "story")
	pvCase(t, "show, parent", [][]string{plain}, `update task set parent_id = 'CANARY' where id = 1`, 0, "under task (cannot be read)", "task", "show", "1")
	pvCase(t, "show, kind", [][]string{story}, `update task set kind = 'CANARY' where id = 1`, 0, "kind (cannot be read)", "task", "show", "1")
	pvCase(t, "show, every", [][]string{plain}, `update task set every = 'CANARY' where id = 1`, 0, "every (cannot be read)", "task", "show", "1")
	pvCase(t, "every, done", [][]string{{"task", "add", "-text", "one", "-at", "2026-12-01T09:00:00Z", "-every", "day"}}, `update task set every = 'CANARY' where id = 1`, 1, "task 1: its stored repeat cannot be read", "task", "done", "1")
	pvCase(t, "every, final", [][]string{{"task", "add", "-text", "one", "-at", "2026-12-01T09:00:00Z", "-every", "day"}}, `update task set every = 'CANARY' where id = 1`, 0, "series ended (was every (cannot be read))", "task", "done", "-final", "1")
	pvCase(t, "every, at none", [][]string{{"task", "add", "-text", "one", "-at", "2026-12-01T09:00:00Z", "-every", "day"}}, `update task set every = 'CANARY' where id = 1`, 1, "repeats every (cannot be read)", "task", "at", "1", "")
	pvCase(t, "child level, done", [][]string{{"task", "add", "-text", "the story", "-level", "story"}, {"task", "add", "-text", "a task", "-under", "1"}}, `update task set level = 'CANARY' where id = 2`, 1, "task 2 ((cannot be read))", "task", "done", "1")
	pvCase(t, "member level, sprint close", [][]string{story, {"task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1"}}, `update task set level = 'CANARY' where id = 1`, 1, "task 1 ((cannot be read))", "task", "sprint", "close")
	pvCase(t, "points, level", [][]string{story}, `update task set points = 161161161 where id = 1`, 1, "task 1: its stored kind or points cannot be read", "task", "level", "1", "story")
	pvCase(t, "dangling parent, show", [][]string{plain}, `update task set parent_id = 161161161 where id = 1`, 0, "under task (cannot be read)", "task", "show", "1")
	pvCase(t, "dangling parent, list", [][]string{plain}, `update task set parent_id = 161161161 where id = 1`, 0, "its parent cannot be read", "task", "list")
	pvCase(t, "kind, sizes", [][]string{story, {"task", "points", "1", "3"}, {"task", "done", "1"}}, `update task set kind = 'CANARY' where id = 1`, 0, "task 1 ((cannot be read), 3 points)", "task", "sizes")
	pvCase(t, "dangling after, list", [][]string{plain, {"task", "add", "-text", "two", "-after", "1"}}, `update task_condition set after_id = 161161161`, 0, "waiting on: cannot be read", "task", "list")
	pvCase(t, "criterion number, done", [][]string{plain, {"task", "then", "1", "it reads well"}}, `update task_condition set n = -161161161`, 1, "task 1: its criteria cannot be read", "task", "done", "1")
	pvCase(t, "need number, list", [][]string{{"task", "add", "-text", "one", "-needs", "the key"}}, `update task_condition set n = -161161161`, 0, "waiting on: cannot be read", "task", "list")
	pvCase(t, "criterion number too high, done", [][]string{plain, {"task", "then", "1", "it reads well"}}, `update task_condition set n = 161161161`, 1, "task 1: its criteria cannot be read", "task", "done", "1")
	pvCase(t, "need number too high, list", [][]string{{"task", "add", "-text", "one", "-needs", "the key"}}, `update task_condition set n = 161161161`, 0, "waiting on: cannot be read", "task", "list")
	pvCase(t, "show, closed how", [][]string{plain, {"task", "done", "1"}}, `update task set closed_how = 'CANARY' where id = 1`, 0, "task 1 ((cannot be read)): one", "task", "show", "1")
	pvCase(t, "criteria, done", [][]string{plain, {"task", "then", "1", "it reads well"}}, `update task_condition set n = 'CANARY'`, 1, "trace: task 1: its criteria cannot be read; nothing changed", "task", "done", "1")
	pvCase(t, "criteria, start", [][]string{plain, {"task", "then", "1", "it reads well"}}, `update task_condition set n = 'CANARY'`, 0, "done when: cannot be read: task 1: its criteria cannot be read", "task", "start", "1")
	pvCase(t, "needs, list", [][]string{{"task", "add", "-text", "one", "-needs", "the key"}}, `update task_condition set n = 'CANARY'`, 0, "waiting on: cannot be read", "task", "list")
}

// shown keeps what TRACE wrote before a scan diagnostic and drops the diagnostic whole, whatever the column type.
func TestShownDropsScanDiagnostics(t *testing.T) {
	db := tkStore(t, tkRoot(t, mutLines(mutUser("u1", 0, "anotá"))))
	var n int64
	var b bool
	for _, c := range []struct {
		q    string
		dest any
	}{{`select '` + canary + `'`, &n}, {`select 7161`, &b}} {
		err := db.QueryRow(c.q).Scan(c.dest)
		if err == nil {
			t.Fatalf("%s scanned", c.q)
		}
		got := shown(fmt.Errorf("task 4: its criteria: %w", err))
		if strings.Contains(got, canary) || strings.Contains(got, "7161") || !strings.HasPrefix(got, "task 4: its criteria: ") {
			t.Errorf("shown: %q", got)
		}
	}
	_ = sql.ErrNoRows
}

// A malformed stored kind can be replaced; a malformed due ends the series with no next one; a malformed close state is
// not shown as open; a parent whose level is gone stops a level change to epic; a criterion that names a scan error is
// shown whole.
func TestMalformedValuesAreRepairable(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one", "-level", "story")
	db := tkStore(t, root)
	mustExec(t, db, `update task set kind = 'zz' where id = 1`)
	if _, errOut, code := rdRun(t, root, "task", "kind", "1", "bug"); code != 0 {
		t.Errorf("a malformed kind cannot be replaced: %s", errOut)
	}
	tkTrace(t, root, "task", "add", "-text", "daily", "-at", "2026-12-01T09:00:00Z", "-every", "day")
	mustExec(t, db, `update task set due = 'not a time' where id = 2`)
	if _, _, code := rdRun(t, root, "task", "done", "2"); code == 0 || mutStr(t, db, `select count(*) from task where text = 'daily'`) != "1" {
		t.Error("a malformed due made a next task")
	}
	tkTrace(t, root, "task", "add", "-text", "three")
	mustExec(t, db, `update task set closed_at = '2026-12-01T00:00:00Z', closed_how = 'open' where id = 3`)
	if out, _, _ := rdRun(t, root, "task", "show", "3"); strings.Contains(out, "(open)") {
		t.Errorf("a closed task shows as open: %s", out)
	}
	tkTrace(t, root, "task", "add", "-text", "four", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "five", "-under", "4")
	mustExec(t, db, `update task set level = '' where id = 4`)
	if _, _, code := rdRun(t, root, "task", "level", "5", "epic"); code == 0 {
		t.Error("an epic under a parent with no level")
	}
	criterion := "document the sql: Scan error on column index 0 message"
	tkTrace(t, root, "task", "add", "-text", "six")
	tkTrace(t, root, "task", "then", "6", criterion)
	tkTrace(t, root, "task", "add", "-text", "seven", "-level", "story")
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "7")
	tkTrace(t, root, "task", "done", "7")
	review := mutStr(t, db, `select review_task from sprint`)
	tkTrace(t, root, "task", "then", review, criterion)
	if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, criterion) {
		t.Errorf("sprint close cut a criterion naming a scan error: %s", errOut)
	}
	tkTrace(t, root, "task", "add", "-text", "eight", "-level", "story")
	tkTrace(t, root, "task", "add", "-text", criterion, "-under", "8")
	if _, errOut, _ := rdRun(t, root, "task", "done", "8"); !strings.Contains(errOut, criterion) || !strings.Contains(errOut, "ask the user about each one") {
		t.Errorf("a refusal quoting a child titled with a scan error was cut: %s", errOut)
	}
	if _, errOut, code := rdRun(t, root, "task", "done", "6"); code == 0 || !strings.Contains(errOut, criterion) || !strings.Contains(errOut, "nothing changed") {
		t.Errorf("a criterion naming a scan error was cut: %s", errOut)
	}
}

// The board's labels and search data carry no stored kind or level that TRACE does not write.
func TestBoardKeepsStoredValues(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one", "-level", "story")
	tkTrace(t, root, "task", "add", "-text", "two")
	db := tkStore(t, root)
	mustExec(t, db, `update task set kind = '`+canary+`' where id = 1`)
	mustExec(t, db, `update task set level = '`+canary+`' where id = 2`)
	d, err := boardRead(db)
	if err != nil {
		t.Fatal(err)
	}
	s := ""
	for _, c := range d.Details {
		s += fmt.Sprintf("%+v\n", *c)
	}
	if strings.Contains(s, canary) || strings.Count(s, "(cannot be read)") < 2 {
		t.Errorf("the board carries a stored value: %s", s)
	}
}

// A condition that cannot be read marks its card as waiting; the board still opens with every other card.
func TestBoardOpensWithAnUnreadableCondition(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "one")
	tkTrace(t, root, "task", "add", "-text", "two", "-after", "1", "-needs", "QA approval")
	db := tkStore(t, root)
	mustExec(t, db, `update task_condition set after_id = 161161161 where after_id is not null`)
	d, err := boardRead(db)
	if err != nil || len(d.Details) != 2 {
		t.Fatalf("board: %v, %d cards", err, len(d.Details))
	}
	seen := map[int64]int{}
	for _, c := range d.Details {
		seen[c.ID]++
		if c.ID == 2 && (len(c.Waits) != 2 || !strings.Contains(strings.Join(c.Waits, "|"), "cannot be read") || !strings.Contains(strings.Join(c.Waits, "|"), "QA approval")) {
			t.Errorf("task 2 waits on %q", c.Waits)
		}
	}
	if seen[1] != 1 || seen[2] != 1 {
		t.Errorf("cards: %v", seen)
	}
	in := []string{}
	for _, col := range d.Columns {
		for _, c := range col.Cards {
			if c.ID == 2 {
				in = append(in, col.Key)
			}
		}
	}
	if len(in) != 1 || in[0] != "waiting" {
		t.Errorf("task 2 is in %v, not once in waiting", in)
	}
	if _, errOut, code := rdRun(t, root, "task", "start", "2"); code != 1 || !strings.Contains(errOut, "cannot be read; nothing changed") {
		t.Errorf("task start went past a condition it cannot read: %d %s", code, errOut)
	}
}
