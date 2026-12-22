package main

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
)

// A memory that fails is seen (SPEC Y): two small files per session in <home>/health, one written by its hooks, one by
// the import, read by the status line badge, the start block's line and trace stats.

// beatTS is a heartbeat's time: UTC with a fixed nine-digit fraction, so the strings compare as the times do.
const beatTS = "2006-01-02T15:04:05.000000000Z"

// errSkipped is importLocked's answer when another import holds the lock (SPEC Y1).
var errSkipped = errors.New("another import is running; skipped")

// hookBeat is <id>.hook.json, written only by the session's hooks (SPEC Y1).
type hookBeat struct {
	Version        string `json:"version,omitempty"`
	Host           string `json:"host,omitempty"`
	Cwd            string `json:"cwd,omitempty"`
	Transcript     string `json:"transcript,omitempty"`
	LastHookAt     string `json:"last_hook_at,omitempty"`
	LastEvent      string `json:"last_event,omitempty"`
	HookError      string `json:"hook_error,omitempty"`
	HookErrorAt    string `json:"hook_error_at,omitempty"`
	AskedAt        string `json:"asked_at,omitempty"`
	AskedSize      int64  `json:"asked_size,omitempty"`
	StopSize       *int64 `json:"stop_size,omitempty"` // nil before the first Stop
	UnwrittenTurns int    `json:"unwritten_turns,omitempty"`
	MissingSince   string `json:"missing_since,omitempty"`
}

// importBeat is <id>.import.json, written only by the import, which runs one at a time (SPEC Y1).
type importBeat struct {
	StoredAt      string `json:"stored_at,omitempty"`
	StoredTo      int64  `json:"stored_to,omitempty"`
	Whole         bool   `json:"whole,omitempty"`
	ImportError   string `json:"import_error,omitempty"`
	ImportErrorAt string `json:"import_error_at,omitempty"`
}

// lifecycleEvents are the hook events that write a heartbeat whatever their outcome (SPEC Y1).
var lifecycleEvents = map[string]bool{"SessionStart": true, "Stop": true, "SessionEnd": true, "PreCompact": true}

func healthDir(home string) string { return filepath.Join(home, "health") }

// beatPath is a session's hook or import file, its id reduced as in W2.
func beatPath(home, sid, kind string) string {
	return filepath.Join(healthDir(home), notNameChar.ReplaceAllString(sid, "")+"."+kind+".json")
}

func readBeat(path string, v any) bool {
	b, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(b, v) == nil
}

// renameFile is os.Rename, a variable so tests can make it fail.
var renameFile = os.Rename

// writeBeat writes v through a tmp file of its own and a rename, retried for up to 50 ms: on Windows a rename over a
// file another process has open fails. A write that fails leaves no tmp file.
func writeBeat(path string, v any) error {
	b, _ := json.Marshal(v)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = renameRetry(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

func renameRetry(from, to string) (err error) {
	for range 5 {
		if err = renameFile(from, to); err == nil {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return err
}

// sweepOld deletes the files in dir last written more than age ago (file times are the real clock's).
func sweepOld(dir string, age time.Duration) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > age {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func stamp(t time.Time) string { return t.UTC().Format(beatTS) }

func parseStamp(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// requestOpen says whether Y2a's request is still open: none of the import's stamps covers it.
func requestOpen(h hookBeat, i importBeat) bool {
	closed := i.StoredAt != "" && (i.StoredTo >= h.AskedSize || (i.Whole && i.StoredAt >= h.AskedAt))
	return h.AskedAt != "" && !closed
}

// beatBefore writes a lifecycle hook's heartbeat before the hook runs: Y2a's request, Y2b's count, and at a
// SessionStart the sweep (SPEC Y1). It returns what it wrote, and false when it wrote nothing.
func beatBefore(home string, in hookInput, host, projects string, now time.Time) (hookBeat, bool) {
	var h hookBeat
	if home == "" || in.SessionID == "" || !lifecycleEvents[in.Event] {
		return h, false
	}
	if ok, _ := admitted(in, host, projects); !ok {
		return h, false
	}
	if in.Event == "SessionStart" {
		sweepOld(healthDir(home), 7*24*time.Hour)
	}
	path := beatPath(home, in.SessionID, "hook")
	readBeat(path, &h)
	h.Version, h.Host, h.Cwd, h.Transcript = versionString(version, buildInfo()), host, in.Cwd, in.Transcript
	h.LastHookAt, h.LastEvent = stamp(now), in.Event
	if host == "claude-code" {
		var i importBeat
		readBeat(beatPath(home, in.SessionID, "import"), &i)
		st, err := os.Stat(in.Transcript)
		size := int64(-1)
		if err == nil {
			size = st.Size()
		}
		h.ask(i, ownTranscriptInScope(in, projects), size, stamp(now))
		h.countStop(in, size, stamp(now))
	}
	writeBeat(path, h)
	return h, true
}

// ask keeps an open request, else opens one for a transcript that exists (size >= 0) in scope, else empties it (Y2a).
func (h *hookBeat) ask(i importBeat, inScope bool, size int64, now string) {
	if requestOpen(*h, i) {
		return
	}
	h.AskedAt, h.AskedSize = "", 0
	if inScope && size >= 0 {
		h.AskedAt, h.AskedSize = now, size
	}
}

// countStop is Y2b at a main session's Stop: a missing transcript is marked, else the turns that wrote nothing.
func (h *hookBeat) countStop(in hookInput, size int64, now string) {
	if in.Event != "Stop" || in.AgentID != "" || in.Transcript == "" {
		return
	}
	if size < 0 {
		h.MissingSince = cmp.Or(h.MissingSince, now)
		return
	}
	h.MissingSince = ""
	if h.StopSize != nil && *h.StopSize == size {
		h.UnwrittenTurns++
	} else {
		h.UnwrittenTurns = 0
	}
	h.StopSize = &size
}

// beatAfter records a hook's outcome (Y2c): a lifecycle hook writes again only when it changes hook_error, any other
// event of a session in scope only when it failed. A store busy or locked only failed this run open: it neither sets
// nor clears the error.
func beatAfter(home string, in hookInput, host, projects string, h hookBeat, wrote bool, err error, now time.Time) {
	if errors.Is(err, sqlite3.BUSY) || errors.Is(err, sqlite3.LOCKED) {
		return
	}
	if !wrote {
		beatFailed(home, in, host, projects, err, now)
		return
	}
	if err != nil || h.HookError != "" {
		h.setError(err, now)
		writeBeat(beatPath(home, in.SessionID, "hook"), h)
	}
}

// beatFailed records the error of a hook run that wrote no heartbeat before it (or panicked), for a session in scope.
func beatFailed(home string, in hookInput, host, projects string, err error, now time.Time) {
	if ok, _ := admitted(in, host, projects); ok && err != nil {
		beatError(home, in, err, now)
	}
}

// beatError writes a hook's error into the session's heartbeat, with its event; no folder, so it also serves a broken
// config.json, whose scope is unknown (SPEC Y1).
func beatError(home string, in hookInput, err error, now time.Time) {
	if home == "" || in.SessionID == "" {
		return
	}
	var h hookBeat
	path := beatPath(home, in.SessionID, "hook")
	readBeat(path, &h)
	h.LastHookAt, h.LastEvent = stamp(now), in.Event
	h.setError(err, now)
	writeBeat(path, h)
}

func (h *hookBeat) setError(err error, now time.Time) {
	h.HookError, h.HookErrorAt = "", ""
	if err != nil {
		h.HookError, h.HookErrorAt = clip(redacted(shown(err)), 200), stamp(now)
	}
}

// stamper is one import's writer of import files: it lists the health folder once (SPEC Y1).
type stamper struct {
	home, at string
	names    map[string]bool
}

func newStamper(home string, now time.Time) stamper {
	s := stamper{home: home, at: stamp(now), names: map[string]bool{}}
	if home == "" {
		return s
	}
	entries, _ := os.ReadDir(healthDir(home))
	for _, e := range entries {
		s.names[e.Name()] = true
	}
	return s
}

// stamp records what the import did with one Claude Code transcript, for a main session with an open request. A raw
// copy that trace restore reads (.jsonl.gz) is not the live transcript.
func (s stamper) stamp(db *sql.DB, path string, err error) {
	id, _, parent, _ := sessionFor(path)
	hookFile := beatPath(s.home, id, "hook")
	if parent != "" || filepath.Ext(path) != ".jsonl" || !s.names[filepath.Base(hookFile)] {
		return
	}
	var h hookBeat
	var i importBeat
	readBeat(hookFile, &h)
	readBeat(beatPath(s.home, id, "import"), &i)
	if !requestOpen(h, i) {
		return
	}
	if err != nil {
		i.ImportError, i.ImportErrorAt = clip(redacted(shown(err)), 200), s.at // never a scan error's value (task 162)
	} else {
		var size int64
		db.QueryRow("select read_to_byte, coalesce(size, 0) from source_file where path = ?", path).Scan(&i.StoredTo, &size)
		i.StoredAt, i.Whole, i.ImportError, i.ImportErrorAt = s.at, i.StoredTo >= size, "", ""
	}
	writeBeat(beatPath(s.home, id, "import"), i)
}

// badge is the first of Y3's badges that applies to a session, or "" when it is fine.
func badge(h hookBeat, i importBeat, now time.Time) string {
	switch {
	case h.MissingSince != "":
		return "TRACE: transcript not written " + sinceText(now.Sub(parseStamp(h.MissingSince)))
	case h.UnwrittenTurns >= 2:
		since := parseStamp(h.LastHookAt)
		if st, err := os.Stat(h.Transcript); err == nil {
			since = st.ModTime()
		}
		return "TRACE: transcript not written " + sinceText(now.Sub(since))
	case requestOpen(h, i) && now.Sub(parseStamp(h.AskedAt)) >= 10*time.Minute:
		return "TRACE: not storing " + sinceText(now.Sub(parseStamp(h.AskedAt)))
	case h.HookError != "":
		return "TRACE: hook error"
	}
	return ""
}

// sinceText is a duration as minutes, over 99 minutes as hours, over 48 hours as days.
func sinceText(d time.Duration) string {
	switch {
	case d > 48*time.Hour:
		return fmt.Sprintf("%dd", d/(24*time.Hour))
	case d > 99*time.Minute:
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}

// sessionBadge is the status line's badge for one session; "" with no readable heartbeat (fail open).
func sessionBadge(home, sid string, now time.Time) string {
	var h hookBeat
	var i importBeat
	if home == "" || sid == "" || !readBeat(beatPath(home, sid, "hook"), &h) {
		return ""
	}
	readBeat(beatPath(home, sid, "import"), &i)
	return badge(h, i, now)
}

// beat is one session's heartbeat as the start block and trace stats read it.
type beat struct {
	id string
	h  hookBeat
	i  importBeat
}

// beatsWithin are the sessions whose hook file was written less than age ago, by id.
func beatsWithin(home string, age time.Duration) []beat {
	var out []beat
	entries, _ := os.ReadDir(healthDir(home))
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".hook.json")
		fi, err := e.Info()
		if !ok || err != nil || time.Since(fi.ModTime()) > age {
			continue
		}
		b := beat{id: id}
		readBeat(filepath.Join(healthDir(home), e.Name()), &b.h)
		readBeat(beatPath(home, id, "import"), &b.i)
		out = append(out, b)
	}
	return out
}

// folderOf is the last name of a heartbeat's folder, "" when it has none.
func folderOf(h hookBeat) string {
	if h.Cwd == "" {
		return ""
	}
	return filepath.Base(h.Cwd)
}

// healthLine is the start block's line naming every session bad in the last 24 hours (SPEC Y4), "" when none is.
func healthLine(home string, now time.Time) string {
	var items []string
	for _, b := range beatsWithin(home, 24*time.Hour) {
		if t := badge(b.h, b.i, now); t != "" {
			items = append(items, strings.Join(strings.Fields(short(b.id)+" "+folderOf(b.h)+" "+strings.TrimPrefix(t, "TRACE: ")), " "))
		}
	}
	if len(items) == 0 {
		return ""
	}
	return clip("trace: not storing: "+strings.Join(items, ", ")+"; see trace stats", 196) + "\n"
}

// healthStats is trace stats' table of the heartbeats of the last 7 days (SPEC Y4).
func healthStats(home string, w io.Writer, now time.Time) {
	fmt.Fprintln(w, "-- sessions' health, last 7 days")
	fmt.Fprintln(w, "session  folder  last_hook  last_stored  state  version  errors")
	for _, b := range beatsWithin(home, 7*24*time.Hour) {
		state := strings.TrimPrefix(cmp.Or(badge(b.h, b.i, now), "ok"), "TRACE: ")
		errs := strings.Join(slices.DeleteFunc([]string{b.h.HookError, b.i.ImportError}, func(s string) bool { return s == "" }), "; ")
		fmt.Fprintln(w, strings.Join([]string{short(b.id), cmp.Or(folderOf(b.h), "-"), cmp.Or(strings.TrimSpace(clip19(b.h.LastHookAt)+" "+b.h.LastEvent), "-"),
			cmp.Or(clip19(b.i.StoredAt), "-"), state, cmp.Or(b.h.Version, "-"), cmp.Or(errs, "-")}, "  "))
	}
}

// clip19 is a heartbeat time to the second.
func clip19(ts string) string { return ts[:min(len(ts), 19)] }

// statuslineCmd is the statusLine command install prints (SPEC W3, Y3): outside Windows it ends with a fallback that
// says in red when trace cannot start or fails. Which shell runs it on Windows is not known, so it has none there.
func statuslineCmd(exe, home, goos string) string {
	c := `"` + exe + `" statusline -home "` + filepath.ToSlash(home) + `"`
	if goos != "windows" {
		c += ` || printf '\033[31mTRACE: not running\033[0m\n'`
	}
	return c
}
