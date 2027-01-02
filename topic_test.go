package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC D1c: rule text sets or replaces the reading of a record in force; the agent is told to add one to every record.
func TestRuleTextSetsTheReading(t *testing.T) {
	root := ruleRoot(t)
	tkTrace(t, root, "rule", "add", "-quote", "trabajamos TDD y SDD")
	if out := tkTrace(t, root, "rule", "text", "-text", "cómo se escribe el código", "1"); !strings.Contains(out, "rule 1") {
		t.Fatalf("text: %q", out)
	}
	if list := tkTrace(t, root, "rule", "list"); !strings.Contains(list, `(the agent's reading: "cómo se escribe el código")`) {
		t.Errorf("list: %q", list)
	}
	tkTrace(t, root, "rule", "text", "-text", "cómo se desarrolla", "1")
	if list := tkTrace(t, root, "rule", "list"); !strings.Contains(list, `"cómo se desarrolla"`) || strings.Contains(list, "se escribe") {
		t.Errorf("replaced: %q", list)
	}
	for _, args := range [][]string{{"-text", "x", "9"}, {"1"}, {"-text", strings.Repeat("x", 201), "1"}} {
		if _, errOut, code := rdRun(t, root, append([]string{"rule", "text"}, args...)...); code == 0 || errOut == "" {
			t.Errorf("rule text %v: exit %d %q", args, code, errOut)
		}
	}
	tkTrace(t, root, "rule", "drop", "1")
	if _, _, code := rdRun(t, root, "rule", "text", "-text", "otra", "1"); code == 0 {
		t.Error("text on a record out of force")
	}
	var b strings.Builder
	writeRuleInstruction(&b, "Ana")
	if !strings.Contains(b.String(), `-text "<what it is about or decides, in a few words>"`) {
		t.Errorf("instruction: %q", b.String())
	}
}

// SPEC D6a: a message that shares 2 words with a record in force brings it at the prompt, once between compactions;
// one word, or none, brings nothing.
func TestDecidedBeforeAtThePrompt(t *testing.T) {
	smKeepCfg(t)
	cfg.Checks, cfg.Reinject, cfg.Roles = nil, nil, nil
	root := ruleRoot(t)
	tkTrace(t, root, "rule", "add", "-quote", "trabajamos TDD y SDD", "-text", "cómo se escribe el código de TRACE")
	tkTrace(t, root, "rule", "add", "-decision", "-quote", "no depende de git")
	dbPath := filepath.Join(root, "trace", "trace.db")
	prompt := func(text string) string {
		t.Helper()
		var w bytes.Buffer
		if err := ruleHook(hookInput{Event: "UserPromptSubmit", SessionID: "s1", Prompt: text}, "r", "claude-code", dbPath, true, &w); err != nil {
			t.Fatal(err)
		}
		return w.String()
	}
	if got := prompt("dale"); strings.Contains(got, "set before about this") {
		t.Errorf("no shared words: %q", got)
	}
	if got := prompt("TRACE servidor remoto"); strings.Contains(got, "set before about this") { // 3 words, 1 shared (review d2367b8890ee4dd7)
		t.Errorf("one shared word: %q", got)
	}
	got := prompt("el Código de Trace lo escribimos sin tests")
	if !strings.Contains(got, "set before about this") || !strings.Contains(got, "#1 rule") || strings.Contains(got, "#2 ") {
		t.Errorf("two shared words: %q", got)
	}
	if got := prompt("el Código de Trace lo escribimos sin tests"); strings.Contains(got, "#1 rule") { // the same words again
		t.Errorf("shown twice: %q", got)
	}
}


// Task 326: records come only at a message the user typed (the test "the user is back" uses: no hand-back, task
// notice, alarm or scheduled turn) with 3 words or more to match on.
func TestDecidedBeforeOnlyAtTypedMessages(t *testing.T) {
	smKeepCfg(t)
	cfg.Checks, cfg.Reinject, cfg.Roles = nil, nil, nil
	root := ruleRoot(t)
	tkTrace(t, root, "rule", "add", "-quote", "trabajamos TDD y SDD", "-text", "cómo se escribe el código de TRACE")
	dbPath := filepath.Join(root, "trace", "trace.db")
	shown := func(text string) bool {
		t.Helper()
		var w bytes.Buffer
		in := hookInput{Event: "UserPromptSubmit", SessionID: "s-" + text, Prompt: text} // each its own session: shown once each
		if err := ruleHook(in, "r", "claude-code", dbPath, true, &w); err != nil {
			t.Fatal(err)
		}
		return strings.Contains(w.String(), "set before about this")
	}
	for _, text := range []string{
		"<task-notification>trabajamos el código de TRACE</task-notification>",
		"<cross-session-message from=\"x\">trabajamos el código de TRACE</cross-session-message>",
		"el código de TRACE",
	} {
		if shown(text) {
			t.Errorf("records at %q", text)
		}
	}
	if !shown("trabajamos el código de TRACE") {
		t.Error("no records at a typed message of 3 words")
	}
}
