package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
)

// replacedBySQL is a record's replacement as rule list and lesson list show it: 0 for none, its id when it is another
// record of the same table, -1 for any other stored value (task 206).
func replacedBySQL(alias, table string) string {
	by := alias + ".replaced_by"
	return `case when ` + by + ` is null then 0 when typeof(` + by + `) = 'integer' and exists(select 1 from ` + table +
		` x where x.id = ` + by + ` and x.id != ` + alias + `.id) then ` + by + ` else -1 end`
}

// byNewest orders two stored times newest first as instants, so an offset other than Z sorts right; a time TRACE did
// not write (readable) comes first, never dropped as old; for a stable sort over rows read by id desc, the id breaks
// ties (release review of 206).
func byNewest(a, b string) int {
	at, aerr := time.Parse(time.RFC3339Nano, a)
	bt, berr := time.Parse(time.RFC3339Nano, b)
	ar, br := aerr == nil && readable(a), berr == nil && readable(b)
	switch {
	case ar != br && !ar:
		return -1
	case ar != br:
		return 1
	case !ar:
		return 0
	}
	return bt.Compare(at)
}

// flagSQL is a stored 0 or 1 as TRACE writes it, else -1: database/sql would read 't' or 'false' as a bool (task 206).
func flagSQL(col string) string {
	return `case when typeof(` + col + `) = 'integer' and ` + col + ` in (0, 1) then ` + col + ` else -1 end`
}

// inStoredFolder is inFolder for a folder read from the store: one TRACE did not write is in no folder, since inFolder
// cleans it first (task 206, Codex).
func inStoredFolder(stored, cwd string) bool { return matchable(stored) && inFolder(stored, cwd) }

// matchable says whether a stored folder may be compared with this system's folders: one TRACE writes, absolute here,
// and left as it is by cleaning (separators and a trailing one aside), since a device prefix, a leading // or a ..
// would turn another system's path into this one's (Codex).
func matchable(stored string) bool {
	slash := func(p string) string { return strings.TrimRight(filepath.ToSlash(p), "/") } // a backslash is a name's on Unix (Codex)
	// a doubled separator or a . inside drops out: os.Getwd returns $PWD as typed (Codex); a leading pair stays, so a
	// network path off Windows still differs from its cleaned form
	s := slash(stored)
	head := s[:min(1, len(s))]
	if strings.HasPrefix(s, "//") {
		head = "//"
	}
	s = head + strings.Join(slices.DeleteFunc(strings.Split(s[len(head):], "/"), func(e string) bool { return e == "" || e == "." }), "/")
	return storedPath(stored) && filepath.IsAbs(stored) && slash(filepath.Clean(stored)) == s
}

// storedPath says whether a stored folder is one TRACE writes: absolute on Windows or elsewhere (a store can hold both,
// config.go roleFor), with no control character (task 206).
func storedPath(p string) bool {
	drive := len(p) > 2 && unicode.IsLetter(rune(p[0])) && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
	unix := runtime.GOOS != "windows" && strings.HasPrefix(p, "/") // where a backslash is part of a name; Windows reads both (Codex)
	dots := slices.ContainsFunc(strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' && !unix }),
		func(e string) bool { return e == ".." }) // inFolder would clean it away, out of the folder (Codex); a . stays in it
	return (drive || strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`)) && !dots && !strings.ContainsFunc(p, unicode.IsControl)
}

// scanMarks start a database/sql scan diagnostic, which prints the stored value it could not convert.
var scanMarks = []string{"sql: Scan error on column index", "converting driver.Value type", "unsupported Scan, storing driver.Value type"}

// shown is err as an agent may read it: what TRACE wrote before a scan diagnostic, and the diagnostic replaced whole,
// whatever the column type (task 161). The fixed messages at each read are the rule; this is the backstop.
func shown(err error) string {
	msg := err.Error()
	if errors.As(err, new(saidWhole)) { // built from values TRACE checked, a criterion's words among them: no diagnostic in it
		return msg
	}
	for _, mark := range scanMarks {
		if i := strings.Index(msg, mark); i >= 0 {
			msg = msg[:i] + "a stored value cannot be read"
		}
	}
	return msg
}

// saidWhole is an error TRACE built whole from checked values, such as task done's refusal quoting the user's
// criteria: shown leaves it as it is.
type saidWhole struct{ msg string }

func (e saidWhole) Error() string { return e.msg }

// unread is the fixed error for a stored value of task that cannot be read as TRACE wrote it: the task and what, never
// the value.
func unread(task any, what string) error {
	return fmt.Errorf("task %v: %s %w", task, what, errUnread)
}

// errUnread marks a row TRACE read but cannot use, as against a query that failed: a reader of many rows can mark the
// one and go on.
var errUnread = errors.New("cannot be read")

// storedLevel and storedKind check an enum read from the store: only a value TRACE writes passes.
func storedLevel(level string) bool { return levelRank(level) >= 0 }
func storedKind(kind string) bool   { return kind == "" || kinds[kind] }

// keptSize checks the kind and points a size change keeps: replaced ones are checked as the user typed them, so a
// malformed stored one can still be replaced ("" and 0 for the ones replaced).
func keptSize(id, kind string, points int) error {
	if !storedKind(kind) || points != 0 && !fibonacci[points] {
		return unread(id, "its stored kind or points")
	}
	return nil
}

// everyShown is a stored repeat as shown: one TRACE writes, else a fixed word.
func everyShown(every string) string {
	_, err := everyStep(every)
	return known(every, err == nil)
}

// known is s when it is one TRACE writes, else a fixed word.
func known(s string, ok bool) string {
	if ok {
		return s
	}
	return unreadWord
}

// unreadWord stands in an output for a stored value TRACE did not write (task 206).
const unreadWord = "(cannot be read)"
