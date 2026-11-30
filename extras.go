package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// outputCap is W1's bashOutputMaxChars: past it Claude Code keeps a 2 KB head and the path of the whole output.
const (
	outputCap = 8000
	capKey    = "bashOutputMaxChars"
)

// extraPart is one of SPEC W's optional parts: its -extras word, the question install asks, and the config.json key
// with what a yes and a no save.
type extraPart struct {
	word, key, question string
	yes, no             any
}

var extraParts = []extraPart{
	{"cap", "output_cap", "Cap long shell output in Claude Code's context at 8,000 characters (it keeps the start and the path of the whole output)? (yes/no) ", true, false},
	{"nudge", "nudge_after", "Point out, once per message, when more than 6 model requests ran since your last message? (yes/no) ", 6, 0},
	{"guards", "guards", "Deny in-place edits from the shell (sed -i, perl -pi) and ask before edits to the settings file and config.json? (yes/no) ", true, false},
}

func (p extraPart) answer(yes bool) any {
	if yes {
		return p.yes
	}
	return p.no
}

const extrasHint = "optional parts not installed (no terminal to ask): install again with -extras and any of cap (cap long shell output in context), " +
	"nudge (point out many model requests per message), guards (deny in-place shell edits, ask before settings edits), comma-separated, or none"

// extraAnswers are the config.json keys this install sets for W's parts: every part from -extras; else each part with no
// saved answer, asked at the terminal (a blank answer saves nothing); with no person, none, and it says how (SPEC W5).
func (o opts) extraAnswers(saved config) (map[string]any, error) {
	set := map[string]any{}
	if o.given["extras"] {
		on, err := extrasList(o.extras)
		for _, p := range extraParts {
			set[p.key] = p.answer(on[p.word])
		}
		return set, err
	}
	answered := map[string]bool{"cap": saved.OutputCap != nil, "nudge": saved.NudgeAfter != nil, "guards": saved.Guards != nil}
	open := slices.DeleteFunc(slices.Clone(extraParts), func(p extraPart) bool { return answered[p.word] })
	if len(open) > 0 && !person() {
		fmt.Println(extrasHint)
		return set, nil
	}
	for _, p := range open {
		if a := strings.TrimSpace(ask(p.question)); a != "" {
			set[p.key] = p.answer(saidYes(a))
		}
	}
	return set, nil
}

// saidYes reads a yes-or-no answer: y or yes, in any case; anything else is a no.
func saidYes(answer string) bool {
	a := strings.ToLower(strings.TrimSpace(answer))
	return a == "y" || a == "yes"
}

// extrasList is the parts -extras turns on: words of extraParts, comma-separated, or none.
func extrasList(s string) (map[string]bool, error) {
	on := map[string]bool{}
	if s == "none" {
		return on, nil
	}
	for _, w := range strings.Split(s, ",") {
		w = strings.TrimSpace(w)
		if !slices.ContainsFunc(extraParts, func(p extraPart) bool { return p.word == w }) {
			return nil, fmt.Errorf("-extras takes cap, nudge and guards, comma-separated, or none, not %q; nothing done", w)
		}
		on[w] = true
	}
	return on, nil
}

// planExtras is saved with set's answers, the config install writes the settings with: it still holds the records of
// what install added before, so what is no longer asked for comes out. What install will have added to the settings
// file at path goes in set when it changes (SPEC W1, W4).
func planExtras(saved config, set map[string]any, path, home string) config {
	next := saved
	b, _ := json.Marshal(set)
	json.Unmarshal(b, &next)
	s, _, _ := readSettings(path) // settingsCheck already refused a file that does not parse
	added := maps.Clone(next.Added)
	if added == nil {
		added = map[string][]string{}
	}
	delete(added, path)
	if a := setExtras(s, path, home, next, true); len(a) > 0 {
		added[path] = a
	}
	if !maps.EqualFunc(added, saved.Added, slices.Equal) {
		set["added_to_settings"] = added
	}
	return next
}

// setExtras puts in settings the cap and the guard rules c's answers ask for (none when on is false: uninstall), leaving
// alone what is already there, and takes out what c records install added and is no longer asked for. It returns what
// install has added to this file now (SPEC W1, W4).
func setExtras(settings map[string]any, path, home string, c config, on bool) []string {
	// shortcut: records match the settings path and rule text exactly, so on Windows a -folder or -home typed in another
	// case finds no record and leaves them; compare paths as sameHome does if that bites.
	var added []string
	for i, id := range extraEntries(path, home) {
		if setEntry(settings, id, on && asked(c, i), slices.Contains(c.Added[path], id)) {
			added = append(added, id)
		}
	}
	return added
}

// asked says whether c's answers ask for the i-th of extraEntries: the cap first, then the guard rules.
func asked(c config, i int) bool {
	if i == 0 {
		return isOn(c.OutputCap)
	}
	return isOn(c.Guards)
}

// setEntry adds an entry asked for when it is install's own (mine) or not there yet, saying true: install has added
// it; and it takes out one install added that is no longer asked for.
func setEntry(settings map[string]any, id string, want, mine bool) bool {
	switch {
	case want && (mine || !hasEntry(settings, id)):
		addEntry(settings, id)
		return true
	case mine && !want:
		dropEntry(settings, id)
	}
	return false
}

// extraEntries are what W1 and W4 can put in the settings file at path, in order: the cap key, then the guard rules as
// "<permissions list>:<rule>".
func extraEntries(path, home string) []string {
	return []string{capKey, "deny:Bash(*sed -i*)", "deny:Bash(*sed --in-place*)", "deny:Bash(*perl -pi*)", "deny:Bash(*perl -i*)",
		"ask:Edit(" + ccPath(path) + ")", "ask:Edit(" + ccPath(filepath.Join(home, "config.json")) + ")"}
}

func isOn(b *bool) bool { return b != nil && *b }

// ccPath is a path in Claude Code's absolute rule form: // then the path with forward slashes, a Windows drive letter
// lowercase and without its colon.
func ccPath(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	if len(p) > 1 && p[1] == ':' {
		p = strings.ToLower(p[:1]) + p[2:]
	}
	return "//" + strings.TrimPrefix(p, "/")
}

// rules is one permissions list of settings.
func rules(settings map[string]any, list string) []any {
	perms, _ := settings["permissions"].(map[string]any)
	rs, _ := perms[list].([]any)
	return rs
}

func hasEntry(settings map[string]any, id string) bool {
	list, rule, isRule := strings.Cut(id, ":")
	if !isRule {
		_, ok := settings[id]
		return ok
	}
	return slices.Contains(rules(settings, list), any(rule))
}

func addEntry(settings map[string]any, id string) {
	if hasEntry(settings, id) {
		return
	}
	list, rule, isRule := strings.Cut(id, ":")
	if !isRule {
		settings[id] = float64(outputCap)
		return
	}
	setRules(settings, list, append(slices.Clone(rules(settings, list)), rule))
}

// dropEntry takes an entry out; the cap only while it still holds what install wrote.
func dropEntry(settings map[string]any, id string) {
	list, rule, isRule := strings.Cut(id, ":")
	if !isRule {
		if settings[id] == float64(outputCap) {
			delete(settings, id)
		}
		return
	}
	setRules(settings, list, slices.DeleteFunc(slices.Clone(rules(settings, list)), func(r any) bool { return r == rule }))
}

// setRules sets one permissions list, leaving no empty list or permissions object behind.
func setRules(settings map[string]any, list string, rs []any) {
	perms, _ := settings["permissions"].(map[string]any)
	if perms == nil {
		perms = map[string]any{}
	}
	setOrDelete(perms, list, rs, len(rs) == 0)
	setOrDelete(settings, "permissions", perms, len(perms) == 0)
}

const guardNote = "the guard rules match the command's text: another spelling passes (other flags, a script), and a command that only mentions an in-place edit is stopped too"

// extrasHints says what the guard rules do not catch, when they are on, and the status line to add by hand: install
// never sets one, it would run in every session (SPEC W3, W4).
func extrasHints(w io.Writer, exe, home string) {
	if isOn(cfg.Guards) {
		fmt.Fprintln(w, guardNote)
	}
	line, _ := json.Marshal(map[string]string{"type": "command", "command": `"` + exe + `" statusline -home "` + filepath.ToSlash(home) + `"`})
	fmt.Fprintf(w, "for the model requests of each reply in Claude Code's status line, add to a settings file: \"statusLine\": %s\n", line)
}

// forgetAdded drops from config.json what install recorded adding to the settings file at path, once uninstall has
// taken it out.
func forgetAdded(home, path string) error {
	if len(cfg.Added[path]) == 0 {
		return nil
	}
	added := maps.Clone(cfg.Added)
	delete(added, path)
	p, err := planConfig(home, map[string]any{"added_to_settings": added})
	if err != nil {
		return err
	}
	return writeConfig(p, os.Stdout)
}
