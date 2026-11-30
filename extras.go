package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// extraPart is one of SPEC W's optional parts: its -extras word and what it does, the question install asks, the
// config.json key with what a yes and a no save, and what a yes puts in the settings file the hooks go to: a settings
// key holding value, or "<permissions list>:<rule>", where {settings} and {config} stand for those files' paths in
// Claude Code's rule form. These entries are also what config.json records install added, so they never change.
type extraPart struct {
	word, does, key, question string
	yes, no                   any
	value                     float64
	entries                   []string
}

var extraParts = []extraPart{
	{"cap", "cap long shell output in context", "output_cap", "Cap long shell output in Claude Code's context at 8,000 characters (it keeps the start and the path of the whole output)? (yes/no) ",
		true, false, 8000, []string{"bashOutputMaxChars"}},
	{"nudge", "point out many model requests per message", "nudge_after", "Point out, once per message, when more than 6 model requests ran since your last message? (yes/no) ",
		6, 0, 0, nil},
	{"guards", "deny in-place shell edits, ask before settings edits", "guards", "Deny in-place edits from the shell (sed -i, perl -pi) and ask before edits to the settings file and config.json? (yes/no) ",
		true, false, 0, []string{"deny:Bash(*sed -i*)", "deny:Bash(*sed --in-place*)", "deny:Bash(*perl -pi*)", "deny:Bash(*perl -i*)", "ask:Edit({settings})", "ask:Edit({config})"}},
	{"skills", "cut skill descriptions in the listing to 80 characters", "skill_listing", "Cut each skill's description to 80 characters in the skill listing Claude Code sends with every request (every skill stays listed)? (yes/no) ",
		true, false, 80, []string{"skillListingMaxDescChars"}},
	{"reads", "point out a whole read of a large file", "read_hint_kb", "Point out, once per file, a whole read of a file over 40 KB, so a helper agent reads it or only a part is read? (yes/no) ",
		40, 0, 0, nil},
	{"prune", "propose leaving out tools these folders never use", "tool_prune", "Propose leaving out of every request the tools the sessions here never use (you approve with trace tools apply)? (yes/no) ",
		"propose", "off", 0, nil},
	{"loops", "point out a shell failure repeated 3 times in a turn", "loop_guard", "Point out, once per turn, a shell failure that came back 3 times? (yes/no) ",
		true, false, 0, nil},
	{"rereads", "refuse once a whole re-read of an unchanged file", "reread_hint", "Refuse, once, a whole re-read of a file that has not changed since this session read it? (yes/no) ",
		true, false, 0, nil},
}

func (p extraPart) answer(yes bool) any {
	if yes {
		return p.yes
	}
	return p.no
}

// settingsEntries are p's entries for the settings file at path and the config.json in home.
func (p extraPart) settingsEntries(path, home string) []string {
	r := strings.NewReplacer("{settings}", ccPath(path), "{config}", ccPath(filepath.Join(home, "config.json")))
	out := slices.Clone(p.entries)
	for i := range out {
		out[i] = r.Replace(out[i])
	}
	return out
}

// extraWords are the -extras words, comma-separated.
func extraWords() string {
	var ws []string
	for _, p := range extraParts {
		ws = append(ws, p.word)
	}
	return strings.Join(ws, ", ")
}

// extrasHint says how to add the parts when there is no terminal to ask.
func extrasHint() string {
	var ws []string
	for _, p := range extraParts {
		ws = append(ws, p.word+" ("+p.does+")")
	}
	return "optional parts not installed (no terminal to ask): install again with -extras and any of " + strings.Join(ws, ", ") + ", comma-separated, or none"
}

// saidIn is c as config.json holds it, so a part's answer is found by its key: nil when there is none yet.
func saidIn(c config) map[string]any {
	b, _ := json.Marshal(c)
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

// extraAnswers are the config.json keys this install sets for W's parts: every part from -extras; else each part with no
// saved answer, asked at the terminal (a blank answer saves nothing); with no person, none, and it says how (SPEC W5).
func (o opts) extraAnswers(saved config) (map[string]any, error) {
	set := map[string]any{}
	if o.given["extras"] {
		on, err := extrasList(o.extras)
		for _, p := range extraParts {
			set[p.key] = p.answer(on[p.word])
		}
		if on["prune"] && saidIn(saved)["tool_prune"] == "apply" { // a hand-set apply stays (SPEC W9)
			set["tool_prune"] = "apply"
		}
		return set, err
	}
	said := saidIn(saved)
	open := slices.DeleteFunc(slices.Clone(extraParts), func(p extraPart) bool { return said[p.key] != nil })
	if len(open) > 0 && !person() {
		fmt.Println(extrasHint())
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
			return nil, fmt.Errorf("-extras takes %s, comma-separated, or none, not %q; nothing done", extraWords(), w)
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
	if rec, changed := pruneRecordsFor(next, path); changed {
		set["tool_prune_records"] = rec
	}
	return next
}

// pruneRecordsFor are W9's records once install has run for the settings file at path: with prune on, that file is
// where W9 writes; with prune off, what W9 added there is taken out (dropPruned), so it is no longer recorded.
func pruneRecordsFor(c config, path string) (pruneRecords, bool) {
	rec := c.Prune
	if pruneOn(c) {
		rec.Settings = path
		return rec, rec.Settings != c.Prune.Settings
	}
	rec.Added = maps.Clone(rec.Added)
	delete(rec.Added, path)
	return rec, len(rec.Added) != len(c.Prune.Added)
}

// setExtras puts in settings what c's answers ask for (none when on is false: uninstall), leaving alone what is already
// there, and takes out what c records install added and is no longer asked for. It returns what install has added to
// this file now (SPEC W1, W4, W6).
func setExtras(settings map[string]any, path, home string, c config, on bool) []string {
	// shortcut: records match the settings path and rule text exactly, so on Windows a -folder or -home typed in another
	// case finds no record and leaves them; compare paths as sameHome does if that bites.
	var added []string
	said := saidIn(c)
	for _, p := range extraParts {
		for _, id := range p.settingsEntries(path, home) {
			if setEntry(settings, id, p.value, on && said[p.key] == true, slices.Contains(c.Added[path], id)) {
				added = append(added, id)
			}
		}
	}
	return added
}

// setEntry adds an entry asked for when it is install's own (mine) or not there yet, saying true: install has added
// it; and it takes out one install added that is no longer asked for.
func setEntry(settings map[string]any, id string, value float64, want, mine bool) bool {
	switch {
	case want && (mine || !hasEntry(settings, id)):
		addEntry(settings, id, value)
		return true
	case mine && !want:
		dropEntry(settings, id, value)
	}
	return false
}

func isOn(b *bool) bool { return b != nil && *b }

func positive(n *int) bool { return n != nil && *n > 0 }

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

func addEntry(settings map[string]any, id string, value float64) {
	if hasEntry(settings, id) {
		return
	}
	list, rule, isRule := strings.Cut(id, ":")
	if !isRule {
		settings[id] = value
		return
	}
	setRules(settings, list, append(slices.Clone(rules(settings, list)), rule))
}

// dropEntry takes an entry out; a settings key only while it still holds the value install wrote.
func dropEntry(settings map[string]any, id string, value float64) {
	list, rule, isRule := strings.Cut(id, ":")
	if !isRule {
		if settings[id] == value {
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
	line, _ := json.Marshal(map[string]string{"type": "command", "command": statuslineCmd(exe, home, runtime.GOOS)})
	fmt.Fprintf(w, "for the model requests of each reply and TRACE's health in Claude Code's status line, add to a settings file: \"statusLine\": %s\n", line)
}

// forgetAdded drops from config.json what install recorded adding to the settings file at path, once uninstall has
// taken it out.
func forgetAdded(home, path string) error {
	set := map[string]any{}
	if len(cfg.Added[path]) > 0 {
		added := maps.Clone(cfg.Added)
		delete(added, path)
		set["added_to_settings"] = added
	}
	if len(cfg.Prune.Added[path]) > 0 { // SPEC W9
		set["tool_prune_records"], _ = pruneRecordsFor(config{Prune: cfg.Prune}, path)
	}
	if len(set) == 0 {
		return nil
	}
	p, err := planConfig(home, set)
	if err != nil {
		return err
	}
	return writeConfig(p, os.Stdout)
}
