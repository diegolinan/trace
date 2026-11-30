package main

import (
	"encoding/json"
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
	_, home, proj := icRoot(t)
	local := filepath.Join(proj, ".claude", "settings.local.json")
	exInstall(t, home, proj, "-extras", "cap")
	if got := exSettings(t, local)["bashOutputMaxChars"]; got != float64(8000) {
		t.Fatalf("bashOutputMaxChars %v, want 8000", got)
	}
	if c := icConfig(t, home); c["output_cap"] != true || !strings.Contains(imRead(t, filepath.Join(home, "config.json")), "bashOutputMaxChars") {
		t.Fatalf("config.json does not record the cap:\n%s", imRead(t, filepath.Join(home, "config.json")))
	}
	exInstall(t, home, proj, "uninstall")
	if _, ok := exSettings(t, local)["bashOutputMaxChars"]; ok {
		t.Fatal("uninstall kept the key install wrote")
	}
	if strings.Contains(imRead(t, filepath.Join(home, "config.json")), "bashOutputMaxChars") {
		t.Fatal("config.json still records the key uninstall removed")
	}

	// with this home's hooks gone and another home's there, uninstall still takes out what install added
	exInstall(t, home, proj, "-extras", "cap")
	other := `{"bashOutputMaxChars": 8000, "hooks": {"Stop": [{"hooks": [{"type": "command", "command": "trace", "args": ["hook", "-home", "/other"]}]}]}}`
	mmWrite(t, local, other)
	if out := exInstall(t, home, proj, "uninstall"); !strings.Contains(out, "left as they are") || exSettings(t, local)["bashOutputMaxChars"] != nil || exSettings(t, local)["hooks"] == nil {
		t.Fatalf("uninstall beside another home's hooks:\n%s\n%v", out, exSettings(t, local))
	}

	for _, c := range []struct {
		name, before string
		changeTo     float64
	}{{"the person's own key", `{"bashOutputMaxChars": 3000}`, 0}, {"changed after install", `{}`, 5000}} {
		_, home, proj := icRoot(t)
		local := filepath.Join(proj, ".claude", "settings.local.json")
		mmWrite(t, local, c.before)
		exInstall(t, home, proj, "-extras", "cap")
		s := exSettings(t, local)
		if c.changeTo != 0 {
			s["bashOutputMaxChars"] = c.changeTo
			b, _ := json.Marshal(s)
			mmWrite(t, local, string(b))
		}
		want := exSettings(t, local)["bashOutputMaxChars"]
		exInstall(t, home, proj, "uninstall")
		if got := exSettings(t, local)["bashOutputMaxChars"]; got != want {
			t.Errorf("%s: %v after uninstall, want %v", c.name, got, want)
		}
	}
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
	if _, ok := c["output_cap"]; ok || c["nudge_after"] != nil || c["guards"] != nil || exSettings(t, local)["bashOutputMaxChars"] != nil {
		t.Fatalf("no person, no -extras: installed %v", c)
	}
	if !strings.Contains(out, "-extras") || strings.Contains(out, "another spelling passes") {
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
	exInstall(t, home, proj, "-extras", "nudge")
	c, s = icConfig(t, home), exSettings(t, local)
	if c["output_cap"] != false || c["nudge_after"] != float64(6) || c["guards"] != false || s["bashOutputMaxChars"] != nil || s["permissions"] != nil || s["hooks"] == nil {
		t.Fatalf("parts left out not turned off: config %v settings %v", c, s)
	}
	exInstall(t, home, proj, "-extras", "none")
	if c = icConfig(t, home); c["nudge_after"] != float64(0) {
		t.Fatalf("-extras none: nudge_after %v", c["nudge_after"])
	}

	root, home2, proj2 := icRoot(t)
	if out, err := icRun(t, false, "", "install", "-host", "claude-code", "-home", home2, "-folder", proj2, "-user", "Ana", "-extras", "cap,turbo"); err == nil || !strings.Contains(err.Error(), "turbo") {
		t.Fatalf("an unknown part: %v\n%s", err, out)
	}
	icNothingWritten(t, root, home2, proj2, "an unknown part")

	_, home, proj = icRoot(t)
	local = filepath.Join(proj, ".claude", "settings.local.json")
	if out, err := icRun(t, true, "yes\nno\ny\n", "install", "-host", "claude-code", "-home", home, "-folder", proj, "-user", "Ana"); err != nil || strings.Count(out, "(yes/no)") != 3 {
		t.Fatalf("at a terminal: %v\n%s", err, out)
	}
	if c = icConfig(t, home); c["output_cap"] != true || c["nudge_after"] != float64(0) || c["guards"] != true || exSettings(t, local)["bashOutputMaxChars"] != float64(8000) {
		t.Fatalf("answers at a terminal: %v", c)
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
	if c := icConfig(t, filepath.Join(codexRoot, "trace")); c["output_cap"] != nil || c["nudge_after"] != nil || c["guards"] != nil {
		t.Fatalf("codex install saved parts: %v", c)
	}

	sh, ps := imRead(t, "install.sh"), imRead(t, "install.ps1")
	if !strings.Contains(sh, `${TRACE_EXTRAS:+-extras "$TRACE_EXTRAS"}`) || !strings.Contains(ps, `'-extras', $env:TRACE_EXTRAS`) {
		t.Error("the install scripts do not pass TRACE_EXTRAS as -extras")
	}
}
