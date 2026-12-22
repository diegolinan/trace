package main

import (
	"strings"
	"testing"
)

// A review_task edited to a self reminder with the review's very words closes neither the sprint nor that task: the
// review names its sprint, and that is what owns it, not the text (task 205, residual of 162).
func TestSprintCloseRefusesATwinReview(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	tkTrace(t, root, "task", "add", "-text", "review the sprint: goal", "-self")
	db := tkStore(t, root)
	mustExec(t, db, `update sprint set review_task = (select max(id) from task)`)
	if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, "its review cannot be read; nothing changed") {
		t.Errorf("exit %d, %q", code, errOut)
	}
	if got := mutStr(t, db, `select (select closed_at is null from sprint) || (select count(*) from task where closed_at is not null)`); got != "10" {
		t.Errorf("sprint open and no task closed, got %s", got)
	}
	if out, _, code := rdRun(t, root, "doctor"); code != 3 || !strings.Contains(out, "sprint 1: its review is not its own") || !strings.Contains(out, "task 5: it is the review of sprint 1, which names another") {
		t.Errorf("doctor: exit %d\n%s", code, out)
	}
	mustExec(t, db, `update task set review_of = 999 where id = 6`)
	if out, _, _ := rdRun(t, root, "doctor"); !strings.Contains(out, "task 6: it is the review of no sprint there is") || strings.Contains(out, "999") {
		t.Errorf("a review of no sprint:\n%s", out)
	}
}

// The start block and the board read a store before a writer migrates it: one with no review_of still shows its
// sprint and its end, by 162's check (Codex).
func TestSprintShownOnAStoreWithoutReviewOf(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "add", "-text", "review the sprint: goal", "-self", "-at", "2027-03-01T10:00:00Z") // a twin, for below
	db := tkStore(t, root)
	mustExec(t, db, `alter table task drop column review_of`) // no trace command after this: it would migrate
	mustExec(t, db, `update task set text = 'unrelated' where id = 6`)
	var b strings.Builder
	sprintSection(db, &b)
	if !strings.Contains(b.String(), `"goal", until`) || strings.Contains(b.String(), "cannot be read") {
		t.Errorf("start block:\n%s", b.String())
	}
	if d, err := boardRead(db); err != nil || d.SprintGoal != "goal" || strings.Contains(d.SprintDue, "cannot be read") {
		t.Errorf("board: %v %+v", err, d)
	}
	// a redirect to a self twin due elsewhere lends neither its time, as the migration would not link it (Codex)
	mustExec(t, db, `update task set text = 'review the sprint: goal' where id = 6`)
	mustExec(t, db, `update sprint set review_task = 6`)
	b.Reset()
	sprintSection(db, &b)
	if !strings.Contains(b.String(), "(its review cannot be read)") || strings.Contains(b.String(), "2027") {
		t.Errorf("start block, redirected:\n%s", b.String())
	}
	if d, err := boardRead(db); err != nil || d.SprintDue != "(its review cannot be read)" {
		t.Errorf("board, redirected: %v %+v", err, d)
	}
}

// A review_of column edited to TEXT stores the link as '1', which close refuses: opening refuses too and stores
// nothing, so no sprint is left that cannot close (Codex release review).
func TestSprintOpenRefusesALinkItCannotReadBack(t *testing.T) {
	root := spRoot(t)
	db := tkStore(t, root)
	mustExec(t, db, `alter table task drop column review_of`)
	mustExec(t, db, `alter table task add column review_of text`)
	if _, errOut, code := rdRun(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1"); code == 0 || !strings.Contains(errOut, "nothing stored") {
		t.Errorf("exit %d, %q", code, errOut)
	}
	if got := mutStr(t, db, `select (select count(*) from sprint) || (select count(*) from task) || (select count(*) from task where sprint_id is not null)`); got != "040" {
		t.Errorf("sprints, tasks, tasks in a sprint: %s", got)
	}
}

// Past a task id edited to the largest SQLite holds, a new row gets a lower free id: the sprint takes its review from
// the insert, not max(id), so close closes its own review and not that task (Codex).
func TestSprintOpenTakesTheIdTheInsertGave(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "add", "-text", "keep me open", "-self")
	db := tkStore(t, root)
	mustExec(t, db, `update task set id = 9223372036854775807 where id = 5`)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	if out, errOut, code := rdRun(t, root, "task", "sprint", "close"); code != 0 {
		t.Fatalf("close: exit %d, %q %q", code, out, errOut)
	}
	if got := mutStr(t, db, `select (select closed_at is null from task where id = 9223372036854775807) || (select count(*) from task where text = 'review the sprint: goal' and closed_at is not null)`); got != "11" {
		t.Errorf("the large-id task open and the review closed, got %s", got)
	}
}

// A second task claiming the sprint makes neither its review: close refuses and closes nothing (Codex release review).
func TestSprintReviewClaimedTwiceIsNone(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	tkTrace(t, root, "task", "add", "-text", "another", "-self")
	db := tkStore(t, root)
	mustExec(t, db, `update task set review_of = 1 where id = 6`)
	mustExec(t, db, `update sprint set review_task = 6`)
	if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, "its review cannot be read") {
		t.Errorf("exit %d, %q", code, errOut)
	}
	if got := mutStr(t, db, `select (select closed_at is null from sprint) || (select count(*) from task where closed_at is not null)`); got != "10" {
		t.Errorf("sprint open and no task closed, got %s", got)
	}
}

// A review whose text or goal was rewritten (the redaction migration rewrites both) is still the sprint's own.
func TestSprintReviewSurvivesARewrittenText(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	db := tkStore(t, root)
	mustExec(t, db, `update task set text = 'review the sprint: [redacted]' where id = (select review_task from sprint)`)
	mustExec(t, db, `update sprint set goal = 'another goal'`)
	if out, _, code := rdRun(t, root, "doctor"); code != 0 {
		t.Errorf("doctor: exit %d\n%s", code, out)
	}
	if out, errOut, code := rdRun(t, root, "task", "sprint", "close"); code != 0 {
		t.Errorf("close: exit %d, %q %q", code, out, errOut)
	}
}

// spLegacy is root's store as a TRACE from before review_of left it, after edit, then opened by this one: the
// reviews it links, as task:sprint.
func spLegacy(t *testing.T, root, edit string) string {
	t.Helper()
	db := tkStore(t, root)
	mustExec(t, db, `alter table task drop column review_of`)
	if edit != "" {
		mustExec(t, db, edit)
	}
	db.Close()
	return mutStr(t, tkStore(t, root), `select coalesce(group_concat(id || ':' || review_of), '') from task where review_of is not null`)
}

// The backfill refuses a sprint whose review_task was redirected to a self twin, which leaves the real review unheld;
// two sprints of one goal keep theirs; an unheld self reminder with a review's words refuses that review too, a
// legitimate one perhaps, left to repair by hand rather than guessed (task 205, Codex).
func TestReviewOfBackfillRefusesTwins(t *testing.T) {
	twoOfOneGoal := func() string {
		root := spRoot(t)
		tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
		tkTrace(t, root, "task", "sprint", "out", "1")
		tkTrace(t, root, "task", "sprint", "close")
		tkTrace(t, root, "task", "sprint", "-at", "2026-12-11T18:00:00Z", "-text", "goal", "1")
		tkTrace(t, root, "task", "sprint", "out", "1")
		return root
	}
	if got := spLegacy(t, twoOfOneGoal(), ""); got != "5:1,6:2" {
		t.Errorf("two sprints of one goal: %q", got)
	}
	root := twoOfOneGoal()
	tkTrace(t, root, "task", "add", "-text", "review the sprint: goal", "-self")
	// sprint 2's real review, now unheld, has sprint 1's words too: neither is guessed
	if got := spLegacy(t, root, `update sprint set review_task = 7 where id = 2`); got != "" {
		t.Errorf("a redirect to a self twin: %q", got)
	}
	// a sprint whose review_task names no task is no evidence against the order of the others (Codex)
	root = spRoot(t) // two goals, so the twin rule stays out of it
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "first", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	tkTrace(t, root, "task", "sprint", "close")
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-11T18:00:00Z", "-text", "second", "1")
	if got := spLegacy(t, root, `update sprint set review_task = 999 where id = 1`); got != "6:2" {
		t.Errorf("a dangling review beside a sound one: %q", got)
	}
	// sprint 2's real review held by sprint 1, whose goal it does not name, is no claim: the twin sprint 2 now names
	// is refused (Codex)
	root = spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "first", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	tkTrace(t, root, "task", "sprint", "close")
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-11T18:00:00Z", "-text", "second", "1")
	tkTrace(t, root, "task", "add", "-text", "review the sprint: second", "-self")
	if got := spLegacy(t, root, `update sprint set review_task = case id when 1 then 6 else 7 end`); got != "" {
		t.Errorf("a twin beside a review held by the wrong sprint: %q", got)
	}
	// a sprint refused on its own (redirected to a twin of its words) is no evidence against the order of a sound one
	root = spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "first", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	tkTrace(t, root, "task", "sprint", "close")
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-11T18:00:00Z", "-text", "second", "1")
	tkTrace(t, root, "task", "add", "-text", "review the sprint: first", "-self")
	if got := spLegacy(t, root, `update sprint set review_task = 7 where id = 1`); got != "6:2" {
		t.Errorf("a redirected sprint beside a sound one: %q", got)
	}
	// a twin claimed twice is held by no sound sprint: goals A, B, B owning 5, 6, 7, edited to 7, 7, 6 (Codex)
	root = spRoot(t)
	for i, g := range []string{"A", "B", "B"} {
		tkTrace(t, root, "task", "sprint", "-at", "2026-12-0"+string(rune('4'+i))+"T18:00:00Z", "-text", g, "1")
		tkTrace(t, root, "task", "sprint", "out", "1")
		tkTrace(t, root, "task", "sprint", "close")
	}
	if got := spLegacy(t, root, `update sprint set review_task = case id when 3 then 6 else 7 end`); got != "" {
		t.Errorf("a twin claimed twice: %q", got)
	}
	// a reminder added after the sprint opened is not its review, even with the review's words alone in the store (Codex)
	root = spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "add", "-text", "review the sprint: goal", "-self")
	db := tkStore(t, root)
	mustExec(t, db, `update task set text = 'rewritten' where id = 5`)
	mustExec(t, db, `update task set created_at = '2099-01-01T00:00:00Z' where id = 6`)
	db.Close()
	if got := spLegacy(t, root, `update sprint set review_task = 6`); got != "" {
		t.Errorf("a reminder from after the sprint: %q", got)
	}
	// compared as instants, not text: 17:30 at -02:00 is 19:30Z, after an 18:00Z opening (Codex release review)
	root = spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "add", "-text", "review the sprint: goal", "-self")
	db = tkStore(t, root)
	mustExec(t, db, `update task set text = 'rewritten' where id = 5`)
	mustExec(t, db, `update sprint set opened_at = '2026-12-04T18:00:00Z'`)
	mustExec(t, db, `update task set created_at = '2026-12-04T17:30:00-02:00' where id = 6`)
	db.Close()
	if got := spLegacy(t, root, `update sprint set review_task = 6`); got != "" {
		t.Errorf("a reminder from after the sprint, in another offset: %q", got)
	}
	// a time TRACE did not write is no evidence of order: a bare hour, a fraction, hour 24 (Codex review)
	for _, at := range [][2]string{{"12:00", "2026-12-04T18:00:00Z"}, {"2026-12-04T17:59:59.5Z", "2026-12-04T18:00:00Z"},
		{"2026-12-03T24:59:00Z", "2026-12-04T00:30:00Z"}, {"-1000-01-01T00:00:00Z", "2026-12-04T18:00:00Z"}} {
		root = spRoot(t)
		tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
		db = tkStore(t, root)
		mustExec(t, db, `update task set created_at = ? where id = 5`, at[0])
		mustExec(t, db, `update sprint set opened_at = ?`, at[1])
		db.Close()
		if got := spLegacy(t, root, ""); got != "" {
			t.Errorf("a review created at %q, its sprint opened at %q: %q", at[0], at[1], got)
		}
	}
	// two reviews swapped keep their words and both are held: only their order, against the sprints', gives it away
	if got := spLegacy(t, twoOfOneGoal(), `update sprint set review_task = 11 - review_task`); got != "" {
		t.Errorf("two reviews swapped: %q", got)
	}
	root = spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	tkTrace(t, root, "task", "add", "-text", "review the sprint: goal", "-self")
	if got := spLegacy(t, root, ""); got != "" {
		t.Errorf("an unheld reminder with the review's words: %q", got)
	}
}

// doctor never migrates: on a store without review_of it says the links were not checked, keeps its other checks
// and exit codes, and leaves the schema as it was (Codex).
func TestDoctorOnAStoreWithoutReviewOf(t *testing.T) {
	for _, bad := range []bool{false, true} {
		root := spRoot(t)
		tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
		db := tkStore(t, root)
		mustExec(t, db, `alter table task drop column review_of`)
		want := 0
		if bad {
			mustExec(t, db, `update task set id = -4 where id = 4`)
			want = 3
		}
		out, errOut, code := rdRun(t, root, "doctor")
		if code != want || !strings.Contains(out, "Sprint ownership not checked") {
			t.Errorf("negative id %v: exit %d, %q %q", bad, code, out, errOut)
		}
		if got := mutStr(t, db, `select count(*) from pragma_table_info('task') where name = 'review_of'`); got != "0" {
			t.Errorf("doctor added review_of")
		}
	}
	// SQLite's column names ignore case: REVIEW_OF is review_of, checked, not skipped (Codex release review)
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "goal", "1")
	db := tkStore(t, root)
	mustExec(t, db, `alter table task rename column review_of to REVIEW_OF`)
	mustExec(t, db, `update task set REVIEW_OF = null where id = 5`) // 162's join would still take it; the strict one does not
	if out, _, code := rdRun(t, root, "doctor"); code != 3 || strings.Contains(out, "not checked") || !strings.Contains(out, "sprint 1: its review is not its own") {
		t.Errorf("REVIEW_OF: exit %d\n%s", code, out)
	}
	var b strings.Builder
	sprintSection(db, &b)
	if !strings.Contains(b.String(), "(its review cannot be read)") {
		t.Errorf("REVIEW_OF, start block:\n%s", b.String())
	}
	// review_of declared TEXT holding '01' is no id: refused, and doctor names it (Codex release review)
	mustExec(t, db, `alter table task drop column REVIEW_OF`)
	mustExec(t, db, `alter table task add column REVIEW_OF text`)
	mustExec(t, db, `update task set REVIEW_OF = '01' where id = 5`)
	if out, _, code := rdRun(t, root, "doctor"); code != 3 || !strings.Contains(out, "task 5: it is the review of no sprint there is") {
		t.Errorf("review_of '01': exit %d\n%s", code, out)
	}
	if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, "its review cannot be read") {
		t.Errorf("review_of '01', close: exit %d, %q", code, errOut)
	}
	// a generated review_of, which table_info leaves out, is a column too (Codex release review)
	mustExec(t, db, `alter table task drop column REVIEW_OF`)
	mustExec(t, db, `alter table task add column review_of integer as (null)`)
	if out, _, code := rdRun(t, root, "doctor"); code != 3 || strings.Contains(out, "not checked") {
		t.Errorf("generated review_of: exit %d\n%s", code, out)
	}
	b.Reset()
	sprintSection(db, &b)
	if !strings.Contains(b.String(), "(its review cannot be read)") {
		t.Errorf("generated review_of, start block:\n%s", b.String())
	}
}

// A store from before review_of gets it for each sprint whose review passes the check of 162, and for no other: a
// sprint that fails it stays unreadable (task 205).
func TestReviewOfBackfillsOnlySoundSprints(t *testing.T) {
	root := spRoot(t)
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-04T18:00:00Z", "-text", "first", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	tkTrace(t, root, "task", "sprint", "close")
	tkTrace(t, root, "task", "sprint", "-at", "2026-12-11T18:00:00Z", "-text", "second", "1")
	tkTrace(t, root, "task", "sprint", "out", "1")
	tkTrace(t, root, "task", "add", "-text", "review the sprint: second") // no self reminder: 162's check refuses it
	db := tkStore(t, root)
	mustExec(t, db, `alter table task drop column review_of`) // the store as an older TRACE left it
	mustExec(t, db, `update sprint set review_task = (select max(id) from task) where id = 2`)
	db.Close()
	if _, errOut, code := rdRun(t, root, "task", "sprint", "close"); code == 0 || !strings.Contains(errOut, "its review cannot be read") {
		t.Errorf("an edited legacy sprint: exit %d, %q", code, errOut)
	}
	db = tkStore(t, root)
	if got := mutStr(t, db, `select group_concat(id || ':' || review_of) from task where review_of is not null`); got != "5:1" {
		t.Errorf("backfilled %s, want only sprint 1's review", got)
	}
}
