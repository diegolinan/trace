package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// hookInput is the part of the host's hook payload trace reads (Claude Code and Codex share these names).
type hookInput struct {
	Event       string          `json:"hook_event_name"`
	SessionID   string          `json:"session_id"`
	Source      string          `json:"source"` // SessionStart: startup, resume, clear, compact
	Transcript  string          `json:"transcript_path"`
	Cwd         string          `json:"cwd"`
	ToolName    string          `json:"tool_name"`        // PostToolUse
	ToolInput   json.RawMessage `json:"tool_input"`       // PostToolUse
	ToolUseID   string          `json:"tool_use_id"`      // PreToolUse, PostToolUse: repl_… when a script made the call
	AgentID     string          `json:"agent_id"`         // set inside a subagent, whose payload names the parent's transcript
	Prompt      string          `json:"prompt"`           // UserPromptSubmit: what the user typed
	PromptID    string          `json:"prompt_id"`        // UserPromptSubmit, Claude Code: its transcript row's promptId
	StopActive  bool            `json:"stop_hook_active"` // Stop: a stop hook already kept this turn going
	Error       string          `json:"error"`            // PostToolUseFailure: "Exit code <n>\n<output>"
	IsInterrupt bool            `json:"is_interrupt"`     // PostToolUseFailure: the person stopped the call
}

func readHookInput(r io.Reader) hookInput {
	var in hookInput
	// PostToolUse carries the tool's whole result, often megabytes; a cut payload would not decode at all.
	json.NewDecoder(io.LimitReader(r, 256<<20)).Decode(&in) // an unreadable payload still triggers an import
	return in
}

// admitted says whether a hook call belongs to this memory, before anything is imported, opened, run or printed.
// Its cwd is in scope; or, for Claude Code only, its transcript lies inside the configured transcripts folder (projects)
// under a project folder in scope and is this session's own (its session id, or its parent's inside a subagent), so a
// session that cd's elsewhere keeps its memory. A missing or relative cwd, a Codex call
// outside scope, and a transcript anywhere else admit nothing. cwdIn tells the caller whether the cwd itself is in
// scope: checks run commands there, so they need it.
func admitted(in hookInput, host, projects string) (ok, cwdIn bool) {
	// The host always sends a cwd; a payload without it is not trusted with anything.
	if !filepath.IsAbs(in.Cwd) {
		return false, false
	}
	if inScope(in.Cwd, string(cfg.Scope)) {
		return true, true
	}
	return host == "claude-code" && ownTranscriptInScope(in, projects), false
}

// realDir is a folder as the kernel reaches it, every link resolved; false when the kernel cannot reach it.
func realDir(p string) (string, bool) {
	if st, err := os.Stat(p); err != nil || !st.IsDir() { // a file is no folder to pass through (review 715b6bd7c66cddec)
		return "", false
	}
	// absolute before resolving, so a relative root and an absolute transcript compare (publish review
	// trace-032655db405d-e68bee84ad5d); joined by hand, as Abs would clean a ".." by name
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			return "", false
		}
		p = wd + string(filepath.Separator) + p
	}
	r, err := finalPath(p) // junctions too (task 293)
	return r, err == nil
}

// ownTranscriptInScope says whether a Claude Code call's transcript is its session's own and lies in the transcripts
// folder (projects) under a project folder in scope.
func ownTranscriptInScope(in hookInput, projects string) bool {
	if projects == "" || in.Transcript == "" || in.SessionID == "" {
		return false
	}
	// Both as the kernel names them, as the import reads the folder: a ".." only the kernel resolves is not cleaned by
	// name (review 9ace57fb96085b83, task 263); one that cannot be resolved admits nothing.
	// Both are resolved whole, links and junctions included, on every system (task 293): a project folder linked out of
	// the transcripts folder or onto another project is judged where the kernel takes it, and a link elsewhere on one
	// path only (macOS /var) does not set them apart. The transcript's folder, not the file: at a session's start the
	// file may not be written yet.
	root, transcript := projects, in.Transcript
	if runtime.GOOS == "windows" {
		// ".." is by name here, so Abs is the kernel's reading; it puts both on their drive, a drive-less rooted \x
		// and a relative path alike (reviews 0088f56c40983a80, 7de68accedad5258)
		r, rerr := filepath.Abs(root)
		t, terr := filepath.Abs(transcript)
		if rerr != nil || terr != nil {
			return false
		}
		root, transcript = r, t
	}
	i := strings.LastIndexAny(transcript, "/"+string(filepath.Separator))
	if i < 0 { // a bare name is in the working folder (review 7bb35e978e3a513b)
		transcript, i = "./"+transcript, 1
	}
	// not filepath.Dir: it cleans the ".." by name; a file at a root takes the root, never a drive-relative C: (advise
	// trace-293a)
	head := transcript[:i]
	if len(head) <= len(filepath.VolumeName(transcript)) {
		head = transcript[:i+1]
	}
	dir, ok := realDir(head)
	if root, ok = realDir(root); !ok || dir == "" {
		return false
	}
	transcript = filepath.Join(dir, transcript[i+1:])
	// The transcript itself, when written, is a plain file: a link or a junction there could name another session's
	// file or one outside the folder, which a check by name would vouch for (task 293).
	if st, err := os.Lstat(transcript); err == nil && !st.Mode().IsRegular() || err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	// The transcript must be this session's own (or, inside a subagent, its parent's), not a path borrowed from
	// another: told from the path as resolved, so a link to another session's folder is that session's (review
	// 715b6bd7c66cddec).
	if id, _, parent, _ := sessionFor(transcript); id != in.SessionID && parent != in.SessionID {
		return false
	}
	// On an error rel is "", which fails nested below like "." and "..".
	rel, _ := filepath.Rel(filepath.Clean(root), filepath.Clean(transcript))
	if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	project, _, nested := strings.Cut(filepath.ToSlash(rel), "/")
	return nested && inScope(project, string(cfg.Scope))
}

// hook handles one host hook call. Calls admitted refuses get nothing: no import, no store, no output. SessionStart
// (except after a compaction) imports in the foreground, so the session that just ended is stored, then prints
// where it stopped; Claude Code waits for SessionStart hooks before Claude's first reply, not before the prompt box.
// Every other event starts a detached import. host is the agent that called (claude-code or codex); projects is the
// Claude Code transcripts folder in use.
func hook(in hookInput, flags []string, dbPath, host, projects string, run func(*sql.DB, string) error, w io.Writer) error {
	ok, cwdIn := admitted(in, host, projects)
	if !ok {
		return nil
	}
	hookBackup(in, dbPath, flags)
	role, mine := hookRole(in, host)
	// One dispatch for both hosts. What differs is only how output is written: Codex rejects plain stdout on Stop and
	// ignores it on PreCompact (schema.rs, stop.rs, compact.rs, rust-v0.169.0), so it gets context only as JSON, and
	// only on the events that carry it (contextOut).
	switch {
	case contextEvents[in.Event]:
		if !mine {
			return nil
		}
		return contextHook(in, role, host, dbPath, cwdIn, w)
	case in.Event == "SessionStart" && in.Source != "compact":
		return sessionStart(in, flags, dbPath, role, host, projects, mine, run, w)
	}
	return detachedHook(in, flags, dbPath, role, host, mine, w)
}

// contextEvents are the events that import nothing (contextHook).
var contextEvents = map[string]bool{"PostToolUse": true, "UserPromptSubmit": true, "SubagentStart": true, "PreToolUse": true, "PostToolUseFailure": true}

// contextHook answers the events that import nothing: a tool call, before (SPEC C3, D11) or after it, failed (W10), or
// a prompt (an import runs at every Stop) and a subagent's start (the parent's Stop covers it). A prompt starts a turn
// for the loop guard, and a Read that went through is recorded for re-reads (W10, W11).
func contextHook(in hookInput, role, host, dbPath string, cwdIn bool, w io.Writer) error {
	switch in.Event {
	case "SubagentStart":
		return contextOut(w, "SubagentStart", fmt.Sprintf(helperLine, roleLabel(role, "your parent agent"), userName()))
	case "PreToolUse":
		return preToolHook(in, role, dbPath, cwdIn, w)
	case "PostToolUseFailure":
		return contextOut(w, in.Event, loopGuard(in, activeHome))
	case "UserPromptSubmit": // a stalled nudge folder must not spend the prompt's time (SPEC A11a; Codex 4108bf3480fb)
		waitAtMost(time.Until(hookBegan().Add(promptBudget)), func() { markTurn(in, activeHome) })
	case "PostToolUse":
		noteRead(in, activeHome)
	}
	return ruleHook(in, role, host, dbPath, cwdIn, w)
}

// sessionStart imports in the foreground, so the session that just ended is stored, then prints where it stopped. An
// import skipped for the lock starts a detached one, so its request is not left open until the next turn (SPEC Y2a).
func sessionStart(in hookInput, flags []string, dbPath, role, host, projects string, mine bool, run func(*sql.DB, string) error, w io.Writer) error {
	trigger := hookTrigger(in)
	var spawnErr error
	if err := importLocked(dbPath, waitFor(5*time.Second), func(db *sql.DB) error { return run(db, trigger) }); errors.Is(err, errSkipped) {
		spawnErr = spawnImport(flags, trigger)
	} else if err != nil {
		fmt.Fprintln(os.Stderr, "trace: import failed, showing what is stored:", shown(err))
	}
	if err := wakeAlarm(dbPath); err != nil {
		fmt.Fprintln(os.Stderr, "trace: the alarm did not start:", err)
	}
	if !mine {
		return spawnErr
	}
	// the day's first session brings up stopped tasks, as many as the block has room for (SPEC T34a)
	raise := func(room int) string { return raiseStale(dbPath, userName(), clockNow(), room) }
	if hookOtherStore { // its commands would reach the home's store, not this one (review 357661abfef89fb9)
		raise = nil
	}
	return errors.Join(spawnErr, startBlock(in, dbPath, role, host, projects, raise, w))
}

// detachedHook starts a detached import for Stop, SessionEnd, Interrupt (Codex only), PreCompact and the
// SessionStart after a compaction, and prints only what those last two carry: the summary steer and the rule card.
// A Stop may also hold the turn for a task not told (SPEC A8).
func detachedHook(in hookInput, flags []string, dbPath, role, host string, mine bool, w io.Writer) error {
	err := spawnImport(flags, hookTrigger(in))
	if !mine {
		return err
	}
	switch {
	case in.Event == "PreCompact" && host != "codex": // Codex drops PreCompact stdout, and its hooks.json gets no PreCompact
		forgetReads(in, activeHome) // the text read before is gone from context now (SPEC W11)
		fmt.Fprintf(w, compactSteer, userName())
	case in.Event == "SessionStart":
		return errors.Join(err, compactCard(in, dbPath, role, host, w))
	case in.Event == "Stop":
		return errors.Join(err, holdStop(in, dbPath, host, w))
	}
	return err
}

// hookTrigger names an import by the hook that started it, and which session fired it, so a hook that misfires can
// be traced.
func hookTrigger(in hookInput) string {
	trigger := "hook"
	if in.Event != "" {
		trigger = "hook:" + in.Event
	}
	if in.Source != "" {
		trigger += ":" + in.Source
	}
	if in.SessionID != "" {
		trigger += " " + short(in.SessionID)
	}
	return trigger
}

// hookRole is the calling session's role, and whether this memory speaks to it (a role of its own). An excluded
// folder (I4) is spoken to all the same: exclusion only keeps it out of what other sessions recall (SPEC I17).
// A Codex payload names no Claude transcript folder, so the fallback is the folder itself, the role the importer
// gives a Codex thread (projectRole of its cwd).
func hookRole(in hookInput, host string) (role string, mine bool) {
	_, role, _, _ = sessionFor(in.Transcript)
	if host == "codex" {
		role = roleFor(in.Cwd, projectRole(in.Cwd))
	} else if in.Cwd != "" {
		role = roleFor(in.Cwd, role)
	}
	return role, ours(role)
}

// compactCard prints, after a compaction, the net that asks about rules not recorded (SPEC D7), the open tasks with a
// note (T27), then the rule card when re-injection is on and the day is not withheld: the host reloads the instruction
// files then, but not the user's rules from conversation. The card's budget shrinks so the whole stays under hookLimit.
func compactCard(in hookInput, dbPath, role, host string, w io.Writer) error {
	db, _ := openReadOnly(dbPath)
	text := nowLine() + compactNet(db, in.SessionID) + compactNotes(db, in.Cwd)
	if room := hookLimit - len(text) - cardFrame(); cfg.Reinject != nil && !withheld(clockNow()) && room > 0 {
		var how strings.Builder // the card leaves out how to record; a compaction may have dropped the start block's (SPEC D4)
		writeRuleInstruction(&how, userName())
		card, _ := sessionCard(db, in.Cwd, in.Transcript, role, host, min(reinjectBudget(), room))
		if card != "" && len(text)+len(card)+how.Len() <= hookLimit {
			card += how.String()
		}
		text += card
	}
	if db != nil {
		db.Close()
	}
	if text == "" {
		return nil
	}
	if host == "codex" {
		return contextOut(w, "SessionStart", text)
	}
	_, err := fmt.Fprint(w, text)
	return err
}

// startBlock prints where the last session stopped; for Claude Code it ends with what W9 proposed or wrote. Codex reads
// SessionStart context from JSON on stdout (hooks/src/schema.rs, rust-v0.169.0); never continue:false.
func startBlock(in hookInput, dbPath, role, host, projects string, raise func(room int) string, w io.Writer) error {
	db, err := openReadOnly(dbPath)
	if err != nil {
		return err // raise not called: nothing marked (advise trace-283c)
	}
	defer db.Close()
	if host != "codex" {
		return hookBlockWithTop(db, in.SessionID, in.Source, role, host, in.Cwd, raise, pruneAtStart(in, projects, dbPath), w)
	}
	var buf strings.Builder
	if err := hookBlockWithTop(db, in.SessionID, in.Source, role, host, in.Cwd, raise, "", &buf); err != nil {
		return err // on Codex the block is built before raise: nothing marked
	}
	return contextOut(w, "SessionStart", buf.String())
}

// contextOut writes text as hookSpecificOutput.additionalContext of event, the shape both hosts read on SessionStart,
// SubagentStart, UserPromptSubmit and PostToolUse; Codex rejects any other field there. Empty text writes nothing.
func contextOut(w io.Writer, event, text string) error {
	if text == "" {
		return nil
	}
	return json.NewEncoder(w).Encode(map[string]any{"hookSpecificOutput": map[string]string{
		"hookEventName": event, "additionalContext": text}})
}

// helperLine reaches every subagent through SubagentStart (subagents get no SessionStart context). They load the
// same role files and memory as their parent, so without it they take themselves for that agent.
const helperLine = "You are a helper agent started by %[1]s, not %[1]s itself. The role files and memory you loaded describe %[1]s, not you. " +
	"Do the task you were given and return the result. Do not commit, push, fast-forward main, write %[1]s's memory, record rules with trace rule add, or message %[2]s or other agents unless the task says so. " +
	"Do not record lessons with trace lesson add or task notes with trace task note either: report what you found out by testing, " +
	"and where results live, to the agent that launched you."

// compactSteer is PreCompact stdout, which Claude Code appends to its summary prompt under "Additional
// Instructions:" (2.1.322 strings). It steers the summary only, never reaches the model afterwards, and the user
// sees it on screen (#101309). Fixed text, so it cannot grow (#101057: 2.2 MB of output thrashed autocompact).
// Codex ignores it. Rules from compact-plus (open work as fact) and vectr (specific statements).
const compactSteer = `trace, for this summary:
- Quote %s's corrections, rejections and approvals word for word, in their language, with what each applies to. Never paraphrase them.
- Keep every commit SHA, file path and issue or ticket id exactly.
- State open work as facts (done, not done, decided), never as orders for the next step.
- Give specific statements (the command, the flag, the path), not a list of topics.
- Mark any claim of success that has no passing tool result as unverified.
- Keep, for each piece of work, open or finished, exactly where its result or state lives (path, id, URL, system) and whether it is done.
`

// spawnImport starts a detached copy of trace that imports, and returns at once. Used for Stop, PreCompact and
// SessionEnd, so nothing waits on it: SessionEnd gets 1.5 s in Claude Code and 1-3 s in Codex, a Codex hook timeout kills the hook's whole process tree, and a
// minimal SessionEnd fired 21/21 where a heavy one fired about half (#98075).
// flags are this call's own flags, passed on to the import unchanged. A variable so tests do not start the test binary.
var spawnImport = startImport

func startImport(flags []string, trigger string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Not released or waited for: the hook exits right after, and the system frees the handle then.
	return startDetached(exec.Command(exe, append(append([]string{"import"}, flags...), "-trigger", trigger)...))
}
