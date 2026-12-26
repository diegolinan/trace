package main

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// settingsFor is the settings file install and uninstall write: the user settings, or with -folder that folder's
// .claude/settings.local.json (SPEC H1).
func settingsFor(folder string) string {
	if folder == "" {
		return claudeSettings()
	}
	return filepath.Join(folder, ".claude", "settings.local.json")
}

// folderFits says why install refuses -folder: not an existing absolute folder, no project folder (a volume root, the
// user's home folder, the memory's home, the system temp folder), or outside the scope (SPEC H1, U7). No folder fits.
func folderFits(folder, home string) error {
	if folder == "" {
		return nil
	}
	if fi, err := os.Stat(folder); !filepath.IsAbs(folder) || err != nil || !fi.IsDir() {
		return fmt.Errorf("-folder %q must be an existing absolute folder; nothing done", folder)
	}
	if notProject(folder, home) {
		return fmt.Errorf("-folder %s is not a project folder (a volume root, your home folder, this memory's home or the system temp folder): TRACE would keep every session under it, or run in no project; nothing done", folder)
	}
	if !inScope(folder, string(cfg.Scope)) {
		return fmt.Errorf("-folder %s is outside this home's scope (%s), so TRACE would do nothing there; nothing done", folder, cfg.Scope)
	}
	return nil
}

// notProject says folder is a volume root, the user's home folder, the memory's home or a system temp root (U7).
func notProject(folder, home string) bool {
	user, _ := os.UserHomeDir()
	return filepath.Dir(folder) == folder || sameHome(folder, user) || sameHome(folder, home) || isTempRoot(folder)
}

// runsHome says whether the settings file at path runs hooks of home.
func runsHome(path, home string) bool {
	s, _, _ := readSettings(path) // a missing or unreadable file is no settings, so no hooks
	own, _, _ := traceHooks(s, home)
	return own > 0
}

// foldersWithoutHooks lists the folders in scope where main Claude Code sessions started in the last 30 days and no
// settings file Claude Code reads there runs this home's hooks (SPEC H2).
func foldersWithoutHooks(db *sql.DB, home string, w io.Writer) {
	fmt.Fprintln(w, "-- folders where Claude Code sessions started in the last 30 days without this home's hooks")
	fmt.Fprintln(w, "folder  sessions  last")
	if runsHome(claudeSettings(), home) {
		return
	}
	rows, err := db.Query(`select cwd, count(*), max(started_at) from session where host = 'claude-code' and parent_id is null
		and role != 'subagent' and excluded is null and cwd is not null and started_at >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-30 days')
		group by cwd order by 3 desc`)
	if err != nil {
		fmt.Fprintln(w, "error:", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var cwd, last string
		var n int
		if rows.Scan(&cwd, &n, &last) != nil {
			fmt.Fprintln(w, "a folder's row cannot be read") // never the driver's error: it can quote the value (task 206)
			continue
		}
		last = known(last, readable(last))
		if !inScope(cwd, string(cfg.Scope)) {
			continue
		}
		if !storedPath(cwd) { // never a settings file read at a path TRACE did not write (task 206)
			fmt.Fprintf(w, "%s  %d  %s\n", unreadWord, n, last)
			continue
		}
		if !filepath.IsAbs(cwd) || !inScope(filepath.Clean(cwd), string(cfg.Scope)) || strings.HasPrefix(strings.ReplaceAll(cwd, `\`, "/"), "//") { // Windows reads /\ and \/ as \\ too (Codex)
			// another system's path (C:/x on Linux) would be joined as a relative one, under this process's folder; the
			// scope is checked again on the folder as it will be read, since a . can hide an excluded one (Codex)
			// a network or device path is never opened from a stored value: on Windows that sends the user's credentials
			// to the share (Codex). shortcut: a project that really lives on a share is not listed; upgrade if one does.
			continue
		}
		a, b := settingsState(filepath.Join(cwd, ".claude", "settings.json"), home), settingsState(filepath.Join(cwd, ".claude", "settings.local.json"), home)
		if a == hooksRun || b == hooksRun {
			continue
		}
		tag := ""
		if a == behindLink || b == behindLink {
			tag = "  (settings behind a link, not read)"
		} else if a == notVerified || b == notVerified {
			tag = "  (settings not verified)"
		}
		fmt.Fprintf(w, "%s  %d  %s%s\n", redactedFolded(cwd), n, last, tag) // a path can hold a pasted token, whole or folded (Codex)
	}
}

// What a folder's settings file tells trace stats (task 208).
const (
	noHooks = iota
	hooksRun
	behindLink
	notVerified
)

// settingsState is whether the settings file at path runs home's hooks, read only when nothing from the disk's root
// to it is a link (a symlink, a junction or any other reparse point), so a link already there never sends the read
// to another place or a network share (task 208); a missing file runs none. shortcut: a folder swapped for a link
// between this check and the read is still followed (review 2a2b2911, SPEC); handle-based traversal if that matters.
func settingsState(path, home string) int {
	vol := filepath.VolumeName(path)
	at := vol + string(filepath.Separator)
	for _, part := range strings.Split(strings.Trim(filepath.ToSlash(path[len(vol):]), "/"), "/") { // Windows reads / too
		at = filepath.Join(at, part)
		st, err := os.Lstat(at)
		switch {
		case os.IsNotExist(err):
			return noHooks
		case err != nil:
			return notVerified
		case st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0: // on Windows a junction or another reparse point is irregular
			return behindLink
		}
	}
	s, _, err := readSettings(path)
	if err != nil {
		return notVerified
	}
	if own, _, _ := traceHooks(s, home); own > 0 {
		return hooksRun
	}
	return noHooks
}
