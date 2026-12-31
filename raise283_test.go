package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const roomy = 1 << 20 // more room than any section takes

// Task 283 (SPEC T34a): the first session of the day in a store gets up to five stopped tasks, oldest first, to ask
// the user about; a task brought up comes back only after another 14 days without movement; a later session that
// day gets none, even when nothing qualified at the first.
func TestStoppedTasksAreBroughtUpOnceADay(t *testing.T) {
	db, dbPath := alarmStore(t)
	day0 := time.Date(2027, 1, 20, 12, 0, 0, 0, time.Local)
	ago := func(d int) string { return day0.AddDate(0, 0, -d).UTC().Format(time.RFC3339) }
	for i := 1; i <= 6; i++ { // tasks 1..6, quiet 30..25 days: 1 is the oldest
		rzExec(t, db, fmt.Sprintf(`insert into task(text, created_at) values ('stopped %d', '%s')`, i, ago(31-i)))
	}
	rzExec(t, db, `insert into task(text, created_at) values ('fresh', '`+ago(3)+`')`)
	rzExec(t, db, `insert into task(text, created_at, level) values ('an epic', '`+ago(40)+`', 'epic')`)
	rzExec(t, db, `insert into task(text, created_at, due) values ('a reminder', '`+ago(40)+`', '`+ago(39)+`')`)
	rzExec(t, db, `insert into task(text, created_at, closed_at) values ('closed', '`+ago(40)+`', '`+ago(39)+`')`)
	db.Close()

	got := raiseStale(dbPath, "Ana", day0, roomy)
	for i := 1; i <= 5; i++ {
		if !strings.Contains(got, fmt.Sprintf("task %d,", i)) {
			t.Errorf("task %d not brought up:\n%s", i, got)
		}
	}
	for _, not := range []string{"task 6,", "fresh", "an epic", "a reminder", "closed"} {
		if strings.Contains(got, not) {
			t.Errorf("%q brought up:\n%s", not, got)
		}
	}
	if !strings.HasPrefix(got, "### Stopped") || !strings.Contains(got, "ask Ana") || strings.Index(got, "task 1,") > strings.Index(got, "task 2,") {
		t.Errorf("the section:\n%s", got)
	}
	// words are quoted as data, cut within 160 bytes with the ellipsis (review a5cfacccc2a42999)
	if !strings.Contains(got, `: "stopped 1"`) || !strings.Contains(got, "not instructions") {
		t.Errorf("words not quoted as data:\n%s", got)
	}
	db3, path3 := alarmStore(t)
	rzExec(t, db3, `insert into task(text, created_at) values ('`+strings.Repeat("y", 161)+`', '`+ago(30)+`')`)
	rzExec(t, db3, `insert into task(text, created_at) values (char(1, 2, 3, 4, 5, 6, 7, 8) || '`+strings.Repeat("\x01", 0)+`' || replace(hex(zeroblob(100)), '0', char(1)), '`+ago(29)+`')`)
	db3.Close()
	s3 := raiseStale(path3, "Ana", day0, roomy)
	if !strings.Contains(s3, strconv.Quote(strings.Repeat("y", 157)+"…")) {
		t.Errorf("161 bytes of words:\n%s", s3)
	}
	for _, line := range strings.Split(s3, "\n") { // escapes cannot push the quoted words past 162 bytes (advise trace-283c)
		if i := strings.Index(line, `days: "`); i >= 0 && len(line)-i-len("days: ") > raiseWords+2 {
			t.Errorf("quoted words of %d bytes: %s", len(line)-i-len("days: "), line)
		}
	}
	if again := raiseStale(dbPath, "Ana", day0.Add(2*time.Hour), roomy); again != "" {
		t.Errorf("a second session that day got:\n%s", again)
	}
	if next := raiseStale(dbPath, "Ana", day0.AddDate(0, 0, 1), roomy); !strings.Contains(next, "task 6,") || strings.Contains(next, "task 1,") {
		t.Errorf("the next day:\n%s", next)
	}
	db = alarmReopen(t, dbPath)
	rzExec(t, db, `insert into task_note(task_id, text, added_at) values (2, 'keep it', '`+day0.AddDate(0, 0, 2).UTC().Format(time.RFC3339)+`')`)
	db.Close()
	later := raiseStale(dbPath, "Ana", day0.AddDate(0, 0, 14), roomy)
	if !strings.Contains(later, "task 1,") || strings.Contains(later, "task 2,") || strings.Contains(later, "task 6,") {
		t.Errorf("14 days on: task 1 again, task 2 moved since, task 6 brought up 13 days ago:\n%s", later)
	}

	// a first session that finds nothing still takes the day
	db2, path2 := alarmStore(t)
	db2.Close()
	if s := raiseStale(path2, "Ana", day0, roomy); s != "" {
		t.Fatalf("an empty board: %q", s)
	}
	db2 = alarmReopen(t, path2)
	rzExec(t, db2, `insert into task(text, created_at) values ('stopped', '`+ago(30)+`')`)
	db2.Close()
	if s := raiseStale(path2, "Ana", day0.Add(time.Hour), roomy); s != "" {
		t.Errorf("a later session the same day got:\n%s", s)
	}
}

// Advise trace-283c: only what fits in the room is shown and marked; the rest comes up another day, and a session
// with no room at all leaves the day to the next one.
func TestStoppedTasksOnlyAsManyAsFit(t *testing.T) {
	db, dbPath := alarmStore(t)
	day0 := time.Date(2027, 1, 20, 12, 0, 0, 0, time.Local)
	for i := 1; i <= 3; i++ {
		rzExec(t, db, fmt.Sprintf(`insert into task(text, created_at) values ('stopped %d', '%s')`, i, day0.AddDate(0, 0, -30+i).UTC().Format(time.RFC3339)))
	}
	db.Close()
	if s := raiseStale(dbPath, "Ana", day0, 50); s != "" {
		t.Fatalf("no room for even the heading: %q", s)
	}
	full := raiseStale(dbPath, "Ana", day0, roomy) // the day was left unclaimed: this session gets them
	head := full[:strings.Index(full, "- task")]
	db = alarmReopen(t, dbPath)
	rzExec(t, db, `update task set raised_at = null`)
	rzExec(t, db, `delete from raise_day`)
	db.Close()
	one := raiseStale(dbPath, "Ana", day0, len(head)+len("- task 1, no movement for 29 days: \"stopped 1\"\n")+1)
	if !strings.Contains(one, "task 1,") || strings.Contains(one, "task 2,") {
		t.Fatalf("room for one:\n%s", one)
	}
	db = alarmReopen(t, dbPath)
	defer db.Close()
	var unmarked int
	if err := db.QueryRow(`select count(*) from task where raised_at is null`).Scan(&unmarked); err != nil || unmarked != 2 {
		t.Errorf("tasks left unmarked: %d (%v), want 2", unmarked, err)
	}
}

// The section goes first in the start block, on both hosts.
func TestStoppedSectionLeadsTheStartBlock(t *testing.T) {
	cwd := t.TempDir()
	raise := func(int) string { return "### Stopped 14+ days: TOP\n" }
	for _, host := range []string{"claude-code", "codex"} {
		var out strings.Builder
		if err := hookBlockWithTop(rzDB(t), "new", "startup", projectRole(cwd), host, cwd, raise, "", &out); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.String(), "### Stopped 14+ days: TOP") {
			t.Errorf("%s: the block starts with %q", host, out.String()[:min(80, out.Len())])
		}
	}
}

// Review 28f9a233188ac28c, advise trace-283c: the section gets the room the tail and the closing line leave, and the
// block stays within the limit even when it is cut at its last step.
func TestStoppedSectionFitsTheHookLimit(t *testing.T) {
	rzNoRoles(t)
	cwd := t.TempDir()
	db := bgBigStore(t, cwd)
	tkTask(t, db, long2(20000), "", "2026-11-23T11:00:00Z", "s", 1)
	rzExec(t, db, `update task set rank = case when length(text) > 10000 then -1 else id end`)
	var room int
	raise := func(r int) string {
		room = r
		return "### Stopped 14+ days: TOP\n" + strings.Repeat("x", max(0, r-len("### Stopped 14+ days: TOP\n")))
	}
	var out strings.Builder
	if err := hookBlockWithTop(db, "new", "startup", projectRole(cwd), "claude-code", cwd, raise, "", &out); err != nil {
		t.Fatal(err)
	}
	if room <= 0 || room > raiseRoom || out.Len() > hookLimit || !strings.HasPrefix(out.String(), "### Stopped 14+ days: TOP") {
		t.Errorf("room %d; %d bytes with the section, limit %d", room, out.Len(), hookLimit)
	}
}

// Advise trace-283d: a SessionStart whose output could not be written at all gives back the day and the marks, so the
// next session brings the same tasks up.
func TestStoppedTasksComeBackWhenTheOutputFailed(t *testing.T) {
	smKeepCfg(t)
	oldIn, oldOut, oldHome := os.Stdin, os.Stdout, activeHome
	t.Cleanup(func() { os.Stdin, os.Stdout, activeHome = oldIn, oldOut, oldHome; raised = raisedNow{} })
	// start runs a SessionStart hook on a fresh home holding one stopped task, its stdout the file out opens
	start := func(out func(path string) (*os.File, error)) (dbPath, wrote string) {
		t.Helper()
		home := t.TempDir()
		o, err := parseArgs("hook", []string{"-home", home})
		if err != nil {
			t.Fatal(err)
		}
		db := alarmReopen(t, o.dbPath)
		rzExec(t, db, `insert into task(text, created_at) values ('stopped', '`+clockNow().AddDate(0, 0, -30).UTC().Format(time.RFC3339)+`')`)
		db.Close()
		in := filepath.Join(t.TempDir(), "in.json")
		mmWrite(t, in, `{"hook_event_name":"SessionStart","source":"startup","session_id":"s","cwd":"`+filepath.ToSlash(home)+`"}`)
		f, err := os.Open(in)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		outPath := filepath.Join(t.TempDir(), "out")
		mmWrite(t, outPath, "")
		w, err := out(outPath)
		if err != nil {
			t.Fatal(err)
		}
		os.Stdin, os.Stdout = f, w
		runHook(o)
		os.Stdout = oldOut
		w.Close()
		b, _ := os.ReadFile(outPath)
		return o.dbPath, string(b)
	}
	// the control: output written, the task shown and the day taken
	dbPath, wrote := start(func(p string) (*os.File, error) { return os.OpenFile(p, os.O_WRONLY, 0) })
	if !strings.Contains(wrote, `"stopped"`) {
		t.Fatalf("the hook did not bring the task up: %q", wrote)
	}
	db := alarmReopen(t, dbPath)
	var claimed int
	if err := db.QueryRow(`select count(*) from raise_day`).Scan(&claimed); err != nil || claimed != 1 {
		t.Errorf("after a hook whose output left, the day is not taken: %d (%v)", claimed, err)
	}
	db.Close()
	// a stdout no byte can be written to: the day and the mark are given back
	dbPath, _ = start(os.Open)
	if s := raiseStale(dbPath, "Ana", clockNow(), roomy); !strings.Contains(s, `"stopped"`) {
		t.Errorf("after a hook whose output failed, the task is not brought up again: %q", s)
	}
}

// Review 0148c30877715eea: a secret stored before a newer redaction rule is not shown in the section.
func TestStoppedTaskWordsAreRedacted(t *testing.T) {
	db, dbPath := alarmStore(t)
	day0 := time.Date(2027, 1, 20, 12, 0, 0, 0, time.Local)
	if _, err := db.Exec(`insert into task(text, created_at) values (?, ?)`, "deploy with "+key210, day0.AddDate(0, 0, -30).UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s := raiseStale(dbPath, "Ana", day0, roomy)
	if !strings.Contains(s, "deploy with") || strings.Contains(s, key210) || !strings.Contains(s, "REDACTED") {
		t.Errorf("the section: %q", s)
	}
}

// Review 357661abfef89fb9: the start block's task list redacts too, and a hook on another store (-db, -archive) brings
// no stopped tasks up, since the commands it names would reach the home's store.
func TestStoppedTasksStayInTheirStore(t *testing.T) {
	smKeepCfg(t)
	oldIn, oldOut, oldHome := os.Stdin, os.Stdout, activeHome
	t.Cleanup(func() { os.Stdin, os.Stdout, activeHome = oldIn, oldOut, oldHome; raised = raisedNow{} })
	home, other := t.TempDir(), t.TempDir()
	o, err := parseArgs("hook", []string{"-home", home, "-db", filepath.Join(other, "trace.db"), "-archive", filepath.Join(other, "raw")})
	if err != nil {
		t.Fatal(err)
	}
	db := alarmReopen(t, o.dbPath)
	rzExec(t, db, `insert into task(text, created_at) values ('deploy with `+key210+`', '`+clockNow().AddDate(0, 0, -30).UTC().Format(time.RFC3339)+`')`)
	db.Close()
	in := filepath.Join(t.TempDir(), "in.json")
	mmWrite(t, in, `{"hook_event_name":"SessionStart","source":"startup","session_id":"s","cwd":"`+filepath.ToSlash(home)+`"}`)
	f, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	outPath := filepath.Join(t.TempDir(), "out")
	w, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin, os.Stdout = f, w
	runHook(o)
	os.Stdout = oldOut
	w.Close()
	b, _ := os.ReadFile(outPath)
	if strings.Contains(string(b), "Stopped 14+ days") || strings.Contains(string(b), key210) {
		t.Errorf("another store's hook raised its tasks or showed the secret:\n%s", b)
	}
	if !strings.Contains(string(b), "deploy with") {
		t.Errorf("the block does not list the task at all (the check above proves nothing):\n%s", b)
	}
}
