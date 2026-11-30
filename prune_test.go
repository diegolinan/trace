package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// ppSession is one main session of a test project: its typed prompts, typed /commands, tools called, the deferred
// tools its transcript lists, and the tools its subagent called.
type ppSession struct {
	id                         string
	prompts                    int
	commands, tools, sub, defd []string
}

func ppRows(id, cwd string, sidechain bool, s ppSession) []string {
	row := func(m map[string]any) string {
		m["sessionId"], m["cwd"], m["timestamp"] = id, cwd, "2026-11-10T10:00:00.000Z"
		if sidechain {
			m["isSidechain"] = true
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	var rows []string
	if len(s.defd) > 0 {
		rows = append(rows, row(map[string]any{"type": "attachment", "uuid": id + "-d", "attachment": map[string]any{"type": "deferred_tools_delta", "addedNames": s.defd}}))
	}
	for i := range s.prompts {
		rows = append(rows, row(map[string]any{"type": "user", "uuid": fmt.Sprintf("%s-p%d", id, i), "message": map[string]any{"role": "user", "content": fmt.Sprintf("paso %d", i)}}))
	}
	for i, c := range s.commands {
		rows = append(rows, row(map[string]any{"type": "user", "uuid": fmt.Sprintf("%s-c%d", id, i), "message": map[string]any{"role": "user", "content": "<command-name>" + c + "</command-name>"}}))
	}
	for i, tool := range s.tools {
		at := fmt.Sprintf("%s-%v-%d", id, sidechain, i) // a subagent's rows have ids of their own
		rows = append(rows, row(map[string]any{"type": "assistant", "uuid": at + "t", "message": map[string]any{"id": at + "m", "role": "assistant",
			"content": []any{map[string]any{"type": "tool_use", "id": at + "u", "name": tool, "input": map[string]any{}}}}}))
	}
	return rows
}

// ppWrite writes a session's transcript, and its subagent's when it called tools, in the project's transcripts folder.
func ppWrite(t *testing.T, pdir, cwd string, s ppSession) {
	t.Helper()
	mmWrite(t, filepath.Join(pdir, s.id+".jsonl"), strings.Join(ppRows(s.id, cwd, false, s), "\n")+"\n")
	if len(s.sub) > 0 {
		mmWrite(t, filepath.Join(pdir, s.id, "subagents", "agent-"+s.id+".jsonl"), strings.Join(ppRows(s.id, cwd, true, ppSession{tools: s.sub}), "\n")+"\n")
	}
}

// ppAge sets every transcript file under dir to have been written ago.
func ppAge(dir string, ago time.Duration) {
	at := time.Now().Add(-ago)
	filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			os.Chtimes(p, at, at)
		}
		return nil
	})
}

func ppImport(t *testing.T, dbPath, projects string) {
	t.Helper()
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := runImport(db, projects, "", "", "", string(cfg.Scope), "test"); err != nil {
		t.Fatal(err)
	}
}

func ppCandidates(t *testing.T, dbPath, projects string) []string {
	t.Helper()
	db, err := openReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	return pruneCandidates(db, projects)
}

func ppDeny(t *testing.T, path string) []string { return exRules(exSettings(t, path), "deny") }

// ppRecords is config.json's tool_prune_records.
func ppRecords(t *testing.T, home string) pruneRecords {
	t.Helper()
	c, err := loadConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	return c.Prune
}

func ppReload(t *testing.T, home string) {
	t.Helper()
	c, err := loadConfig(home)
	if err != nil {
		t.Fatal(err)
	}
	cfg = c
}

// SPEC W9: the evidence thresholds, NotebookEdit's 3 times included.
func TestPruneEvidence(t *testing.T) {
	for _, c := range []struct {
		sessions, prompts int
		risky, want       bool
	}{
		{1, 10, false, false}, {2, 9, false, false}, {2, 10, false, true}, {4, 0, false, false}, {5, 0, false, true},
		{1, 30, true, false}, {2, 29, true, false}, {2, 30, true, true}, {14, 0, true, false}, {15, 0, true, true},
	} {
		if got := enoughEvidence(c.sessions, c.prompts, c.risky); got != c.want {
			t.Errorf("%d sessions, %d prompts, risky %v: %v", c.sessions, c.prompts, c.risky, got)
		}
	}
	smKeepCfg(t)
	cfg.Scope = "acme,beta"
	if got := servedScope(filepath.Join("u", ".claude", "settings.json")); got != "acme,beta" {
		t.Errorf("the user settings serve %q", got)
	}
	if got := escapeGlob(`D:\a[1]*?`); got != `D:\a[[]1][*][?]` {
		t.Errorf("escapeGlob: %q", got)
	}
	f := filepath.Join(t.TempDir(), "a.md")
	mmWrite(t, f, "---\ntools: [Read, \"Grep\", Bash(git log:*)]\nallowed-tools: WebFetch,Monitor\nother: Skill\n---\n")
	if got := declaredTools(f); !slices.Equal(got, []string{"Read", "Grep", "Bash", "log:*)", "WebFetch", "Monitor"}) {
		t.Errorf("declaredTools: %q", got)
	}
	delta := func(names ...string) string {
		b, _ := json.Marshal(map[string]any{"type": "attachment", "attachment": map[string]any{"type": "deferred_tools_delta", "addedNames": names}})
		return string(b) + "\n"
	}
	pad := func(n int) string { return `{"type":"user","x":"` + strings.Repeat("p", n) + `"}` + "\n" }
	removed := `{"type":"attachment","attachment":{"type":"deferred_tools_delta","removedNames":["Gone"]}}` + "\n"
	mmWrite(t, f, delta("Gone", "Kept")+"not json\n"+pad(200<<10)+delta("Early")+removed+pad(60<<10)+delta("Late"))
	if got := deferredTools(f); !slices.Equal(got, []string{"Early", "Kept"}) {
		t.Errorf("deferred tools in the first 256 KB: %q", got)
	}
	names := strings.Fields("A B C D E F G H I J K L")
	if got := nameList(names); got != "A, B, C, D, E, F, G, H, I, J and 2 more" {
		t.Errorf("12 names: %q", got)
	}
	if got := nameList(names[:10]); got != "A, B, C, D, E, F, G, H, I, J" {
		t.Errorf("10 names: %q", got)
	}
}

// SPEC W9: the refresh runs `claude -p --output-format stream-json --verbose` with the prompt on stdin.
func TestProbeTools(t *testing.T) {
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		mmWrite(t, filepath.Join(dir, "claude.bat"), "@echo off\r\nset /p IN=\r\necho {\"tools\":[\"%1\",\"%2\",\"%3\",\"%4\",\"%IN%\"]}\r\n")
	} else {
		mmWrite(t, filepath.Join(dir, "claude"), "#!/bin/sh\nread IN\necho \"{\\\"tools\\\":[\\\"$1\\\",\\\"$2\\\",\\\"$3\\\",\\\"$4\\\",\\\"$IN\\\"]}\"\n")
		os.Chmod(filepath.Join(dir, "claude"), 0o755)
	}
	t.Setenv("PATH", dir)
	out, err := probeTools(dir)
	if err != nil || strings.TrimSpace(string(out)) != `{"tools":["-p","--output-format","stream-json","--verbose","ok"]}` {
		t.Fatalf("the headless request: %v %q", err, out)
	}
}

// SPEC W9: candidates, the quiet write, the start block line, apply, restore, refresh, uninstall and -extras.
func TestToolPruning(t *testing.T) {
	root, home, proj := icRoot(t)
	oldActive := activeHome
	t.Cleanup(func() { activeHome = oldActive })
	activeHome = home
	exInstall(t, home, proj, "-extras", "prune")
	ppReload(t, home)
	local := filepath.Join(proj, ".claude", "settings.local.json")
	if *cfg.ToolPrune != "propose" || cfg.Prune.Settings != local {
		t.Fatalf("install -extras prune: %v %+v", cfg.ToolPrune, cfg.Prune)
	}
	projects, dbPath := filepath.Join(root, "claude", "projects"), filepath.Join(home, "trace.db")
	pdir := filepath.Join(projects, folderName(proj))
	oldClock, oldProbe := clockNow, probeTools
	t.Cleanup(func() { clockNow, probeTools = oldClock, oldProbe })
	day := time.Date(2026, 11, 30, 12, 0, 0, 0, time.Local)
	clockNow = func() time.Time { return day }

	// refresh records the tools of the headless request's init event
	probeTools = func(dir string) ([]byte, error) {
		if dir != proj {
			t.Errorf("refresh ran in %s", dir)
		}
		return []byte(`{"type":"system","subtype":"hook_started"}` + "\n" + `{"type":"system","subtype":"init","tools":["Agent","Bash","Glob","Grep","Read","Skill"]}` + "\n" + `{"type":"result"}` + "\n"), nil
	}
	if out, err := icRun(t, false, "", "tools", "refresh", "-home", home); err != nil || !strings.Contains(out, "6 tools") {
		t.Fatalf("refresh: %v\n%s", err, out)
	}
	ppReload(t, home)
	if !slices.Equal(cfg.Prune.Catalog, []string{"Agent", "Bash", "Glob", "Grep", "Read", "Skill"}) {
		t.Fatalf("refresh recorded %v", cfg.Prune.Catalog)
	}
	good := probeTools
	probeTools = func(string) ([]byte, error) { return nil, errors.New("no claude") }
	if _, err := icRun(t, false, "", "tools", "refresh", "-home", home); err == nil || !strings.Contains(err.Error(), "no claude") {
		t.Fatalf("a failed refresh: %v", err)
	}
	probeTools = good
	if _, err := icRun(t, false, "", "tools", "list", "-home", home); err == nil || !strings.Contains(err.Error(), "refresh, apply") {
		t.Fatalf("tools with an unknown subcommand: %v", err)
	}

	defd := []string{"CronCreate", "CronDelete", "EnterPlanMode", "ExitPlanMode", "Monitor", "NotebookEdit", "TaskStop", "WebFetch", "WebSearch", "mcp__x__y"}
	mmWrite(t, filepath.Join(root, "claude", "agents", "helper.md"), "---\nname: helper\ntools: Read, WebSearch\n---\nhelps\n")
	mmWrite(t, filepath.Join(proj, ".claude", "skills", "s", "SKILL.md"), "---\nname: s\nallowed-tools: Bash(git:*), CronDelete\n---\n")
	ppWrite(t, pdir, proj, ppSession{id: "s1", prompts: 4, commands: []string{"/plan"}, tools: []string{"Glob"}, sub: []string{"TaskStop"}, defd: defd})
	ppImport(t, dbPath, projects)
	if got := ppCandidates(t, dbPath, projects); len(got) > 0 {
		t.Fatalf("one session: %v", got)
	}
	ppWrite(t, pdir, proj, ppSession{id: "s2", prompts: 6, commands: []string{"/review"}, defd: defd})
	ppImport(t, dbPath, projects)
	want := []string{"CronCreate", "Grep", "Monitor", "WebFetch"}
	if got := ppCandidates(t, dbPath, projects); !slices.Equal(got, want) {
		t.Fatalf("two sessions, 10 prompts:\n got %v\nwant %v", got, want)
	}
	cfg.ToolPruneMCP = []string{"mcp__x__*"}
	if got := ppCandidates(t, dbPath, projects); !slices.Equal(got, append(slices.Clone(want), "mcp__x__y")) {
		t.Fatalf("an MCP tool named by pattern: %v", got)
	}
	cfg.ToolPruneMCP = nil
	ppWrite(t, pdir, proj, ppSession{id: "s3", prompts: 20, defd: defd})
	ppImport(t, dbPath, projects)
	if got := ppCandidates(t, dbPath, projects); !slices.Equal(got, []string{"CronCreate", "Grep", "Monitor", "NotebookEdit", "WebFetch"}) {
		t.Fatalf("30 prompts: %v", got)
	}
	ppWrite(t, pdir, proj, ppSession{id: "s4", prompts: 1, tools: []string{"NotebookEdit"}})
	ppImport(t, dbPath, projects)
	if got := ppCandidates(t, dbPath, projects); !slices.Equal(got, want) {
		t.Fatalf("NotebookEdit used once: %v", got)
	}
	os.Remove(filepath.Join(pdir, "s4.jsonl")) // Claude Code deletes old transcripts; the store keeps what they used
	if got := ppCandidates(t, dbPath, projects); !slices.Equal(got, want) {
		t.Fatalf("NotebookEdit used in a session whose transcript is gone: %v", got)
	}

	// propose: the line, at most once a day, and nothing written
	ppAge(pdir, 76*time.Minute)
	s := exSettings(t, local)
	s["permissions"] = map[string]any{"deny": []any{"Foo"}}
	b, _ := json.MarshalIndent(s, "", "  ")
	mmWrite(t, local, string(b))
	start := hookInput{SessionID: "new", Cwd: proj, Transcript: filepath.Join(pdir, "new.jsonl")}
	line := "trace: tools unused here: CronCreate, Grep, Monitor, WebFetch. To leave them out of later sessions, Ana runs: trace tools apply\n"
	activeHome = ""
	if got := pruneAtStart(start, projects, dbPath); got != "" {
		t.Fatalf("no home: %q", got)
	}
	activeHome = home
	if got := pruneAtStart(start, projects, dbPath); got != line {
		t.Fatalf("propose:\n got %q\nwant %q", got, line)
	}
	if got := pruneAtStart(start, projects, dbPath); got != "" {
		t.Fatalf("the line again the same day: %q", got)
	}
	day = day.Add(24 * time.Hour)
	if got := pruneAtStart(start, projects, dbPath); got != line {
		t.Fatalf("the next day: %q", got)
	}
	if !slices.Equal(ppDeny(t, local), []string{"Foo"}) || exists(local+".trace-backup") {
		t.Fatalf("propose wrote: %v", ppDeny(t, local))
	}

	// only a person at a terminal approves
	t.Setenv("CLAUDECODE", "1")
	if _, err := icRun(t, true, "", "tools", "apply", "-home", home); err == nil {
		t.Fatal("an agent approved its own tool list")
	}
	t.Setenv("CLAUDECODE", "")
	if _, err := icRun(t, false, "", "tools", "apply", "-home", home); err == nil {
		t.Fatal("apply with no terminal")
	}
	if out, err := icRun(t, true, "", "tools", "apply", "-home", home); err != nil || !strings.Contains(out, "75 minutes") {
		t.Fatalf("apply: %v\n%s", err, out)
	}
	ppReload(t, home)
	if !slices.Equal(cfg.Prune.Approved, want) {
		t.Fatalf("approved %v", cfg.Prune.Approved)
	}

	// the write waits for 75 quiet minutes in the served folders, the starting session's own files aside
	mmWrite(t, filepath.Join(pdir, "new.jsonl"), "{}\n")
	mmWrite(t, filepath.Join(pdir, "new", "subagents", "agent-n.jsonl"), "{}\n")
	for _, recent := range []string{filepath.Join(pdir, "s2.jsonl"), filepath.Join(pdir, "s1", "subagents", "agent-s1.jsonl")} {
		ppAge(pdir, 76*time.Minute)
		at := time.Now().Add(-74 * time.Minute)
		os.Chtimes(recent, at, at)
		os.Chtimes(filepath.Join(pdir, "new.jsonl"), time.Now(), time.Now())
		os.Chtimes(filepath.Join(pdir, "new", "subagents", "agent-n.jsonl"), time.Now(), time.Now())
		pruneAtStart(start, projects, dbPath)
		if !slices.Equal(ppDeny(t, local), []string{"Foo"}) {
			t.Fatalf("written while %s ran 74 minutes ago: %v", recent, ppDeny(t, local))
		}
	}
	ppAge(pdir, 76*time.Minute)
	os.Chtimes(filepath.Join(pdir, "new.jsonl"), time.Now(), time.Now())
	before, _ := os.ReadFile(local)
	wrote := "trace: left out of sessions from the next one: CronCreate, Grep, Monitor, WebFetch. To give them back: trace tools restore\n"
	if got := pruneAtStart(start, projects, dbPath); got != wrote {
		t.Fatalf("the quiet write:\n got %q\nwant %q", got, wrote)
	}
	if got := ppDeny(t, local); !slices.Equal(got, append([]string{"Foo"}, want...)) {
		t.Fatalf("written: %v", got)
	}
	if b, _ := os.ReadFile(local + ".trace-backup"); string(b) != string(before) {
		t.Fatalf("no backup kept of the file before the first write:\n%s", b)
	}
	r := ppRecords(t, home)
	if !slices.Equal(r.Added[local], want) || len(r.Approved) != 0 {
		t.Fatalf("records after the write: %+v", r)
	}
	if hooks := exSettings(t, local)["hooks"]; hooks == nil {
		t.Fatal("the write lost the hooks")
	}

	// restore gives back only TRACE's entries, keeps the backup, and records them as given back
	if out, err := icRun(t, false, "", "tools", "restore", "-home", home, "WebFetch"); err != nil || !strings.Contains(out, "next session") {
		t.Fatalf("restore WebFetch: %v\n%s", err, out)
	}
	ppReload(t, home)
	if got := ppDeny(t, local); !slices.Equal(got, []string{"Foo", "CronCreate", "Grep", "Monitor"}) || !slices.Equal(cfg.Prune.Kept, []string{"WebFetch"}) {
		t.Fatalf("after restore WebFetch: %v %+v", got, cfg.Prune)
	}
	if b, _ := os.ReadFile(local + ".trace-backup"); string(b) != string(before) {
		t.Fatal("restore wrote over the backup")
	}
	// an entry the person deletes is given back too; neither is proposed again
	s = exSettings(t, local)
	s["permissions"] = map[string]any{"deny": []any{"Foo", "CronCreate", "Monitor"}}
	b, _ = json.MarshalIndent(s, "", "  ")
	mmWrite(t, local, string(b))
	if got := ppCandidates(t, dbPath, projects); len(got) != 0 {
		t.Fatalf("given back, yet proposed: %v", got)
	}
	if _, err := icRun(t, true, "", "tools", "apply", "-home", home, "WebFetch"); err != nil {
		t.Fatal(err)
	}
	ppReload(t, home)
	if len(cfg.Prune.Kept) != 0 || !slices.Equal(cfg.Prune.Approved, []string{"WebFetch"}) {
		t.Fatalf("apply WebFetch did not name it back in: %+v", cfg.Prune)
	}
	// the next write records the entry the person deleted as given back
	day = day.Add(24 * time.Hour)
	if got := pruneAtStart(start, projects, dbPath); got != "trace: left out of sessions from the next one: WebFetch. To give them back: trace tools restore\n" {
		t.Fatalf("the write of WebFetch: %q", got)
	}
	if r, got := ppRecords(t, home), ppDeny(t, local); !slices.Equal(got, []string{"Foo", "CronCreate", "Monitor", "WebFetch"}) ||
		!slices.Equal(r.Kept, []string{"Grep"}) || !slices.Equal(r.Added[local], []string{"CronCreate", "Monitor", "WebFetch"}) {
		t.Fatalf("after the person deleted Grep: %v %+v", got, r)
	}
	ppReload(t, home)
	if _, err := icRun(t, false, "", "tools", "restore", "-home", home); err != nil {
		t.Fatal(err)
	}
	if got := ppDeny(t, local); !slices.Equal(got, []string{"Foo"}) {
		t.Fatalf("restore of every tool: %v", got)
	}

	// while another trace holds the lock nothing is written, and restore says to run again; a write that would add
	// nothing leaves the settings file as it is
	if _, err := icRun(t, true, "", "tools", "apply", "-home", home, "Foo"); err != nil {
		t.Fatal(err)
	}
	ppReload(t, home)
	held, err := tryLock(filepath.Join(home, "tools.lock"))
	if err != nil || held == nil {
		t.Fatalf("lock: %v", err)
	}
	before, _ = os.ReadFile(local)
	pruneAtStart(start, projects, dbPath)
	if _, err := icRun(t, false, "", "tools", "restore", "-home", home); err == nil || !strings.Contains(err.Error(), "run again") {
		t.Fatalf("restore while the lock is held: %v", err)
	}
	if r := ppRecords(t, home); !slices.Equal(r.Approved, []string{"Foo"}) {
		t.Fatalf("records changed while the lock was held: %+v", r)
	}
	held.Close()
	fi, _ := os.Stat(local)
	if got := pruneAtStart(start, projects, dbPath); got != "" {
		t.Fatalf("approved only what the person denies already: %q", got)
	}
	after, _ := os.ReadFile(local)
	if fi2, _ := os.Stat(local); string(after) != string(before) || !fi2.ModTime().Equal(fi.ModTime()) || len(ppRecords(t, home).Approved) != 0 {
		t.Fatalf("a write that adds nothing: %s %+v", after, ppRecords(t, home))
	}

	// apply, set by hand, writes the candidates when quiet; -extras prune keeps it; uninstall removes only TRACE's
	ppReload(t, home)
	cfg.Prune.Kept = nil
	mmWrite(t, filepath.Join(home, "config.json"), ppConfigWith(t, home, map[string]any{"tool_prune": "apply", "tool_prune_records": cfg.Prune}))
	exInstall(t, home, proj, "-extras", "prune")
	ppReload(t, home)
	if *cfg.ToolPrune != "apply" {
		t.Fatalf("-extras prune replaced apply with %q", *cfg.ToolPrune)
	}
	ppAge(pdir, 76*time.Minute)
	firstNudge(filepath.Join(home, "nudge"), "tools", day.Format("2006-01-02")) // the day's line already shown
	if got := pruneAtStart(start, projects, dbPath); !strings.HasPrefix(got, "trace: left out of sessions from the next one: ") {
		t.Fatalf("apply mode: %q", got)
	}
	if got := ppDeny(t, local); len(got) < 2 || got[0] != "Foo" {
		t.Fatalf("apply mode wrote %v", got)
	}
	exInstall(t, home, proj, "uninstall")
	if got := ppDeny(t, local); !slices.Equal(got, []string{"Foo"}) || len(ppRecords(t, home).Added) != 0 {
		t.Fatalf("uninstall: %v %+v", got, ppRecords(t, home))
	}

	// turning prune off takes TRACE's entries out
	exInstall(t, home, proj, "-extras", "prune")
	ppReload(t, home)
	ppAge(pdir, 76*time.Minute)
	mmWrite(t, filepath.Join(home, "config.json"), ppConfigWith(t, home, map[string]any{"tool_prune": "apply"}))
	ppReload(t, home)
	pruneAtStart(start, projects, dbPath)
	if len(ppDeny(t, local)) < 2 {
		t.Fatal("nothing written to turn off")
	}
	exInstall(t, home, proj, "-extras", "none")
	if got, c := ppDeny(t, local), icConfig(t, home); !slices.Equal(got, []string{"Foo"}) || c["tool_prune"] != "off" {
		t.Fatalf("prune off: %v %v", got, c["tool_prune"])
	}
	ppReload(t, home)
	if got := pruneAtStart(start, projects, dbPath); got != "" {
		t.Fatalf("prune off, at start: %q", got)
	}
	if _, err := icRun(t, true, "", "tools", "restore", "-home", home); err == nil || !strings.Contains(err.Error(), "prune is not on") {
		t.Fatalf("tools with prune off: %v", err)
	}

	// the start block carries the line; a tool the person denies already is not proposed
	exInstall(t, home, proj, "-extras", "prune")
	ppReload(t, home)
	s = exSettings(t, local)
	s["permissions"] = map[string]any{"deny": []any{"Foo", "CronCreate"}}
	b, _ = json.MarshalIndent(s, "", "  ")
	mmWrite(t, local, string(b))
	if got := ppCandidates(t, dbPath, projects); slices.Contains(got, "CronCreate") || len(got) == 0 {
		t.Fatalf("a tool the person denies: %v", got)
	}
	day = day.Add(48 * time.Hour)
	var w bytes.Buffer
	run := func(db *sql.DB, trigger string) error {
		return runImport(db, projects, "", "", "", string(cfg.Scope), trigger)
	}
	in := hookInput{Event: "SessionStart", Source: "startup", SessionID: "new", Cwd: proj, Transcript: filepath.Join(pdir, "new.jsonl")}
	if err := hook(in, nil, dbPath, "claude-code", projects, run, &w); err != nil || !strings.Contains(w.String(), "trace: tools unused here: ") {
		t.Fatalf("the start block: %v\n%s", err, w.String())
	}

	// with the settings file gone, nothing can be given back
	os.Remove(local)
	if _, err := icRun(t, false, "", "tools", "restore", "-home", home); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("restore with no settings file: %v", err)
	}
}

// ppConfigWith is home's config.json with set's keys replaced.
func ppConfigWith(t *testing.T, home string, set map[string]any) string {
	t.Helper()
	c := icConfig(t, home)
	for k, v := range set {
		c[k] = v
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return string(b)
}
