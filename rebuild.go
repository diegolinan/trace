package main

import (
	"bufio"
	"cmp"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Task 213: an event an older release stored holds what its patterns, one kind at a time, left beside a marker (a
// key's tail, a cookie's next pair). A mend makes such an event again from its line: the raw copy's (a Codex rollout's,
// the rollout itself), read by the import's own parser. An event with no line to read, or a line that is not its own,
// has what is glued to each marker join it (swallowGlued).

var oldMarker = regexp.MustCompile(`\[REDACTED:[a-z-]+\]`)

// marked says whether the stored event holds a marker.
func (r *mendRow) marked() bool {
	return strings.Contains(r.text, "[REDACTED:") || strings.Contains(r.input, "[REDACTED:")
}

// originals are the marked events of rows as their lines give them, by id.
func (ls *lineSources) originals(rows []mendRow) map[int64]ev {
	var wanted []*mendRow
	for i := range rows {
		if r := &rows[i]; r.offset >= 0 && r.source() != "" && (r.marked() || r.unformatted()) {
			wanted = append(wanted, r)
		}
	}
	slices.SortFunc(wanted, func(a, b *mendRow) int { // each file read forward
		return cmp.Or(strings.Compare(a.source(), b.source()), cmp.Compare(a.offset, b.offset))
	})
	out := map[int64]ev{}
	for _, r := range wanted {
		if line, ok := ls.lineAt(r); ok {
			if e, ok := lineEvent(line, r, r.offset); ok && r.sameAs(e) {
				out[r.id] = e
			}
		}
	}
	return out
}

// source is the file r's line is in: its raw copy; a restored store's source, which is that copy; a Codex thread's
// rollout, as TRACE keeps no copy of those. A prompt log's line is not read (shortcut: its events fall back; upgrade if
// a store holds marked ones).
func (r *mendRow) source() string {
	switch {
	case r.host != "claude-code" && r.host != "codex":
		return ""
	case r.archive != "":
		return r.archive
	case r.host == "codex" || strings.HasSuffix(r.path, ".gz"):
		return r.path
	}
	return ""
}

// lineSources keeps the files one mend reads lines from open across its batches, each read forward from its start
// once while the events it is asked for come in order (task 213's review: reading every batch's from the start cost
// the square of a long session).
type lineSources struct {
	db   *sql.DB
	open map[string]*lineSource
}

type lineSource struct {
	r          io.ReadCloser
	br         *bufio.Reader
	at, next   int64 // where line starts, and the next unread byte
	line       []byte
	unreadable bool
}

func newLineSources(db *sql.DB) *lineSources { return &lineSources{db: db, open: map[string]*lineSource{}} }

func (ls *lineSources) close() {
	for k, s := range ls.open {
		if s.r != nil {
			s.r.Close()
		}
		delete(ls.open, k)
	}
}

// lineAt is the whole line that starts at r's offset in its source, if one does.
func (ls *lineSources) lineAt(r *mendRow) ([]byte, bool) {
	s := ls.sourceAt(r.source(), r)
	if s.unreadable {
		return nil, false
	}
	s.readTo(r.offset)
	return s.line, s.at == r.offset
}

// sourceAt is src open where r's line can still be read: opened again when r's comes before the line last read.
func (ls *lineSources) sourceAt(src string, r *mendRow) *lineSource {
	s := ls.open[src]
	if s != nil && (s.unreadable || r.offset >= s.at) {
		return s
	}
	if s != nil {
		s.r.Close()
	}
	if len(ls.open) >= maxOpenSources {
		ls.close()
	}
	s = ls.openLines(src, r)
	ls.open[src] = s
	return s
}

// maxOpenSources bounds the files one mend keeps open (shortcut: past it they are all closed and reopened as asked;
// upgrade if that shows in a mend's time).
var maxOpenSources = 32

// readTo reads lines until the one at off, past it, or to the end (a last line still being written is not one); an
// earlier line opens the source again (sourceAt).
func (s *lineSource) readTo(off int64) {
	for s.next <= off && s.at != off {
		b, err := s.br.ReadBytes('\n')
		if err != nil {
			return
		}
		s.at, s.line, s.next = s.next, b, s.next+int64(len(b))
	}
}

// openLines opens src, or a Codex rollout where the store saw it since.
func (ls *lineSources) openLines(src string, r *mendRow) *lineSource {
	f, err := openSource(src)
	if err != nil && r.host == "codex" {
		f, err = ls.movedRollout(src)
	}
	if err != nil {
		return &lineSource{unreadable: true} // gone or unreadable: each event falls back
	}
	return &lineSource{r: f, br: bufio.NewReader(f), at: -1}
}

// movedRollout opens the rollout src names where the store saw it since: Codex moves an idle thread to
// archived_sessions and compresses it, keeping its name.
func (ls *lineSources) movedRollout(src string) (io.ReadCloser, error) {
	name := strings.TrimSuffix(filepath.Base(src), ".zst")
	rows, err := ls.db.Query(`select path from source_file where path <> ? and path like ?`, src, "%"+name+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	err = os.ErrNotExist
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil && strings.TrimSuffix(filepath.Base(p), ".zst") == name {
			if f, e := openSource(p); e == nil {
				return f, nil
			}
		}
	}
	return nil, err
}

// openSource opens a raw copy through gzip (one member per import), a rollout as the import does.
func openSource(src string) (io.ReadCloser, error) {
	if !strings.HasSuffix(src, ".gz") {
		return openRollout(src)
	}
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{cutTail{zr}, f}, nil
}

// lineEvent is the event r's uuid names (its record's key, its place among the record's events) as the import's
// parser makes it from line.
func lineEvent(line []byte, r *mendRow, pos int64) (ev, bool) {
	cut := strings.LastIndexByte(r.uuid, ':')
	if cut < 0 {
		return ev{}, false
	}
	lineEvents := claudeLineEvents
	if r.host == "codex" {
		lineEvents = codexLineEvents
	}
	evs := lineEvents(line, r, r.uuid[:cut], pos)
	n, err := strconv.Atoi(r.uuid[cut+1:])
	if err != nil || n < 0 || n >= len(evs) {
		return ev{}, false
	}
	return alarmOr(evs[n]), true
}

// codexLineEvents are the events a rollout's line makes, when it is the record key names.
func codexLineEvents(line []byte, r *mendRow, key string, pos int64) []ev {
	var l codexLine
	if json.Unmarshal(line, &l) != nil || codexKey(r.sid, r.path, l, pos) != key {
		return nil
	}
	var p codexPayload
	json.Unmarshal(l.Payload, &p)
	sig, item := codexSig(l, p)
	evs, _ := codexEvents(sig, p, item)
	return evs
}

// claudeLineEvents are the events of the record key names among a transcript line's records.
func claudeLineEvents(line []byte, r *mendRow, key string, _ int64) []ev {
	_, role, _, _ := sessionFor(r.path)
	n, _ := strconv.Atoi(r.uuid[strings.LastIndexByte(r.uuid, ':')+1:])
	// the first record with that uuid as the walk reads the line and, on a broken line, as the walk before task 291 did,
	// the one an earlier version took (review c0bafc21e1661dec): of the two, the one whose event is the stored one
	// (review 8b56cc4af3fbb589). Never a later record: one a scoped copy kept after the stored one it left out could
	// match only up to a marker (advise trace-291f). Both matching and differing cannot be told apart: none is taken,
	// and mend leaves the event (review 5a158efde932ae57).
	firstOf := func(rs []row) []ev {
		// the first the import stores the event from: with a timestamp (publish review trace-cbe86841b13e-b907376ce57f)
		// and an event at that place (review 94848307992eb159)
		for i := range rs {
			if rs[i].UUID == key && rs[i].Timestamp != "" {
				if evs := parseRow(&rs[i], role == "subagent").events; n < len(evs) {
					return evs
				}
			}
		}
		return nil
	}
	matches := func(evs []ev) bool { return n >= 0 && n < len(evs) && r.sameAs(alarmOr(evs[n])) }
	rs, bad := records(line)
	now := firstOf(rs)
	if bad == 0 {
		return now
	}
	before := firstOf(earlierRecords(line))
	switch {
	case matches(now) && matches(before) && !reflect.DeepEqual(now[n], before[n]):
		return nil
	case matches(now) || before == nil:
		return now
	default:
		return before
	}
}

// sameAs says whether e, made from a line, is the stored event: of its kind (a relay's result, or an alarm made of
// one, was a tool result: the import names a result's tool from the session), its text and input starting as the
// stored ones do before their first marker.
func (r *mendRow) sameAs(e ev) bool {
	before := func(s string) string { return s[:strings.Index(s+"[REDACTED:", "[REDACTED:")] }
	sameText := strings.HasPrefix(e.text, before(r.text)) ||
		r.unformatted() && strings.HasPrefix(strings.ReplaceAll(e.text, "\n  ", "\n"), before(r.text)) // stored before task 219: further lines not indented (task 228)
	return (e.kind == r.kind || e.kind == "tool_result" && (r.kind == "relay" || r.kind == "alarm")) &&
		sameText && strings.HasPrefix(e.toolInput, before(r.input))
}

// gluedRun is what can be glued to a marker and still be a secret's: no blank, quote, backslash or bracket.
var gluedRun = regexp.MustCompile(`^[^\s"'\x60\\<>(){}\[\],;]+`)

// swallowGlued has what is glued to each marker of s join it: after a cookie's, the rest of its line, or of its JSON
// string when s is JSON (#154); after any other, a run gluedRun takes. A JSON text stays JSON.
func swallowGlued(s string) string {
	if i := wordThenObject(s); i > 0 { // a tool call as shown: its object read as JSON, as secretSpans reads it (review 532dfac0)
		return s[:i] + swallowGlued(s[i:])
	}
	inJSON := json.Valid([]byte(s))
	var b strings.Builder
	last := 0
	for _, m := range oldMarker.FindAllStringIndex(s, -1) {
		if m[0] < last {
			continue // inside what a cookie's marker took
		}
		end := gluedEnd(s, m[1], inJSON)
		if s[m[0]:m[1]] == "[REDACTED:cookie]" {
			end = stringEnd(s, m[1], inJSON)
		}
		b.WriteString(s[last:m[1]])
		last = end
	}
	b.WriteString(s[last:])
	return b.String()
}

// gluedEnd is where the run glued at at ends; an escape spelling a character the run takes (\u002e) goes on with it,
// in JSON (review b49c4181) and, when it is complete, in a text that is not, such as a tool call cut short (task 230).
func gluedEnd(s string, at int, inJSON bool) int {
	for {
		at += len(gluedRun.FindString(s[at:]))
		if at+1 >= len(s) || s[at] != '\\' || !inJSON && !completeEscape(s[at:]) {
			return at
		}
		text, n := unescape(s[at:])
		if gluedRun.FindString(text) != text {
			return at
		}
		at += n
	}
}

// completeEscape says e starts with \/ or a \u and 4 hex digits, the escapes that can spell a glued character, which
// unescape reads only whole.
func completeEscape(e string) bool {
	if strings.HasPrefix(e, `\/`) {
		return true
	}
	if len(e) < 6 || e[1] != 'u' {
		return false
	}
	_, err := strconv.ParseUint(e[2:6], 16, 16)
	return err == nil
}

// stringEnd is where the line from at ends, or in JSON the string: its closing quote.
func stringEnd(s string, at int, inJSON bool) int {
	for i := at; i < len(s); i++ {
		switch {
		case s[i] == '\n':
			return i
		case inJSON && s[i] == '\\':
			i++
		case inJSON && s[i] == '"':
			return i
		}
	}
	return len(s)
}
