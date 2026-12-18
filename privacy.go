package main

import (
	"errors"
	"fmt"
	"strings"
)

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
	return "(cannot be read)"
}
