package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
)

// SPEC W9: tools the served folders never use are proposed for, or written to, the settings file's permissions.deny.
// Ported from TokenEconomizer (https://github.com/microsoft/TokenEconomizer, MIT), changed as the SPEC says.

// pruneRecords is config.json's tool_prune_records: the settings file the hooks go to, the tools `trace tools refresh`
// found, the tools approved and given back, and each deny entry TRACE added, by settings file.
type pruneRecords struct {
	Settings string              `json:"settings,omitempty"`
	Catalog  []string            `json:"catalog,omitempty"`
	Approved []string            `json:"approved,omitempty"`
	Kept     []string            `json:"kept,omitempty"`
	Added    map[string][]string `json:"added,omitempty"`
}

// pruneProtected are never proposed: Diego's list (2026-11-30).
var pruneProtected = []string{"Bash", "PowerShell", "Read", "Edit", "Write", "Agent", "AskUserQuestion", "ToolSearch", "SendMessage"}

const (
	pruneQuiet   = 75 * time.Minute // a margin over the 1-hour cache lifetime
	proposeLine  = "trace: tools unused here: %s. To leave them out of later sessions, %s runs: trace tools apply\n"
	prunedLine   = "trace: left out of sessions from the next one: %s. To give them back: trace tools restore\n"
	notPruneHint = "the optional part prune is not on: install with -extras and prune among its words first; nothing done"
)

// probeTools runs one headless request in dir and returns its stream-json lines; tests replace it.
var probeTools = func(dir string) ([]byte, error) {
	cmd := exec.Command("claude", "-p", "--output-format", "stream-json", "--verbose")
	cmd.Dir, cmd.Stdin = dir, strings.NewReader("ok")
	return cmd.Output()
}

func pruneOn(c config) bool {
	return c.ToolPrune != nil && (*c.ToolPrune == "propose" || *c.ToolPrune == "apply")
}

// enoughEvidence: ported from TokenEconomizer's enough_evidence (plugin/fold.py:143-152, defaults
// plugin/config.py:195-198), changed: the defaults written in. A risky tool needs 3 times the prompts and sessions.
func enoughEvidence(sessions, prompts int, risky bool) bool {
	k := 1
	if risky {
		k = 3
	}
	return sessions >= 2 && prompts >= 10*k || sessions >= 5*k
}

// servedScope is the scope of the folders a settings file serves: its project for a settings.local.json, else the
// memory's scope.
func servedScope(settings string) string {
	if filepath.Base(settings) == "settings.local.json" {
		return settingsFolder(settings)
	}
	return string(cfg.Scope)
}

// settingsFolder is the folder a settings file belongs to: the project of a settings.local.json, the home folder of
// the user settings.
func settingsFolder(settings string) string { return filepath.Dir(filepath.Dir(settings)) }

// pruneCandidates are the tools, sorted, that the served folders' sessions could call and never did, with enough
// evidence, not protected, not given back and not already left out (SPEC W9).
func pruneCandidates(db *sql.DB, projects string) []string {
	use, scope := storeUse(db), servedScope(cfg.Prune.Settings)
	sessions, prompts := map[string]int{}, map[string]int{}
	listed := mainSessions(projects, scope)
	for id, deferred := range listed {
		for _, t := range union(cfg.Prune.Catalog, deferred) {
			sessions[t]++
			prompts[t] += use[id].prompts
		}
	}
	used, skip := usedIn(use, listed, scope), notProposed()
	var out []string
	for t, n := range sessions {
		if !used[t] && !skip[t] && mcpNamed(t) && enoughEvidence(n, prompts[t], t == "NotebookEdit") {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return out
}

// usedIn are the tools used by the stored sessions in scope, those whose transcript Claude Code has since deleted
// included, and by the sessions listed.
func usedIn(use map[string]sessionUse, listed map[string][]string, scope string) map[string]bool {
	used := map[string]bool{}
	for id, u := range use {
		if _, ok := listed[id]; ok || inScope(u.cwd, scope) {
			maps.Copy(used, u.tools)
		}
	}
	return used
}

// notProposed are the protected tools, those given back (an entry TRACE added and the person deleted is given back
// too), and those the settings file already denies.
func notProposed() map[string]bool {
	skip := protectedTools()
	s, _, _ := readSettings(cfg.Prune.Settings)
	for _, t := range rules(s, "deny") {
		skip[fmt.Sprint(t)] = true
	}
	for _, t := range union(cfg.Prune.Kept, cfg.Prune.Added[cfg.Prune.Settings]) {
		skip[t] = true
	}
	return skip
}

// sessionUse is what the store holds of one main session and its subagents: its folder, typed prompts and the tools
// used.
type sessionUse struct {
	cwd     string
	prompts int
	tools   map[string]bool
}

// storeUse reads, per main session, its folder, its typed prompts and the tools it and its subagents called; a typed
// /command counts as Skill used, and /plan or either plan tool as both plan tools used.
func storeUse(db *sql.DB) map[string]sessionUse {
	out := map[string]sessionUse{}
	rows, err := db.Query(`select coalesce(s.parent_id, s.id), coalesce(m.cwd, ''), s.parent_id is null, e.kind, coalesce(e.tool_name, ''),
		case when e.kind = 'command' then coalesce(e.text, '') like '%<command-name>/plan</command-name>%' else 0 end, count(*)
		from event e join session s on s.id = e.session_id left join session m on m.id = coalesce(s.parent_id, s.id)
		where e.kind in ('prompt', 'suggestion', 'command', 'tool_call') group by 1, 2, 3, 4, 5, 6`)
	for err == nil && rows.Next() { // Next closes the rows when it returns false
		var id, cwd, kind, tool string
		var main, plan bool
		var n int
		rows.Scan(&id, &cwd, &main, &kind, &tool, &plan, &n)
		u := out[id]
		u.cwd = cwd
		if u.tools == nil {
			u.tools = map[string]bool{}
		}
		u.prompts += useOf(u.tools, kind, tool, main, plan, n)
		out[id] = u
	}
	return out
}

// useOf marks in tools what one group of events used, and returns the typed prompts it holds.
func useOf(tools map[string]bool, kind, tool string, main, plan bool, n int) int {
	switch {
	case kind == "command":
		tools["Skill"] = true
	case kind == "tool_call":
		tools[tool] = true
		plan = tool == "EnterPlanMode" || tool == "ExitPlanMode"
	case main:
		return n
	}
	if plan {
		tools["EnterPlanMode"], tools["ExitPlanMode"] = true, true
	}
	return 0
}

// mainSessions are the main transcripts in the served folders, by session id, with the deferred tools each lists.
func mainSessions(projects, scope string) map[string][]string {
	files, _, _ := transcriptFiles(projects, scope)
	out := map[string][]string{}
	for _, f := range files {
		if id, _, parent, _ := sessionFor(f); parent == "" {
			out[id] = deferredTools(f)
		}
	}
	return out
}

// deferredTools are the tools a transcript's deferred_tools_delta attachments list in its first 256 KB. Ported from
// TokenEconomizer's claude_deferred_tools (trace/claude.py:366-381, MIT), changed: only the first 256 KB is read.
func deferredTools(transcript string) []string {
	f, err := os.Open(transcript)
	if err != nil {
		return nil
	}
	defer f.Close()
	names := map[string]bool{}
	head, _ := io.ReadAll(io.LimitReader(f, 256<<10))
	for _, line := range bytes.Split(head, []byte("\n")) {
		var r struct {
			Attachment struct {
				Type                     string
				AddedNames, RemovedNames []string
			}
		}
		if json.Unmarshal(line, &r) != nil || r.Attachment.Type != "deferred_tools_delta" {
			continue
		}
		for _, n := range r.Attachment.AddedNames {
			names[n] = true
		}
		for _, n := range r.Attachment.RemovedNames {
			delete(names, n)
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// protectedTools are pruneProtected and the tools named on the tools: line of an agent file or the allowed-tools: line
// of a skill, in Claude Code's folder and beside the settings file.
func protectedTools() map[string]bool {
	out := map[string]bool{}
	for _, t := range pruneProtected {
		out[t] = true
	}
	// the settings file's folder as the kernel names it, no lexical clean of a ".." (review 9f5283c2fdf5a301)
	beside := profileDir(cfg.Prune.Settings)
	if dotDotKept(beside) {
		beside = beside[:strings.LastIndex(beside, "/")]
	} else {
		beside = filepath.Dir(beside)
	}
	for _, root := range []string{profileDir(claudeDir()), beside} {
		// the folders read as folders, no pattern and no lexical clean of a ..: a folder's own [ stays itself and no
		// parent is listed (task 292, publish review trace-95120eae8984-4f96ed85f98b)
		var files []string
		agents, _ := os.ReadDir(under(root, "agents"))
		for _, d := range agents {
			if strings.HasSuffix(d.Name(), ".md") {
				files = append(files, under(root, "agents/"+d.Name()))
			}
		}
		skills, _ := os.ReadDir(under(root, "skills"))
		for _, d := range skills {
			if d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
				files = append(files, under(root, "skills/"+d.Name()+"/SKILL.md"))
			}
		}
		for _, f := range files {
			for _, t := range declaredTools(f) {
				out[t] = true
			}
		}
	}
	return out
}

// declaredTools are the names on a file's tools: or allowed-tools: line, each cut at its "(".
func declaredTools(file string) []string {
	b, _ := os.ReadFile(file)
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		list, ok := strings.CutPrefix(line, "tools:")
		if !ok {
			list, ok = strings.CutPrefix(line, "allowed-tools:")
		}
		if !ok {
			continue
		}
		for _, f := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' || r == '[' || r == ']' || r == '"' }) {
			name, _, _ := strings.Cut(f, "(")
			out = append(out, name)
		}
	}
	return out
}

// mcpNamed says whether a tool may be proposed as far as MCP goes: any tool that is not an MCP tool, and an MCP tool the
// person named, or matched by a * pattern, in tool_prune_mcp.
func mcpNamed(tool string) bool {
	if !strings.HasPrefix(tool, "mcp__") {
		return true
	}
	return slices.ContainsFunc(cfg.ToolPruneMCP, func(p string) bool { ok, _ := path.Match(p, tool); return ok })
}

// pruneAtStart is the start block's W9 line: what it left out of later sessions, when it wrote; else, once a day, the
// candidates. It writes (the candidates with apply, else what the person approved) only when the served folders have
// been quiet for 75 minutes, the starting session's own files aside.
func pruneAtStart(in hookInput, projects, dbPath string) string {
	if !pruneOn(cfg) || activeHome == "" || cfg.Prune.Settings == "" {
		return ""
	}
	// The candidates cost a pass over the store (about 1 s on a 1 GB one), so only when they are needed: for the day's
	// line, or for apply.
	dir, day := filepath.Join(activeHome, "nudge"), clockNow().Format("2006-01-02")
	var cands []string
	if _, err := os.Stat(nudgeFile(dir, "tools", day)); err != nil || *cfg.ToolPrune == "apply" {
		cands = candidatesIn(dbPath, projects)
	}
	if wrote := pruneWhenQuiet(in.SessionID, projects, cands); len(wrote) > 0 {
		return fmt.Sprintf(prunedLine, nameList(wrote))
	}
	if len(cands) > 0 && firstNudge(dir, "tools", day) {
		return fmt.Sprintf(proposeLine, nameList(cands), userName())
	}
	return ""
}

// nameList is tools joined by commas, at most 10 of them, so the start block's line stays short.
func nameList(tools []string) string {
	if len(tools) > 10 {
		return strings.Join(tools[:10], ", ") + fmt.Sprintf(" and %d more", len(tools)-10)
	}
	return strings.Join(tools, ", ")
}

// candidatesIn are pruneCandidates from the store at dbPath; none when it cannot be opened.
func candidatesIn(dbPath, projects string) []string {
	db, err := openReadOnly(dbPath)
	if err != nil {
		return nil
	}
	defer db.Close()
	return pruneCandidates(db, projects)
}

// pruneWhenQuiet writes, once the served folders are quiet, what is to be left out: the approved tools, and with apply
// the candidates. It returns the tools it added.
func pruneWhenQuiet(session, projects string, cands []string) []string {
	want := cfg.Prune.Approved
	if *cfg.ToolPrune == "apply" {
		want = union(want, cands)
	}
	if len(want) == 0 || !quiet(projects, session) {
		return nil
	}
	wrote, _ := writePrune(want)
	return wrote
}

// quiet says whether no transcript in the served folders, other than the session's own and its subagents', was
// written in the last 75 minutes, each file by its own modification time.
func quiet(projects, session string) bool {
	files, _, err := transcriptFiles(projects, servedScope(cfg.Prune.Settings))
	if err != nil { // a folder it cannot read may hold a live session
		return false
	}
	for _, f := range files {
		id, _, parent, _ := sessionFor(f)
		if fi, err := os.Stat(f); id != session && parent != session && err == nil && time.Since(fi.ModTime()) < pruneQuiet {
			return false
		}
	}
	return true
}

// writePrune adds tools to the settings file's deny list and records those it added; entries TRACE added that the
// person deleted are recorded as given back. It returns the tools it added.
func writePrune(tools []string) ([]string, error) {
	var wrote []string
	err := changeSettings(func(settings map[string]any, rec *pruneRecords) {
		deny := rules(settings, "deny")
		mine, gone := splitPresent(rec.Added[rec.Settings], deny)
		for _, t := range tools {
			if !slices.Contains(deny, any(t)) {
				addEntry(settings, "deny:"+t, 0)
				wrote, mine = append(wrote, t), append(mine, t)
			}
		}
		rec.Kept, rec.Approved = union(rec.Kept, gone), nil
		rec.Added[rec.Settings] = mine
	})
	return wrote, err
}

// splitPresent splits tools into those in the list and those not.
func splitPresent(tools []string, list []any) (in, out []string) {
	for _, t := range tools {
		if slices.Contains(list, any(t)) {
			in = append(in, t)
		} else {
			out = append(out, t)
		}
	}
	return in, out
}

// changeSettings runs change on the recorded settings file and a copy of the records, under the tools lock, then
// writes config.json and the settings file, putting config.json back when the settings cannot be written. The
// person's .trace-backup is never written over.
func changeSettings(change func(map[string]any, *pruneRecords)) error {
	lock, err := tryLock(filepath.Join(activeHome, "tools.lock"))
	if lock == nil {
		return errors.Join(err, errors.New("another trace is changing the tools left out; run again"))
	}
	defer lock.Close()
	p := cfg.Prune.Settings
	settings, old, err := readSettings(p)
	if err != nil || old == nil {
		return errors.Join(err, errors.New(p+" is missing"))
	}
	rec := cfg.Prune
	rec.Added = maps.Clone(rec.Added)
	if rec.Added == nil {
		rec.Added = map[string][]string{}
	}
	before := normalize(settings)
	change(settings, &rec)
	if len(rec.Added[p]) == 0 {
		delete(rec.Added, p)
	}
	plan, err := saveRecords(rec)
	if err != nil || reflect.DeepEqual(before, normalize(settings)) {
		return err
	}
	if err := writeKeepingBackup(p, old, settings); err != nil {
		plan.undo()
		return err
	}
	return nil
}

// writeKeepingBackup writes settings over the file at p, which held old; the file is copied to .trace-backup only when
// there is no backup yet, so the person's pre-TRACE one is never written over.
func writeKeepingBackup(p string, old []byte, settings map[string]any) error {
	out, _ := json.MarshalIndent(settings, "", "  ")
	backup := p + ".trace-backup"
	if _, err := os.Stat(backup); err == nil {
		backup = ""
	}
	return writeChecked(p, string(old), true, string(append(out, '\n')), backup)
}

// saveRecords writes rec as config.json's tool_prune_records and returns the plan, to undo it.
func saveRecords(rec pruneRecords) (filePlan, error) {
	plan, err := planConfig(activeHome, map[string]any{"tool_prune_records": rec})
	if err == nil && plan.changed() {
		err = plan.write()
	}
	if err == nil {
		cfg.Prune = rec
	}
	return plan, err
}

// union is a and b without repeats, in order.
func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// dropPruned takes out of settings the deny entries W9 recorded adding to it, on uninstall or with prune off.
func dropPruned(settings map[string]any, path string, c config, on bool) {
	if on && pruneOn(c) {
		return
	}
	for _, t := range c.Prune.Added[path] {
		dropEntry(settings, "deny:"+t, 0)
	}
}

// cmdTools is `trace tools refresh`, `trace tools apply [<tool>...]` and `trace tools restore [<tool>...]` (SPEC W9).
func cmdTools(o opts) error {
	run := map[string]func(opts, []string) error{"refresh": toolsRefresh, "apply": toolsApply, "restore": toolsRestore}[first(o.args)]
	if run == nil {
		return usageError{errors.New("tools needs refresh, apply [<tool>...] or restore [<tool>...]")}
	}
	if !pruneOn(cfg) || cfg.Prune.Settings == "" {
		return errors.New(notPruneHint)
	}
	return run(o, o.args[1:])
}

// toolsRefresh records the tools one headless request in the settings file's folder is offered (its init event).
func toolsRefresh(o opts, _ []string) error {
	dir := settingsFolder(cfg.Prune.Settings)
	out, err := probeTools(dir)
	if err != nil {
		return fmt.Errorf("the headless request in %s failed: %w", dir, err)
	}
	var tools []string
	for _, line := range strings.Split(string(out), "\n") {
		var ev struct {
			Type, Subtype string
			Tools         []string
		}
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Type == "system" && ev.Subtype == "init" {
			tools = slices.Sorted(slices.Values(ev.Tools))
		}
	}
	rec := cfg.Prune
	rec.Catalog = tools
	if _, err := saveRecords(rec); err != nil {
		return err
	}
	fmt.Printf("recorded %d tools Claude Code offers in %s\n", len(tools), dir)
	return nil
}

// toolsApply records the person's approval of tools to leave out: the ones named, else the current candidates. Only a
// person at a terminal can give it (SPEC U2).
func toolsApply(o opts, tools []string) error {
	if !person() {
		return fmt.Errorf("only %s, at a terminal, approves the tools to leave out; nothing done", userName())
	}
	if len(tools) == 0 {
		tools = candidatesIn(o.dbPath, o.projects)
	}
	rec := cfg.Prune
	rec.Approved = union(rec.Approved, tools)
	rec.Kept = slices.DeleteFunc(slices.Clone(rec.Kept), func(t string) bool { return slices.Contains(tools, t) })
	if _, err := saveRecords(rec); err != nil {
		return err
	}
	fmt.Printf("approved: %s. They are left out at a session start once no session in %s has run for 75 minutes, from the session after it\n",
		strings.Join(tools, ", "), servedScope(rec.Settings))
	return nil
}

// toolsRestore gives back the tools named, else every one TRACE left out: only TRACE's entries leave the settings file,
// and the tools are recorded as given back.
func toolsRestore(o opts, tools []string) error {
	var back []string
	err := changeSettings(func(settings map[string]any, rec *pruneRecords) {
		mine := rec.Added[rec.Settings]
		back = tools
		if len(back) == 0 {
			back = union(mine, rec.Approved)
		}
		for _, t := range back {
			if slices.Contains(mine, t) {
				dropEntry(settings, "deny:"+t, 0)
			}
		}
		gone := func(t string) bool { return slices.Contains(back, t) }
		rec.Added[rec.Settings] = slices.DeleteFunc(slices.Clone(mine), gone)
		rec.Approved = slices.DeleteFunc(slices.Clone(rec.Approved), gone)
		rec.Kept = union(rec.Kept, back)
	})
	if err != nil {
		return err
	}
	fmt.Printf("given back: %s. They come back from the next session\n", strings.Join(back, ", "))
	return nil
}
