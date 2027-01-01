package main

import (
	"encoding/json"
	"testing"
)

// kinds159 is how parseRow and alarmOr file one transcript line, as the import stores it.
func kinds159(t *testing.T, line string) string {
	t.Helper()
	var r row
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, e := range parseRow(&r, false).events {
		e = alarmOr(e)
		got += e.speaker + "/" + e.kind + " "
	}
	return got
}

func typed159(t *testing.T, line string) bool {
	t.Helper()
	var r row
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		t.Fatal(err)
	}
	return typedRow(&r)
}

const mark159 = "trace-alarm:3:0123456789abcdef"

// Task 159 (1): the /loop notice as Claude Code writes it (a meta user row, no turnOrigin; seen 12/12 to 24/12) is the
// harness's, stored so, in its other shapes too, and never typed.
func TestLoopNoticeIsTheHarness(t *testing.T) {
	notice := "[1 prior /loop wakeup found nothing actionable; loop is healthy.]"
	for name, line := range map[string]string{
		"meta":   `{"type":"user","isMeta":true,"message":{"role":"user","content":"` + notice + `"}}`,
		"string": `{"type":"user","message":{"role":"user","content":"` + notice + `"}}`,
		"array":  `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"` + notice + `"}]}}`,
	} {
		if got := kinds159(t, line); got != "harness/boundary " {
			t.Errorf("%s: %q, want harness/boundary", name, got)
		}
		if typed159(t, line) {
			t.Errorf("%s: the /loop notice counted as typed", name)
		}
	}
}

// Task 159 (2): a marker counts as the alarm's only in the alarm's envelope (SPEC A9); quoted in other words it stays
// the words of whoever wrote them, alike in the import and in typedRow.
func TestAlarmEnvelopeOnly(t *testing.T) {
	for _, c := range []struct {
		text, want string
		typed      bool
	}{
		{"why did this fire? " + mark159, "user/prompt ", true},
		{"TRACE alarm: task 3.\n" + mark159, "program/alarm ", false},
		{"Another Claude session sent a message: <cross-session-message from-name=\"TRACE alarm\" from-mode=\"bypass\">\nTRACE alarm: task 3.\n" + mark159 + "\n</cross-session-message>", "program/alarm ", false},
		{"TRACE: task 3 was delivered to this session.\n" + mark159, "program/alarm ", false},
		{"TRACE alarm: task 3, with no marker", "user/prompt ", true},
	} {
		line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": c.text}})
		if got := kinds159(t, string(line)); got != c.want {
			t.Errorf("%q stored as %q, want %q", c.text, got, c.want)
		}
		if got := typed159(t, string(line)); got != c.typed {
			t.Errorf("%q typed %v, want %v", c.text, got, c.typed)
		}
	}
	// a cron's prompt quoting a marker is still the cron's, not the alarm's
	if got := kinds159(t, `{"type":"user","turnOrigin":"scheduled","message":{"role":"user","content":"wake `+mark159+`"}}`); got != "harness/boundary " {
		t.Errorf("a scheduled quote: %q", got)
	}
	if !alarmText("Stop hook feedback:\n" + mark159) {
		t.Error("the stop hook's reason as Claude Code wraps it")
	}
}

// Task 159 (3): a prompt a program sent (claude -p, an SDK) is never typed, nor an accepted suggestion in it.
func TestProgramPromptIsNotTyped(t *testing.T) {
	for name, line := range map[string]string{
		"sdk":        `{"type":"user","entrypoint":"sdk-cli","message":{"role":"user","content":"check the build"}}`,
		"suggestion": `{"type":"user","entrypoint":"sdk-cli","promptSource":"suggestion_accepted","message":{"role":"user","content":"check the build"}}`,
	} {
		if typed159(t, line) {
			t.Errorf("%s: a program's prompt counted as typed", name)
		}
	}
	if !typed159(t, `{"type":"user","entrypoint":"cli","message":{"role":"user","content":"check the build"}}`) {
		t.Error("a person's prompt did not count as typed")
	}
}

// Task 159 (4): a hand-back is one in both shapes, in a cron's row too.
func TestHandbackBothShapes(t *testing.T) {
	msg := "<agent-message from=\"a\">done</agent-message>"
	for name, line := range map[string]string{
		"string":           `{"type":"user","message":{"role":"user","content":"` + esc159(msg) + `"}}`,
		"array":            `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"` + esc159(msg) + `"}]}}`,
		"scheduled string": `{"type":"user","turnOrigin":"scheduled","message":{"role":"user","content":"` + esc159(msg) + `"}}`,
		"scheduled array":  `{"type":"user","turnOrigin":"scheduled","message":{"role":"user","content":[{"type":"text","text":"` + esc159(msg) + `"}]}}`,
	} {
		if got := kinds159(t, line); got != "subagent/handback " {
			t.Errorf("%s: %q, want subagent/handback", name, got)
		}
	}
}

func esc159(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// Review e178565d4759a0d1: an alarm's message split over text blocks is still the alarm's, one event, in the import
// and in typedRow; a tool result beside it keeps its own filing.
func TestAlarmSplitOverBlocks(t *testing.T) {
	line := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"TRACE alarm: task 3.\n"},{"type":"text","text":"` + mark159 + `"},{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`
	if got := kinds159(t, line); got != "program/alarm tool/tool_result " {
		t.Errorf("stored as %q", got)
	}
	if typed159(t, line) {
		t.Error("a split alarm counted as typed")
	}
}

// Review 4c4c8406b867d6fd: the joined alarm stands where its first block stood, after a tool result before it; in a
// subagent's own transcript the parent agent's blocks stay as they were, a quoted envelope included.
func TestAlarmSplitKeepsOrderAndTheAgentsWords(t *testing.T) {
	line := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"},{"type":"text","text":"TRACE alarm: task 3.\n"},{"type":"text","text":"` + mark159 + `"}]}}`
	if got := kinds159(t, line); got != "tool/tool_result program/alarm " {
		t.Errorf("stored as %q", got)
	}
	var r row
	json.Unmarshal([]byte(`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"TRACE alarm: task 3.\n"},{"type":"text","text":"`+mark159+`"}]}}`), &r)
	got := ""
	for _, e := range parseRow(&r, true).events {
		got += alarmOr(e).speaker + "/" + alarmOr(e).kind + " "
	}
	if got != "assistant/prompt assistant/prompt " {
		t.Errorf("in a subagent's transcript: %q", got)
	}
}

// Review 02b63c7470b3c9d4: only the blocks that make up the alarm's envelope are joined; a hand-back after it stays one.
func TestAlarmSplitStopsAtItsMarker(t *testing.T) {
	line := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"TRACE alarm: task 3.\n"},{"type":"text","text":"` + mark159 + `"},{"type":"text","text":"<agent-message from=\"a\">done</agent-message>"}]}}`
	if got := kinds159(t, line); got != "program/alarm subagent/handback " {
		t.Errorf("stored as %q", got)
	}
}

// Review ea0e35c3ee5be9a3: a closing tag alone in the next block is the alarm's; a block that opens another envelope
// ends the search, so a question before the alarm stays the person's.
func TestAlarmSplitCloseAndNextEnvelope(t *testing.T) {
	closing := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"<cross-session-message from-name=\"TRACE alarm\" from-mode=\"bypass\">\nTRACE alarm: task 3."},{"type":"text","text":"` + mark159 + `"},{"type":"text","text":"</cross-session-message>"}]}}`
	if got := kinds159(t, closing); got != "program/alarm " || typed159(t, closing) {
		t.Errorf("closing tag: %q", got)
	}
	question := `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"TRACE alarm: what does this mean?"},{"type":"text","text":"TRACE alarm: task 3."},{"type":"text","text":"` + mark159 + `"}]}}`
	if got := kinds159(t, question); got != "user/prompt program/alarm " || !typed159(t, question) {
		t.Errorf("a question before the alarm: %q", got)
	}
}
