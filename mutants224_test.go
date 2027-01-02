package main

import (
	"bytes"
	"path/filepath"
	"regexp/syntax"
	"slices"
	"strings"
	"testing"
)

// Mutation testing at ff3f33e3b (24/12): what the survivors in clean.go, pretool.go and recall.go showed untested.

// Task 214: only a \" closes with \"; a ' after a backslash, or at the text's start, closes with ' as before.
func TestClosedMarkerQuotes(t *testing.T) {
	for _, s := range []string{`curl -H \'[REDACTED:cookie]' ; MODE=debug show_mode`, `'[REDACTED:cookie]' ; MODE=debug show_mode`} {
		if got := redacted(s); got != s {
			t.Errorf("%q redacted to %q", s, got)
		}
	}
	// a JSON \t ends the argument only in JSON; in plain text \t is glued to the close, the same argument
	if got := redacted(`curl -H '[REDACTED:cookie]'\tMODE=debug`); strings.Contains(got, "MODE") {
		t.Errorf("plain \\t: %q", got)
	}
}

// A (?s) pattern's . consumes a newline too.
func TestStepRuneAnyChar(t *testing.T) {
	re, _ := syntax.Parse(`(?s).`, syntax.Perl)
	prog, _ := syntax.Compile(re.Simplify())
	i := slices.IndexFunc(prog.Inst, func(in syntax.Inst) bool { return in.Op == syntax.InstRuneAny })
	if i < 0 || !stepRune(&prog.Inst[i], '\n') {
		t.Fatalf("no RuneAny step over a newline (%d)", i)
	}
}

// Without a store nothing is about the call.
func TestRulesAboutNoStore(t *testing.T) {
	if got := rulesAbout(nil, "git push", "r", "", func(string, int64) bool { return true }); got != "" {
		t.Errorf("%q", got)
	}
}

// SPEC D6a: only a session's own typed prompt of 3 words or more is matched (task 326).
func TestPromptWordsWhose(t *testing.T) {
	in := hookInput{Event: "UserPromptSubmit", SessionID: "s1", Prompt: "publicar release firmada"}
	if got := promptWords(in, "codex"); len(got) != 3 {
		t.Errorf("three words: %v", got)
	}
	if got := promptWords(hookInput{Event: "UserPromptSubmit", SessionID: "s1", Prompt: "publicar release 2027"}, "codex"); len(got) != 3 {
		t.Errorf("a year is a word, as in matching (task 327): %v", got)
	}
	sub, none, other, two := in, in, in, in
	sub.AgentID, none.SessionID, other.Event, two.Prompt = "a1", "", "Stop", "publicar release"
	for name, in := range map[string]hookInput{"subagent": sub, "no session": none, "other event": other, "two words": two} {
		if got := promptWords(in, "codex"); got != nil {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// SPEC D6a: at most 3 records come at a prompt.
func TestDecidedBeforeAtMostThree(t *testing.T) {
	smKeepCfg(t)
	cfg.Checks, cfg.Reinject, cfg.Roles = nil, nil, nil
	root := ruleRoot(t)
	for _, q := range []string{"dale", "depende de git", "trabajamos TDD y", "acá en más"} {
		tkTrace(t, root, "rule", "add", "-quote", q, "-text", "publicar el release firmado")
	}
	var w bytes.Buffer
	in := hookInput{Event: "UserPromptSubmit", SessionID: "s1", Prompt: "publicar el release firmado"}
	if err := ruleHook(in, "r", "claude-code", filepath.Join(root, "trace", "trace.db"), true, &w); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(w.String(), " rule: "); n != 3 {
		t.Errorf("%d records: %q", n, w.String())
	}
}

// SPEC D6a: a word of 4 letters counts, a common one never; the records sharing most come first, ties in their order.
func TestRecallWordsAndOrder(t *testing.T) {
	if got := recallWords("para casa sol"); len(got) != 1 || !got["casa"] {
		t.Errorf("words %v", got)
	}
	recs := []ruleRecord{{id: 1, quote: "casa verde"}, {id: 2, quote: "casa verde"}, {id: 3, quote: "casa verde lejos"}, {id: 4, quote: "casa"}}
	var ids []int64
	for _, r := range recallHits(recs, map[string]bool{"casa": true, "verde": true, "lejos": true}) {
		ids = append(ids, r.id)
	}
	if !slices.Equal(ids, []int64{3, 1, 2}) {
		t.Errorf("hits %v", ids)
	}
}
