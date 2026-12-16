package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// SPEC E6: the refusal shows the command in the order trace takes it. The three forms agents ran in relay-store
// between 2026-11-24 and 2026-12-06.
func TestFlagAfterWordsShowsTheOrder(t *testing.T) {
	root := t.TempDir()
	h := filepath.ToSlash(filepath.Join(root, "other"))
	hw := shellWord(h) // CI temp paths hold ~ (RUNNER~1), which goes in quotes
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"task", "note", "751", "-home", h, "Cambio de Diego: es el 7/12"},
			"trace task note -home " + hw + " 751 'Cambio de Diego: es el 7/12'"},
		{[]string{"task", "note", "-home", h, "521", "-text", "4/12: duda contestada"},
			"trace task note -home " + hw + " -text '4/12: duda contestada' 521"},
		{[]string{"rule", "-home", h, "add", "-decision", "-quote", "Aparte no nos define eso... it's"},
			"trace rule add -home " + hw + ` -decision -quote 'Aparte no nos define eso... it'\''s'`},
	} {
		_, errOut, code := runTrace(t, root, "", nil, c.args...)
		if code != 2 {
			t.Errorf("%q: exit %d, want 2: %s", c.args, code, errOut)
		}
		if !strings.Contains(errOut, c.want) {
			t.Errorf("%q: the message does not show\n  %s\ngot:\n  %s", c.args, c.want, errOut)
		}
		if exists(filepath.Join(root, "other")) || exists(filepath.Join(root, "trace")) {
			t.Fatalf("%q: a home was created before the refusal", c.args)
		}
	}
}

// SPEC E6: a flag before the command is refused with exit 2 and the line in the order trace takes it, the command
// first; the form an agent ran on 2026-12-14, and the same with no flag after the words.
func TestFlagBeforeCommandShowsTheOrder(t *testing.T) {
	root := t.TempDir()
	h := filepath.ToSlash(filepath.Join(root, "other"))
	hw := shellWord(h)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-home", h, "lesson", "list", "-all"}, "trace lesson list -home " + hw + " -all"},
		{[]string{"-home", h, "stats"}, "trace stats -home " + hw},
		{[]string{"-home", h, "search", "#notes"}, "trace search -home " + hw + " '#notes'"},
		{[]string{"--home=" + h, "task", "note", "-text", "x y", "521"}, "trace task note -home " + hw + " -text 'x y' 521"},
	} {
		_, errOut, code := runTrace(t, root, "", nil, c.args...)
		if code != 2 {
			t.Errorf("%q: exit %d, want 2: %s", c.args, code, errOut)
		}
		if !strings.Contains(errOut, "-home comes before the command") || !strings.Contains(errOut, "in that order it is: "+c.want+"\n") {
			t.Errorf("%q: the message does not show\n  %s\ngot:\n  %s", c.args, c.want, errOut)
		}
		if exists(filepath.Join(root, "other")) || exists(filepath.Join(root, "trace")) {
			t.Fatalf("%q: a home was created before the refusal", c.args)
		}
	}
	// A hook line with the flag first is refused, but exits 0: Claude Code reads exit 2 as "block".
	if _, errOut, code := runTrace(t, root, "", nil, "-home", h, "hook"); code != 0 || !strings.Contains(errOut, "trace hook -home") {
		t.Errorf("-home X hook: exit %d, want 0 with the order shown: %s", code, errOut)
	}
	// A first word that starts with "-" but names no flag stays an unknown command.
	for _, args := range [][]string{{"-foo", "stats"}, {"-foo", "stats", "-all"}} {
		if _, errOut, code := runTrace(t, root, "", nil, args...); code != 1 || !strings.Contains(errOut, `unknown command "-foo"`) {
			t.Errorf("%q: exit %d, want 1 and an unknown command: %s", args, code, errOut)
		}
	}
	// With "--" or a flag missing its value no line is shown: moved, a word could become a flag or a value.
	for _, args := range [][]string{{"-home", h, "--", "task", "drop", "-home", "B", "7"}, {"-all", "task", "drop", "B", "7", "-home"}, {"task", "drop", "B", "7", "-home"}} {
		if _, errOut, code := runTrace(t, root, "", nil, args...); code == 0 || strings.Contains(errOut, "in that order") {
			t.Errorf("%q: exit %d, a retry line was shown: %s", args, code, errOut)
		}
	}
	if exists(filepath.Join(root, "other")) {
		t.Fatalf("a home was created")
	}
}

// SPEC E6: a flag after the words is refused with exit 2, before any home is read or written; a word that only
// starts with "-" stays a word; a hook still exits 0 with nothing on stdout.
func TestFlagAfterWordsRefused(t *testing.T) {
	root := t.TempDir()
	def, other := filepath.Join(root, "trace"), filepath.Join(root, "other")
	for _, c := range []struct {
		flag string
		args []string
	}{
		{"-home", []string{"search", "hello", "-home", other}},
		{"-home", []string{"search", "hello", "--home", other}},
		{"-home", []string{"search", "hello", "-home=" + other}},
		{"-who", []string{"search", "hello", "-who=user"}},
		{"-all", []string{"search", "hello", "world", "-all"}},
		{"-n", []string{"show", "s#1", "-n", "3"}},
		{"-home", []string{"task", "done", "3", "-home", other}},
		{"-decision", []string{"rule", "add", "-quote", "a b c", "x", "-decision"}},
		{"-home", []string{"stats", "foo", "-home", other}},
	} {
		_, errOut, code := runTrace(t, root, "", nil, c.args...)
		if code != 2 {
			t.Errorf("%q: exit %d, want 2: %s", c.args, code, errOut)
		}
		if !strings.Contains(errOut, c.flag) || !strings.Contains(errOut, "before") {
			t.Errorf("%q: the message does not name %s and where it goes: %s", c.args, c.flag, errOut)
		}
		if exists(def) || exists(other) {
			t.Fatalf("%q: a home was created before the refusal", c.args)
		}
	}
	// Words that start with "-" but name no flag, and one quoted word with a space, stay words.
	if _, errOut, code := runTrace(t, root, "", nil, "search", "-projects=", "-history=", "-codex=",
		"hello", "-5%", "-5", "-foo", "-", "-who user", "home=x"); code == 2 {
		t.Errorf("words starting with - were refused: %s", errOut)
	}
	if out, _, code := runTrace(t, root, `{"hook_event_name":"Stop"}`, nil, "hook", "x", "-home", other); code != 0 || out != "" {
		t.Errorf("hook with a flag after a word: exit %d, stdout %q", code, out)
	}
}
