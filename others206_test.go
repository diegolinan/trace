package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A time TRACE did not write (a hand edit) in a rule, a lesson or the event a rule quotes shows as a fixed word in
// rule list, lesson list and the start block, never the value; a lesson or a decision whose stored time cannot be read
// is shown whatever the value would sort as, rather than dropped as old (task 206, Codex 22/12).
func TestStoredTimesOfRulesAndLessonsNeverRaw(t *testing.T) {
	rzNoRoles(t)
	ago := lsClock(t)
	db := rzDB(t)
	f := t.TempDir()
	rzSession(t, db, "old", projectRole(f), f, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	ev := ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "parches no, lo hablamos mil veces")
	ruleRow(t, db, ev, "parches no", false, ago(1), "")
	ev2 := ruleEvent(t, db, "old", 2, "2026-11-10T08:03:00Z", "nunca pushes a main")
	ruleRow(t, db, ev2, "nunca pushes a main", false, ago(1), ago(0))
	ev3 := ruleEvent(t, db, "old", 3, "2026-11-10T08:05:00Z", "si, usamos sqlite")
	ruleRow(t, db, ev3, "si, usamos sqlite", true, ago(1), "")
	ev4 := ruleEvent(t, db, "old", 4, "2026-11-10T08:07:00Z", "si, tambien postgres")
	ruleRow(t, db, ev4, "si, tambien postgres", true, ago(1), "")
	rzExec(t, db, `update event set ts = 'secret-said' where id = ?`, ev)
	rzExec(t, db, `update rule set out_at = 'secret-out' where event_id = ?`, ev2)
	rzExec(t, db, `update rule set added_at = '0secret-early' where event_id = ?`, ev3)
	rzExec(t, db, `update rule set added_at = 'zsecret-late' where event_id = ?`, ev4)
	lessonRow(t, db, "early lesson", false, f, "r", "", "0secret-early", "")
	lessonRow(t, db, "late lesson", false, f, "r", "", "zsecret-late", "")
	// 90 minutes inside the 90 days, by its offset; as text it sorts before the cutoff (release review)
	lessonRow(t, db, "offset lesson", false, f, "r", "", "2026-08-24T11:30:00-02:00", "")
	// an hour older than the one after it, though its text sorts later: newest first is by instant (release review)
	lessonRow(t, db, "older by its offset", false, f, "r", "", "2026-11-10T12:00:00+03:00", "")
	lessonRow(t, db, "newer in UTC", false, f, "r", "", "2026-11-10T10:00:00Z", "")
	lessonRow(t, db, "a bare date", false, f, "r", "", "2000-01-01", "") // SQLite reads it, TRACE does not: it goes first (review)
	var list strings.Builder
	if err := ruleList(db, opts{all: true}, &list); err != nil {
		t.Fatal(err)
	}
	if err := lessonList(db, opts{all: true}, &list); err != nil {
		t.Fatal(err)
	}
	block := rzBlock(t, db, f)
	for name, out := range map[string]string{"lists": list.String(), "block": block} {
		if strings.Contains(out, "secret") {
			t.Errorf("%s show a stored time raw:\n%s", name, out)
		}
	}
	for _, want := range []string{`"parches no"`, "(dropped (cannot be read))", "early lesson", "late lesson"} {
		if !strings.Contains(list.String(), want) {
			t.Errorf("lists lack %q:\n%s", want, list.String())
		}
	}
	for _, want := range []string{"usamos sqlite", "tambien postgres", `(cannot be read): "early lesson"`, `(cannot be read): "late lesson"`} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	all := lessonsInScope(db, projectRole(f), f)
	order := map[string]int{}
	for i, l := range all {
		order[l.text] = i
	}
	newer, ok1 := order["newer in UTC"]
	older, ok2 := order["older by its offset"]
	bare, ok3 := order["a bare date"]
	if _, ok := order["offset lesson"]; !ok || !ok1 || !ok2 || !ok3 || len(freshLessons(all)) != len(all) || newer >= older || bare >= newer {
		t.Errorf("lessons in scope, newest first: %v; fresh: %d of %d", order, len(freshLessons(all)), len(all))
	}
}

// rule list and lesson list name a replacement only when it is another record of the same table, say a record left
// force even when its time is empty, show a lesson's folder only when it is a path, and print a row that cannot be
// scanned as one fixed line (task 206, Codex 22/12).
func TestRuleAndLessonListsNeverRaw(t *testing.T) {
	rzNoRoles(t)
	ago := lsClock(t)
	db := rzDB(t)
	f := t.TempDir()
	rzSession(t, db, "old", projectRole(f), f, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	for i, q := range []string{"uno", "dos", "tres", "cuatro", "cinco", "seis", "siete"} {
		ruleRow(t, db, ruleEvent(t, db, "old", i+1, "2026-11-10T08:01:00Z", q), q, false, ago(1), ago(0))
	}
	rzExec(t, db, `update rule set replaced_by = 7, about = 'push ghp_' || ? where quote = 'uno'`, strings.Repeat("a1B2", 9)) // shown redacted (Codex)
	rzExec(t, db, `update rule set replaced_by = 912 where quote = 'dos'`)
	rzExec(t, db, `update rule set replaced_by = 'secret-by' where quote = 'tres'`)
	rzExec(t, db, `update rule set replaced_by = id where quote = 'cuatro'`)
	rzExec(t, db, `update rule set out_at = '' where quote = 'cinco'`)
	rzExec(t, db, `update rule set decision = 'true' where quote = 'seis'`) // database/sql reads it as a bool (auditor)
	rzExec(t, db, `update rule set out_at = null where quote = 'siete'`)
	lessonRow(t, db, "a lesson", false, f, "r", "pull ghp_"+strings.Repeat("a1B2", 9), ago(1), "")
	rzExec(t, db, `update lesson set evidence = 'saw ghp_' || ? where text = 'a lesson'`, strings.Repeat("a1B2", 9)) // a hand edit or an older redact (Codex)
	rzExec(t, db, `update rule set reading = 'key ghp_' || ? where quote = 'cinco'`, strings.Repeat("a1B2", 9))
	lessonRow(t, db, "a lesson somewhere odd", false, "secret-folder", "r", "", ago(1), "")
	lessonRow(t, db, "a lesson in a tokened folder", false, filepath.Join(f, "tok-ghp_"+strings.Repeat("a1B2", 9)), "r", "", ago(1), "")
	lessonRow(t, db, "an unreadable lesson", false, f, "r", "", ago(1), "")
	rzExec(t, db, `update lesson set machine = 't' where text = 'an unreadable lesson'`) // read as a bool, too
	var b strings.Builder
	if err := ruleList(db, opts{all: true}, &b); err != nil {
		t.Fatal(err)
	}
	if err := lessonList(db, opts{all: true}, &b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if strings.Contains(out, "secret") || strings.Contains(out, "ghp_") || !strings.Contains(out, "tokened folder") || strings.Contains(out, "#912") || strings.Contains(out, "#4,") || strings.Contains(out, "seis") {
		t.Errorf("lists show a stored value raw:\n%s", out)
	}
	for _, want := range []string{`"uno" (about: push [REDACTED:github-token]) (replaced by #7, `, `"dos" (replaced by a record that cannot be read, `,
		`"tres" (replaced by a record that cannot be read, `, `"cuatro" (replaced by a record that cannot be read, `,
		`"cinco" (the agent's reading: "key [REDACTED:github-token]") (dropped (cannot be read))`, "a record cannot be read", `project (cannot be read): "a lesson somewhere odd"`,
		"project " + f + `: "a lesson"`, "a lesson cannot be read", "(about: push ", "(about: pull "} {
		if !strings.Contains(out, want) {
			t.Errorf("lists lack %q:\n%s", want, out)
		}
	}
}

// In the start block a rule or lesson in force that cannot be read shows as its id and a fixed word where it is in
// scope, and nowhere else; one whose folder or role cannot be read is counted on one line rather than shown in every
// block; neither reaches the lines shown before a tool call (task 206, Codex 22/12).
func TestStartBlockRulesAndLessonsNeverRaw(t *testing.T) {
	rzNoRoles(t)
	ago := lsClock(t)
	db := rzDB(t)
	f, g := t.TempDir(), t.TempDir()
	rzSession(t, db, "here", projectRole(f), f, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzSession(t, db, "there", projectRole(g), g, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzSession(t, db, "nowhere", "project:x", "secret-cwd", "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rule := func(sid string, seq int, q string) {
		ruleRow(t, db, ruleEvent(t, db, sid, seq, "2026-11-10T08:01:00Z", q), q, false, ago(1), "")
	}
	rule("here", 1, "regla buena")
	rule("here", 2, "regla rota aca")
	rule("there", 1, "regla rota alla")
	rule("nowhere", 1, "regla sin carpeta")
	rzExec(t, db, `update rule set decision = 'secret-d', about = 'big\.txt' where quote like 'regla rota%'`)
	lessonRow(t, db, "good lesson", false, f, "r", "", ago(1), "")
	lessonRow(t, db, "broken lesson here", false, f, "r", "", ago(1), "")
	lessonRow(t, db, "broken lesson there", false, g, "r", "", ago(1), "")
	lessonRow(t, db, "lesson with no folder", false, "secret-cwd", "r", "", ago(1), "")
	lessonRow(t, db, "lesson with a bell in its folder", false, f+string(filepath.Separator)+"x\a"+string(filepath.Separator)+"..", "r", "", ago(1), "") // cleans to f (Codex)
	rzExec(t, db, `update lesson set machine = 'secret-m' where text like 'broken lesson%'`)
	block := rzBlock(t, db, f)
	_, rest, _ := strings.Cut(block, "set as rules and decisions")
	rules, rest, _ := strings.Cut(rest, "When ")
	_, rest, _ = strings.Cut(rest, "What agents learned here")
	lessons, _, _ := strings.Cut(rest, "## Where")
	if strings.Contains(block, "secret") {
		t.Errorf("block shows a stored value raw:\n%s", block)
	}
	for _, not := range []string{"rota", "sin carpeta", "broken", "no folder", "a bell", "#3 ", "#3:", "#4 ", "#4:", "#5 "} {
		if strings.Contains(rules+lessons, not) {
			t.Errorf("block shows %q:\n%s", not, block)
		}
	}
	for _, want := range []string{"regla buena", "- #2 cannot be read", "1 more in force cannot be placed in a folder or role"} {
		if !strings.Contains(rules, want) {
			t.Errorf("rules lack %q:\n%s", want, block)
		}
	}
	for _, want := range []string{"good lesson", "- #2 cannot be read", "3 more in force cannot be placed in a folder or role"} {
		if !strings.Contains(lessons, want) {
			t.Errorf("lessons lack %q:\n%s", want, block)
		}
	}
	if got := rulesAbout(db, "big.txt", projectRole(f), f, func(string, int64) bool { return true }); got != "" {
		t.Errorf("before a tool call: %q", got)
	}
	recs, err := ruleRecords(db, "", "") // a caller with no folder sees every folder's records, never one with a bad folder (Codex)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range readRecords(recs) {
		if r.quote == "regla sin carpeta" {
			t.Error("a record with a folder TRACE did not write is read whole by a caller with no folder")
		}
	}
}

// The start block's session line and the shared-folder list show the session's id, branch, times, active time and
// compactions as TRACE wrote them or as a fixed word, never the value and never an overflowed age (task 206, Codex 22/12).
func TestSessionHeaderAndPickerNeverRaw(t *testing.T) {
	rzNoRoles(t)
	db := rzDB(t)
	f := t.TempDir()
	rzSession(t, db, "secret!id", projectRole(f), f, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	// a task of a session whose id, stripped of the !, matches: its command would print the id (release review)
	rzExec(t, db, `insert into task(text, created_at, added_session) values ('a task of it', '2026-11-10T08:30:00Z', 'secretid')`)
	us := t.TempDir()
	rzSession(t, db, "session_123", projectRole(us), us, "2026-11-01T08:00:00Z", "2026-11-01T09:00:00Z", 60)
	if id, err := sessionIn(db, "claude-code", us, "session_123"); err != nil || id != "session_123" { // the picker shows it (release review)
		t.Errorf("resume -session session_123: %q, %v", id, err)
	}
	rzExec(t, db, `insert into task(text, created_at, added_session) values ('another session''s task', '2026-11-10T08:30:00Z', 'sessionX123')`)
	if lines, _, err := openTaskRows(db, sessionTasks("session_123", false), noteView{}); err != nil || len(lines) != 0 { // _ is no wildcard
		t.Errorf("session_123's tasks: %q, %v", lines, err)
	}
	rzExec(t, db, `update session set branch_last = 'secret branch', active_secs = 9223372036854775807, compactions = 'secret-c',
		started_at = 'secret-start', ended_at = '0001-01-01T00:00:00Z'`)
	block := rzBlock(t, db, f)
	var pick strings.Builder
	if err := pickText(db, &pick, "Ana", "new", "claude-code", f); err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"block": block, "picker": pick.String()} {
		if strings.Contains(out, "secret") || strings.Contains(out, "2562047h") {
			t.Errorf("%s shows a stored value raw:\n%s", name, out)
		}
	}
	for _, want := range []string{"Session (cannot be read), branch (cannot be read), (cannot be read) to ", " local, (cannot be read) active, (cannot be read) compaction(s); ended ? ago.",
		"a task of it"} { // in the general list: the session's own section is skipped, so it is not left out there (release review)
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	if !strings.Contains(pick.String(), "- (cannot be read) (no name), last active ? ago, 0 open task(s)") { // never secretid's task
		t.Errorf("picker:\n%s", pick.String())
	}
	if runtime.GOOS != "windows" { // a Windows device or network path cleans into a local one off Windows (Codex)
		u := t.TempDir()
		rzSession(t, db, "unc", projectRole(u), "/"+u, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
		rzSession(t, db, "device", projectRole(u), `\\?\`+u, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
		bs := filepath.Join(t.TempDir(), `team\`, "project") // a name ending in a backslash is a name there (Codex)
		os.MkdirAll(bs, 0o755)
		rzSession(t, db, "backslashed", projectRole(bs), bs, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
		if block := rzBlock(t, db, bs); !strings.Contains(block, "Session backslas") {
			t.Errorf("block:\n%s", block)
		}
		ruleRow(t, db, ruleEvent(t, db, "unc", 1, "2026-11-10T08:01:00Z", "regla de la red"), "regla de la red", false, "2026-11-10T08:02:00Z", "")
		lessonRow(t, db, "lesson of the share", false, "/"+u, "r", "", clockNow().UTC().Format(time.RFC3339), "")
		if block := rzBlock(t, db, u); strings.Contains(block, "Session unc") || strings.Contains(block, "Session device") ||
			strings.Contains(block, `"regla de la red"`) || strings.Contains(block, "lesson of the share") {
			t.Errorf("block:\n%s", block)
		}
	}
	tr := t.TempDir() // a folder stored with a trailing separator is still the folder (Codex)
	rzSession(t, db, "trail", projectRole(tr), tr+string(filepath.Separator), "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	if block := rzBlock(t, db, tr); !strings.Contains(block, "Session trail") {
		t.Errorf("block:\n%s", block)
	}
	dbl := t.TempDir() // a doubled separator inside is the same folder: os.Getwd returns $PWD as typed (Codex)
	sp := string(filepath.Separator)
	rzSession(t, db, "dbl", projectRole(dbl), filepath.Dir(dbl)+sp+sp+filepath.Base(dbl), "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	if block := rzBlock(t, db, dbl); !strings.Contains(block, "Session dbl") {
		t.Errorf("block:\n%s", block)
	}
	dot := t.TempDir() // and so is a . inside (Codex)
	rzSession(t, db, "dot", projectRole(dot), filepath.Dir(dot)+sp+"."+sp+filepath.Base(dot), "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	if block := rzBlock(t, db, dot); !strings.Contains(block, "Session dot") {
		t.Errorf("block:\n%s", block)
	}
	h := t.TempDir() // a folder TRACE did not write is in no folder, though it cleans to one (Codex)
	rzSession(t, db, "bell", projectRole(h), h+string(filepath.Separator)+"x\a"+string(filepath.Separator)+"..", "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	if block := rzBlock(t, db, h); strings.Contains(block, "Session bell") {
		t.Errorf("block:\n%s", block)
	}
	token := "ghp_" + strings.Repeat("a1B2", 9) // a session id of a token's shape is not shown either (Codex)
	rzSession(t, db, token, projectRole(f), f, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	pick.Reset()
	if err := pickText(db, &pick, "Ana", "new", "claude-code", f); err != nil || strings.Contains(pick.String(), "ghp_") {
		t.Errorf("picker: %v\n%s", err, pick.String())
	}
	g := t.TempDir() // a token pasted as a branch name is redacted, as everywhere else (Codex)
	rzSession(t, db, "tokened", projectRole(g), g, "2026-11-10T08:00:00Z", "2026-11-10T09:00:00Z", 60)
	rzExec(t, db, `update session set branch_last = 'ghp_' || ? where id = 'tokened'`, strings.Repeat("a1B2", 9))
	if block := rzBlock(t, db, g); strings.Contains(block, "ghp_") || !strings.Contains(block, ", branch ") {
		t.Errorf("block:\n%s", block)
	}
}

// trace stats lists a folder without hooks by a path and a time TRACE wrote, or a fixed word, and never reads a
// settings file at a path TRACE did not write (task 206, Codex 22/12).
func TestHookFoldersNeverRaw(t *testing.T) {
	root, home := hfSetup(t)
	os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"scope":"proj,!proj-x/private"}`), 0o644) // a . must not hide an excluded folder (release review)
	timed := filepath.Join(root, "proj-timed")
	os.MkdirAll(timed, 0o755)
	db, err := openDB(filepath.Join(home, "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s1', 'claude-code', 'main', ?, 'secret-time')`, timed)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s2', 'claude-code', 'main', ?, ?)`,
		filepath.Join(root, "proj-bell\asecret"), time.Now().UTC().Format(time.RFC3339))
	// a device path stands for a network one, which TRACE must never open either, without reaching the network (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s3', 'claude-code', 'main', ?, ?)`,
		`\\?\`+filepath.Join(root, "proj-share"), time.Now().UTC().Format(time.RFC3339))
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s4', 'claude-code', 'main', ?, ?)`,
		`/\?\`+filepath.Join(root, "proj-share"), time.Now().UTC().Format(time.RFC3339)) // mixed separators (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s6', 'claude-code', 'main', 'elsewhere', ?)`,
		time.Now().UTC().Format(time.RFC3339)) // outside the scope "proj": not listed, even unreadable (Codex)
	sep := string(filepath.Separator)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s8', 'claude-code', 'main', ?, ?)`,
		root+sep+"proj-x"+sep+".."+sep+"private", time.Now().UTC().Format(time.RFC3339)) // a .. leads out of the scope (Codex)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s11', 'claude-code', 'main', ?, ?)`,
		root+sep+"proj-x"+sep+"."+sep+"private", time.Now().UTC().Format(time.RFC3339))
	offset := filepath.Join(root, "proj-offset")
	os.MkdirAll(offset, 0o755)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s9', 'claude-code', 'main', ?, '2099-01-01T00:00:00+24:00')`,
		offset) // Go takes +24:00, RFC 3339 does not (Codex)
	slashed := strings.ReplaceAll(filepath.Join(root, "proj-slashed"), `\`, "/") // C:/x is a path TRACE writes on Windows (Codex)
	os.MkdirAll(slashed, 0o755)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s10', 'claude-code', 'main', ?, ?)`, slashed, time.Now().UTC().Format(time.RFC3339))
	foreign := `C:\proj-foreign` // another system's path is never joined as a relative one (Codex)
	if runtime.GOOS == "windows" {
		foreign = "/proj-foreign"
	}
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s7', 'claude-code', 'main', ?, ?)`, foreign, time.Now().UTC().Format(time.RFC3339))
	tokened := filepath.Join(root, "proj-ghp_"+strings.Repeat("a1B2", 9))
	os.MkdirAll(tokened, 0o755)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s5', 'claude-code', 'main', ?, ?)`,
		tokened, time.Now().UTC().Format(time.RFC3339))
	folded := filepath.Join(root, "proj-ghp-"+strings.Repeat("c3D4", 9)) // a token as a folder name spells it (207)
	os.MkdirAll(folded, 0o755)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at) values ('s12', 'claude-code', 'main', ?, ?)`,
		folded, time.Now().UTC().Format(time.RFC3339))
	db.Close()
	out, _ := traceOut(t, root, 0, "stats")
	_, section, _ := strings.Cut(out, "without this home's hooks")
	section, _, _ = strings.Cut(section, "\n-- ")
	// two unreadable folders in scope by their text: the bell and the ..
	if strings.Count(section, "\n(cannot be read)  1  ") != 2 || strings.Contains(section, "proj-x") || strings.Contains(section, "proj-foreign") || strings.Contains(section, filepath.Join(root, "private")) || !strings.Contains(section, offset+"  1  (cannot be read)") || !strings.Contains(section, slashed+"  1  ") || strings.Contains(section, "secret") || strings.Contains(section, "proj-share") || strings.Contains(section, "ghp_") || strings.Contains(section, "c3D4") || !strings.Contains(section, timed+"  1  (cannot be read)") || !strings.Contains(section, "(cannot be read)  1  ") {
		t.Errorf("folders without hooks:\n%s", section)
	}
}

// A search hit, a window line and a shown event print the time, speaker, kind, role and session TRACE wrote, or a
// fixed word for one it did not; an event row that cannot be scanned is one fixed line, and the others still print
// (task 206, Codex 22/12).
func TestHitLinesNeverRaw(t *testing.T) {
	root := searchStore(t, map[string][][3]string{
		"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "alpha one"}, {"2026-11-10T10:01:00Z", "prompt", "alpha two"},
			{"2026-11-10T10:02:00Z", "prompt", "alpha three"}, {"2026-11-10T10:03:00Z", "prompt", "alpha five"}},
		"secret-sid!": {{"2026-11-10T10:04:00Z", "prompt", "alpha four"}},
	})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `update session set role = 'project:w' where id = 'sessionid-a'`)
	mustExec(t, db, `update session set role = 'secret-role' where id = 'secret-sid!'`)
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('sessionid-b', 'claude-code', ?, 'C:\w', '2026-11-10T10:05:00Z', '2026-11-10T10:05:00Z')`,
		"project:sk-"+strings.Repeat("abcdefghij", 3)) // a token in a project's role (Codex)
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text) values ('sessionid-b', 1, '2026-11-10T10:05:00Z', 'user', 'prompt', 'alpha six')`)
	mustExec(t, db, `update event set ts = 'secret-ts', speaker = 'secret-speaker' where text = 'alpha two'`)
	mustExec(t, db, `update event set kind = 'secret-kind' where text = 'alpha three'`)
	mustExec(t, db, `update event set seq = 'secret-seq' where text = 'alpha five'`)
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text) values ('sessionid-a', -1, '2026-11-10T10:06:00Z', 'user', 'prompt', 'alpha seven')`)
	db.Close()
	search, _ := traceOut(t, root, 0, "search", "-all", "alpha")
	window, _ := traceOut(t, root, 0, "search", "-all", "-since", "2026-11-01")
	show, _ := traceOut(t, root, 0, "show", "-all", "-n", "5", "sessionid-a#1")
	_, refused := traceOut(t, root, 1, "show", "secret-s#1") // the 8 characters a lookup needs; the rest is the bad part
	if !strings.Contains(refused, "a session that starts with secret-s cannot be read") {
		t.Errorf("show of a bad id: %s", refused)
	}
	for name, out := range map[string]string{"search": search, "window": window, "show": show, "show of a bad id": strings.ReplaceAll(refused, "secret-s ", "")} {
		if strings.Contains(out, "secret") || strings.Contains(out, "sid!") || strings.Contains(out, "sk-abc") || strings.Contains(out, "#-1]") { // -1 is inside show's range too
			t.Errorf("%s shows a negative event number:\n%s", name, out)
		}
		if strings.Contains(out, "secret") || strings.Contains(out, "sid!") || strings.Contains(out, "sk-abc") {
			t.Errorf("%s shows a stored value raw:\n%s", name, out)
		}
	}
	for name, out := range map[string]string{"search": search, "window": window, "show": show} {
		wants := []string{"user/prompt  project:w  [sessioni #1]", "alpha one", "alpha two", "alpha three"}
		if name != "show" { // show reads by seq, so a seq that is not a number is out of its range
			wants = append(wants, "an event cannot be read")
		}
		for _, want := range wants {
			if !strings.Contains(strings.NewReplacer("»", "", "«", "").Replace(out), want) {
				t.Errorf("%s lacks %q:\n%s", name, want, out)
			}
		}
	}
}
