package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// exSettings is a settings file as a map; nil when there is none.
func exSettings(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, b)
	}
	return m
}

// exRules is one permissions list of a settings file.
func exRules(s map[string]any, list string) []string {
	p, _ := s["permissions"].(map[string]any)
	raw, _ := p[list].([]any)
	var out []string
	for _, r := range raw {
		out = append(out, r.(string))
	}
	return out
}

// exInstall runs install (as Ana) or, when args is "uninstall", uninstall for a project's settings, with no person at
// the terminal.
func exInstall(t *testing.T, home, proj string, args ...string) string {
	t.Helper()
	cmd, all := "install", append([]string{"-host", "claude-code", "-home", home, "-folder", proj, "-user", "Ana"}, args...)
	if len(args) == 1 && args[0] == "uninstall" {
		cmd, all = "uninstall", all[:6]
	}
	out, err := icRun(t, false, "", append([]string{cmd}, all...)...)
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", cmd, args, err, out)
	}
	return out
}

// SPEC W1: a yes writes bashOutputMaxChars 8000 in the hooks' settings file only when it has no such key, and
// config.json records it; uninstall removes it only when install wrote it and it still holds 8000.
func TestOutputCapSetting(t *testing.T) {
	exSettingPart(t, "cap", "output_cap", "bashOutputMaxChars", 8000)
}

// SPEC W6: the same for skillListingMaxDescChars 80.
func TestSkillListingSetting(t *testing.T) {
	exSettingPart(t, "skills", "skill_listing", "skillListingMaxDescChars", 80)
}

// exSettingPart checks a part that writes one settings key (W1's rules): -extras word writes key=value in the hooks'
// settings file only when it has no such key, config.json saves the yes under configKey and records the key;
// uninstall removes it only when install wrote it and it still holds value, beside another home's hooks too.
func exSettingPart(t *testing.T, word, configKey, key string, value float64) {
	t.Helper()
	_, home, proj := icRoot(t)
	local := filepath.Join(proj, ".claude", "settings.local.json")
	exInstall(t, home, proj, "-extras", word)
	if got := exSettings(t, local)[key]; got != value {
		t.Fatalf("%s %v, want %v", key, got, value)
	}
	if c := icConfig(t, home); c[configKey] != true || !strings.Contains(imRead(t, filepath.Join(home, "config.json")), key) {
		t.Fatalf("config.json does not record %s:\n%s", key, imRead(t, filepath.Join(home, "config.json")))
	}
	exInstall(t, home, proj, "uninstall")
	if _, ok := exSettings(t, local)[key]; ok {
		t.Fatal("uninstall kept the key install wrote")
	}
	if strings.Contains(imRead(t, filepath.Join(home, "config.json")), key) {
		t.Fatal("config.json still records the key uninstall removed")
	}

	// with this home's hooks gone and another home's there, uninstall still takes out what install added
	exInstall(t, home, proj, "-extras", word)
	other := fmt.Sprintf(`{%q: %v, "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "trace", "args": ["hook", "-home", "/other"]}]}]}}`, key, value)
	mmWrite(t, local, other)
	if out := exInstall(t, home, proj, "uninstall"); !strings.Contains(out, "left as they are") || exSettings(t, local)[key] != nil || exSettings(t, local)["hooks"] == nil {
		t.Fatalf("uninstall beside another home's hooks:\n%s\n%v", out, exSettings(t, local))
	}

	for _, c := range []struct {
		name, before string
		changeTo     float64
	}{{"the person's own key", fmt.Sprintf(`{%q: 3000}`, key), 0}, {"changed after install", `{}`, 5000}} {
		_, home, proj := icRoot(t)
		local := filepath.Join(proj, ".claude", "settings.local.json")
		mmWrite(t, local, c.before)
		exInstall(t, home, proj, "-extras", word)
		s := exSettings(t, local)
		if c.changeTo != 0 {
			s[key] = c.changeTo
			b, _ := json.Marshal(s)
			mmWrite(t, local, string(b))
		}
		want := exSettings(t, local)[key]
		exInstall(t, home, proj, "uninstall")
		if got := exSettings(t, local)[key]; got != want {
			t.Errorf("%s: %v after uninstall, want %v", c.name, got, want)
		}
	}
}

// exMatcher is the matcher of the last install's PreToolUse group: the test binary is not named trace, so a reinstall
// does not replace the groups an earlier one wrote (isTraceCmd) and adds its own after them.
// exHook is TRACE's hook group on one event of a settings file, nil when there is none.
func exHook(s map[string]any, event string) map[string]any {
	hooks, _ := s["hooks"].(map[string]any)
	groups, _ := hooks[event].([]any)
	if len(groups) == 0 {
		return nil
	}
	g, _ := groups[len(groups)-1].(map[string]any)
	return g
}

func exMatcher(s map[string]any) string {
	hooks, _ := s["hooks"].(map[string]any)
	groups, _ := hooks["PreToolUse"].([]any)
	if len(groups) == 0 {
		return ""
	}
	m, _ := groups[len(groups)-1].(map[string]any)["matcher"].(string)
	return m
}

// SPEC W4: a yes adds the deny rules against in-place shell edits and asks before edits to the settings file and
// config.json, in Claude Code's absolute path form; a rule already there is neither added nor recorded, and uninstall
// removes exactly what install added.
func TestGuardRules(t *testing.T) {
	for in, want := range map[string]string{`D:\Users\ana\.claude\settings.json`: "//d/Users/ana/.claude/settings.json",
		"C:/x/config.json": "//c/x/config.json", "/home/ana/.claude/settings.json": "//home/ana/.claude/settings.json"} {
		if got := ccPath(in); got != want {
			t.Errorf("ccPath(%q) = %q, want %q", in, got, want)
		}
	}
	_, home, proj := icRoot(t)
	local := filepath.Join(proj, ".claude", "settings.local.json")
	mmWrite(t, local, `{"permissions": {"deny": ["Bash(*sed -i*)", "Bash(rm *)"], "allow": ["Read"]}}`)
	out := exInstall(t, home, proj, "-extras", "guards")
	s := exSettings(t, local)
	deny := exRules(s, "deny")
	for _, r := range []string{"Bash(*sed -i*)", "Bash(*sed --in-place*)", "Bash(*perl -pi*)", "Bash(*perl -i*)", "Bash(rm *)"} {
		if n := len(slices.DeleteFunc(slices.Clone(deny), func(d string) bool { return d != r })); n != 1 {
			t.Errorf("deny holds %s %d times: %v", r, n, deny)
		}
	}
	ask := []string{"Edit(" + ccPath(local) + ")", "Edit(" + ccPath(filepath.Join(home, "config.json")) + ")"}
	if got := exRules(s, "ask"); !slices.Equal(got, ask) {
		t.Errorf("ask %v, want %v", got, ask)
	}
	if !strings.Contains(out, "another spelling passes") {
		t.Errorf("install does not say the rules match the command's text:\n%s", out)
	}
	if strings.Contains(imRead(t, filepath.Join(home, "config.json")), "sed -i*") {
		t.Error("config.json records a rule that was already there")
	}
	exInstall(t, home, proj, "uninstall")
	s = exSettings(t, local)
	if got := exRules(s, "deny"); !slices.Equal(got, []string{"Bash(*sed -i*)", "Bash(rm *)"}) {
		t.Errorf("deny after uninstall %v", got)
	}
	if p := s["permissions"].(map[string]any); p["ask"] != nil || !slices.Equal(exRules(s, "allow"), []string{"Read"}) {
		t.Errorf("permissions after uninstall %v", p)
	}
}

// SPEC W5: install asks each part once at a terminal, saving a no too; -extras answers with or without one, replaces
// saved answers and turns off and removes a part left out; with neither, nothing optional is installed and install
// says how; a first install writes the parts; a Codex install asks none of them; the scripts pass TRACE_EXTRAS.
func TestInstallExtras(t *testing.T) {
	_, home, proj := icRoot(t)
	local := filepath.Join(proj, ".claude", "settings.local.json")
	out := exInstall(t, home, proj)
	c := icConfig(t, home)
	if _, ok := c["output_cap"]; ok || c["nudge_after"] != nil || c["guards"] != nil || c["skill_listing"] != nil || c["read_hint_kb"] != nil ||
		c["tool_prune"] != nil || c["loop_guard"] != nil || c["reread_hint"] != nil || exSettings(t, local)["bashOutputMaxChars"] != nil {
		t.Fatalf("no person, no -extras: installed %v", c)
	}
	if !strings.Contains(out, "-extras") || !strings.Contains(out, "skills (") || !strings.Contains(out, "reads (") || !strings.Contains(out, "prune (") ||
		!strings.Contains(out, "loops (") || !strings.Contains(out, "rereads (") || strings.Contains(out, "filters") || strings.Contains(out, "another spelling passes") {
		t.Errorf("does not say how to add the parts, or speaks of guard rules not installed:\n%s", out)
	}

	_, home, proj = icRoot(t)
	local = filepath.Join(proj, ".claude", "settings.local.json")
	out = exInstall(t, home, proj, "-extras", "cap,nudge,guards")
	exe, _ := selfPath()
	if line, _ := json.Marshal(`"` + exe + `" statusline -home "` + filepath.ToSlash(home) + `"`); !strings.Contains(out, `"statusLine": {"command":`+string(line)) {
		t.Errorf("the status line to add is not printed with this trace's path quoted:\n%s", out)
	}
	c, s := icConfig(t, home), exSettings(t, local)
	if s["statusLine"] != nil {
		t.Error("install set statusLine")
	}
	if c["output_cap"] != true || c["nudge_after"] != float64(6) || c["guards"] != true || s["bashOutputMaxChars"] != float64(8000) || len(exRules(s, "deny")) != 4 || s["hooks"] == nil {
		t.Fatalf("first install with every part: config %v settings %v", c, s)
	}
	if c["skill_listing"] != false || c["read_hint_kb"] != float64(0) || s["skillListingMaxDescChars"] != nil || strings.Contains(exMatcher(s), "Read") ||
		c["tool_prune"] != "off" || c["loop_guard"] != false || c["reread_hint"] != false || exHook(s, "PostToolUseFailure") != nil {
		t.Fatalf("skills, reads, prune, loops and rereads left out: config %v settings %v", c, s)
	}
	exInstall(t, home, proj, "-extras", "nudge")
	c, s = icConfig(t, home), exSettings(t, local)
	if c["output_cap"] != false || c["nudge_after"] != float64(6) || c["guards"] != false || s["bashOutputMaxChars"] != nil || s["permissions"] != nil || s["hooks"] == nil {
		t.Fatalf("parts left out not turned off: config %v settings %v", c, s)
	}
	exInstall(t, home, proj, "-extras", "none")
	if c = icConfig(t, home); c["nudge_after"] != float64(0) {
		t.Fatalf("-extras none: nudge_after %v", c["nudge_after"])
	}

	// the install that turns W7 on already gives PreToolUse its Read matcher; turning it off takes Read out
	_, home, proj = icRoot(t)
	local = filepath.Join(proj, ".claude", "settings.local.json")
	exInstall(t, home, proj, "-extras", "reads")
	if c, m := icConfig(t, home), exMatcher(exSettings(t, local)); c["read_hint_kb"] != float64(40) || m != actionTools+"|Read" {
		t.Fatalf("first -extras reads: read_hint_kb %v, matcher %q", c["read_hint_kb"], m)
	}
	exInstall(t, home, proj, "-extras", "none")
	if m := exMatcher(exSettings(t, local)); m != actionTools {
		t.Fatalf("reads off: matcher %q", m)
	}

	// loops add PostToolUseFailure on Bash and PowerShell; rereads add Read to PreToolUse and PostToolUse
	exInstall(t, home, proj, "-extras", "loops,rereads")
	s = exSettings(t, local)
	if c := icConfig(t, home); c["loop_guard"] != true || c["reread_hint"] != true || exHook(s, "PostToolUseFailure")["matcher"] != "Bash|PowerShell" ||
		exMatcher(s) != actionTools+"|Read" || exHook(s, "PostToolUse")["matcher"] != "Read" {
		t.Fatalf("-extras loops,rereads: %v\n%v", c, s["hooks"])
	}
	exInstall(t, home, proj, "-extras", "none")
	saved, _ := loadConfig(home)
	if m := claudeHooks(saved); m["PostToolUseFailure"] != "" || m["PostToolUse"] != "" || exMatcher(exSettings(t, local)) != actionTools {
		t.Fatalf("loops and rereads off: %v", m)
	}
	// Codex's hooks come from optionalHooks, which no W part changes
	yes, kb, propose := true, 40, "apply"
	all := config{wAnswers: wAnswers{OutputCap: &yes, NudgeAfter: &kb, Guards: &yes, SkillListing: &yes, ReadHintKB: &kb, ToolPrune: &propose, LoopGuard: &yes, RereadHint: &yes}}
	if a, b := codexHookEvents(all), codexHookEvents(config{wAnswers: wAnswers{ReadHintKB: &kb}}); !slices.Equal(a, b) {
		t.Fatalf("Codex's hooks change with the W parts on:\n%v\n%v", a, b)
	}

	root, home2, proj2 := icRoot(t)
	if out, err := icRun(t, false, "", "install", "-host", "claude-code", "-home", home2, "-folder", proj2, "-user", "Ana", "-extras", "cap,turbo"); err == nil || !strings.Contains(err.Error(), "turbo") {
		t.Fatalf("an unknown part: %v\n%s", err, out)
	}
	icNothingWritten(t, root, home2, proj2, "an unknown part")

	_, home, proj = icRoot(t)
	local = filepath.Join(proj, ".claude", "settings.local.json")
	if out, err := icRun(t, true, "yes\nno\ny\nyes\nyes\nyes\nno\nyes\nno\n", "install", "-host", "claude-code", "-home", home, "-folder", proj, "-user", "Ana"); err != nil || strings.Count(out, "(yes/no)") != 9 { // 8 parts, then the daily copy (V6)
		t.Fatalf("at a terminal: %v\n%s", err, out)
	}
	s = exSettings(t, local)
	if c = icConfig(t, home); c["output_cap"] != true || c["nudge_after"] != float64(0) || c["guards"] != true || c["skill_listing"] != true || c["read_hint_kb"] != float64(40) ||
		c["tool_prune"] != "propose" || c["loop_guard"] != false || c["reread_hint"] != true ||
		s["bashOutputMaxChars"] != float64(8000) || s["skillListingMaxDescChars"] != float64(80) || !strings.HasSuffix(exMatcher(s), "|Read") {
		t.Fatalf("answers at a terminal: %v\n%v", c, s)
	}
	if out, err := icRun(t, true, "", "install", "-host", "claude-code", "-home", home, "-folder", proj); err != nil || strings.Contains(out, "(yes/no)") {
		t.Fatalf("answered parts asked again: %v\n%s", err, out)
	}

	codexRoot := t.TempDir()
	work := filepath.Join(codexRoot, "work")
	os.MkdirAll(work, 0o755)
	if _, errOut, code := runTrace(t, codexRoot, "", map[string]string{"_DIR": work}, "install", "-host", "codex", "-mode", "agents", "-user", "Ana", "-extras", "cap"); code != 0 {
		t.Fatalf("codex install: exit %d\n%s", code, errOut)
	}
	if c := icConfig(t, filepath.Join(codexRoot, "trace")); c["output_cap"] != nil || c["nudge_after"] != nil || c["guards"] != nil || c["skill_listing"] != nil || c["read_hint_kb"] != nil ||
		c["tool_prune"] != nil || c["loop_guard"] != nil || c["reread_hint"] != nil {
		t.Fatalf("codex install saved parts: %v", c)
	}

	sh, ps := imRead(t, "install.sh"), imRead(t, "install.ps1")
	if !strings.Contains(sh, `${TRACE_EXTRAS:+-extras "$TRACE_EXTRAS"}`) || !strings.Contains(ps, `'-extras', $env:TRACE_EXTRAS`) {
		t.Error("the install scripts do not pass TRACE_EXTRAS as -extras")
	}
}
