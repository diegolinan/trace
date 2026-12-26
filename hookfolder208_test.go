package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Task 208: trace stats never reads a folder's settings through a link (a symlink, on Windows a junction too), from
// the disk's root to the file: such a folder is listed apart as behind a link, not read, even when what the link names
// runs this home's hooks; a settings file that cannot be read as settings is not verified; neither is told as missing
// hooks.
func TestStatsNeverReadsSettingsThroughALink(t *testing.T) {
	root, home := hfSetup(t)
	exe := mmTraceExe(t, root)
	hooked, _ := json.Marshal(map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"hooks": []any{
		map[string]any{"type": "command", "command": exe, "args": []any{"hook", "-home", home}}}}}}})
	f := func(name string) string { d := filepath.Join(root, name); os.MkdirAll(d, 0o755); return d }
	elsewhere := f("elsewhere") // runs this home's hooks: a link to it must not count
	os.WriteFile(filepath.Join(elsewhere, "settings.json"), hooked, 0o644)
	os.WriteFile(filepath.Join(elsewhere, "settings.local.json"), hooked, 0o644)

	dirLink := f("proj-dirlink") // its .claude is a link to elsewhere
	folderLink(t, elsewhere, filepath.Join(dirLink, ".claude"))
	fileLink := f("proj-filelink") // its settings.local.json is a link to a file that runs the hooks
	os.MkdirAll(filepath.Join(fileLink, ".claude"), 0o755)
	linked := []string{dirLink, fileLink}
	if err := os.Symlink(filepath.Join(elsewhere, "settings.local.json"), filepath.Join(fileLink, ".claude", "settings.local.json")); err != nil {
		t.Log("no file symlinks here, that case left out:", err) // the other cases still run (Codex)
		linked = []string{dirLink}
	}
	real := f("real-project") // the project folder itself is a link
	os.MkdirAll(filepath.Join(real, ".claude"), 0o755)
	os.WriteFile(filepath.Join(real, ".claude", "settings.json"), hooked, 0o644)
	projLink := filepath.Join(root, "proj-itself")
	folderLink(t, real, projLink)
	linked = append(linked, projLink)
	broken := f("proj-broken") // settings that cannot be read as settings
	os.MkdirAll(filepath.Join(broken, ".claude"), 0o755)
	os.WriteFile(filepath.Join(broken, ".claude", "settings.json"), []byte("{not json"), 0o644)
	bare := f("proj-bare")

	db, err := openDB(filepath.Join(home, "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	for i, cwd := range append(linked, broken, bare) {
		if _, err := db.Exec(`insert into session(id, host, role, cwd, started_at) values (?, 'claude-code', 'main', ?, ?)`, i, cwd, at); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	out, errOut, code := runTrace(t, root, "", nil, "stats")
	if code != 0 {
		t.Fatalf("stats: exit %d\n%s", code, errOut)
	}
	_, section, _ := strings.Cut(out, "without this home's hooks")
	section, _, _ = strings.Cut(section, "\n-- ")
	line := func(d string) string {
		for _, l := range strings.Split(section, "\n") {
			if strings.HasPrefix(l, d+"  ") {
				return l
			}
		}
		return ""
	}
	for _, d := range linked {
		if l := line(d); !strings.HasSuffix(l, "(settings behind a link, not read)") {
			t.Errorf("%s: %q\n%s", d, l, section)
		}
	}
	if l := line(broken); !strings.HasSuffix(l, "(settings not verified)") {
		t.Errorf("broken settings: %q\n%s", l, section)
	}
	if l := line(bare); l == "" || strings.HasSuffix(l, ")") {
		t.Errorf("bare: %q\n%s", l, section)
	}
}
