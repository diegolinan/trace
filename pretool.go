package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// shellFunc runs one check command in dir with env added to the process's own.
type shellFunc func(ctx context.Context, dir, cmd string, env ...string) (string, error)

// actionTools are the Claude Code tools that change something, where PreToolUse listens by default (SPEC C5).
const actionTools = "Bash|Edit|Write|MultiEdit|NotebookEdit"

// checksWhen is the checks that run before the tool call (before) or after it.
func checksWhen(cs []check, before bool) []check {
	var out []check
	for _, c := range cs {
		if c.Before == before {
			out = append(out, c)
		}
	}
	return out
}

// preMatcher is PreToolUse's matcher: the tools that change something and those the checks before name.
func preMatcher(cs []check) string {
	if m := checkMatcher(checksWhen(cs, true)); m != "" {
		if m == "*" {
			return m
		}
		return actionTools + "|" + m
	}
	return actionTools
}

// preToolHook answers Claude Code's PreToolUse (SPEC C3, D11, L5, W2, W7, W11): a failing check before the call, or a
// whole re-read of an unchanged file, denies it;
// otherwise any check that could not judge and callNotes reach the agent as context, in the one answer (a second
// JSON object would not be read).
func preToolHook(in hookInput, role, dbPath string, cwdIn bool, w io.Writer) error {
	store := &lazyStore{path: dbPath}
	defer store.close()
	var denied, notes []string
	if cs := checksWhen(cfg.Checks, true); cwdIn && anyCheckApplies(in, cs) {
		denied, notes = checkFindings(store, in, cs, runShell)
	}
	if again := rereadDeny(in, activeHome); again != "" { // SPEC W11
		denied = append(denied, again)
	}
	notes = append(notes, callNotes(in, role, store)...)
	if len(denied) > 0 {
		return json.NewEncoder(w).Encode(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName": "PreToolUse", "permissionDecision": "deny",
			"permissionDecisionReason": clip(strings.Join(append(denied, notes...), "\n\n"), 9500)}})
	}
	return contextOut(w, "PreToolUse", clip(strings.Join(notes, "\n\n"), 9500))
}

// callNotes is what the agent hears about the call besides the checks: for a Read only the hint about a large whole
// read, opening no store (SPEC W7); for any other call the rules and lessons about what it touches and the nudge about
// many model requests (D11, L5, W2).
func callNotes(in hookInput, role string, store *lazyStore) []string {
	var notes []string
	if in.ToolName == "Read" {
		notes = []string{readHint(in, activeHome)}
	} else {
		target, seen := toolTarget(in.ToolInput), firstShow(store.open(), in)
		notes = []string{rulesAbout(store.open(), target, role, in.Cwd, seen), lessonsAbout(store.open(), target, role, in.Cwd, seen), nudge(in, activeHome)}
	}
	return slices.DeleteFunc(notes, func(n string) bool { return n == "" })
}

// firstShow says whether a rule or lesson is to be shown to this session or subagent now, and records it: not when
// it was shown already and the context has not shrunk since (SPEC D11). Without a store everything is shown.
func firstShow(db *sql.DB, in hookInput) func(kind string, id int64) bool {
	return firstShowUntil(context.Background(), db, in)
}

// firstShowUntil is firstShow whose records are not written once cut ends (a prompt's time ran out, SPEC A11a).
func firstShowUntil(cut context.Context, db *sql.DB, in hookInput) func(kind string, id int64) bool {
	ctx := sync.OnceValue(func() int { return contextTokens(in.Transcript, "claude-code") }) // read only when something matches
	return func(kind string, id int64) bool {
		if db == nil || in.SessionID == "" {
			return true
		}
		var last int
		err := db.QueryRow("select ctx_tokens from about_shown where session_id = ? and agent_id = ? and kind = ? and item_id = ?", in.SessionID, in.AgentID, kind, id).Scan(&last)
		if err == nil && ctx() >= last {
			return false
		}
		db.ExecContext(cut, `insert into about_shown(session_id, agent_id, kind, item_id, ctx_tokens) values (?, ?, ?, ?, ?)
			on conflict(session_id, agent_id, kind, item_id) do update set ctx_tokens = excluded.ctx_tokens`, in.SessionID, in.AgentID, kind, id, ctx())
		return true
	}
}

// aboutMatches says whether a record's or lesson's -about regexp matches target, without case; an empty or broken one
// matches nothing.
func aboutMatches(about, target string) bool {
	re, err := regexp.Compile("(?i)" + about)
	return about != "" && err == nil && re.MatchString(target)
}

// rulesAbout is each record in force whose -about matches target and seen lets through, in the block's line, or ""
// (SPEC D11).
func rulesAbout(db *sql.DB, target, role, cwd string, seen func(kind string, id int64) bool) string {
	if db == nil || target == "" {
		return ""
	}
	recs, err := ruleRecords(db, role, cwd)
	if err != nil {
		return ""
	}
	var lines []string
	for _, r := range readRecords(recs) {
		if aboutMatches(r.about, target) && seen("rule", r.id) {
			lines = append(lines, ruleLine(db, r))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return fmt.Sprintf("What %s said about what you are about to do (recorded rules and decisions):\n%s", userName(), strings.Join(lines, "\n"))
}
