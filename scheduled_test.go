package main

import (
	"encoding/json"
	"testing"
)

// A cron-fired turn is never the user's words, whatever shape the row has; a tool result in it and an alarm's
// marker keep their own filing.
func TestScheduledRowIsNotAPrompt(t *testing.T) {
	cases := []struct{ name, line, want string }{
		{"string", `{"type":"user","turnOrigin":"scheduled","message":{"role":"user","content":"check the build"}}`, "harness/boundary"},
		{"array", `{"type":"user","turnOrigin":"scheduled","message":{"role":"user","content":[{"type":"text","text":"check the build"}]}}`, "harness/boundary"},
		{"meta", `{"type":"user","turnOrigin":"scheduled","isMeta":true,"message":{"role":"user","content":"check the build"}}`, ""},
		{"tool result", `{"type":"user","turnOrigin":"scheduled","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`, "tool/tool_result"},
		{"alarm", `{"type":"user","turnOrigin":"scheduled","message":{"role":"user","content":"TRACE alarm: task 3.\ntrace-alarm:3:0123456789abcdef"}}`, "program/alarm"},
		{"quoted marker", `{"type":"user","turnOrigin":"scheduled","message":{"role":"user","content":"wake trace-alarm:3:0123456789abcdef"}}`, "harness/boundary"}, // task 159
		{"human", `{"type":"user","turnOrigin":"human","message":{"role":"user","content":"check the build"}}`, "user/prompt"},
	}
	for _, c := range cases {
		var r row
		if err := json.Unmarshal([]byte(c.line), &r); err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, e := range parseRow(&r, false).events {
			e = alarmOr(e)
			got += e.speaker + "/" + e.kind
		}
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// A cron turn never counts as typed for the status line and the request nudge, an alarm's included.
func TestScheduledRowIsNotTyped(t *testing.T) {
	for _, text := range []string{"check the build", "wake trace-alarm:3:0123456789abcdef"} {
		var r row
		line, _ := json.Marshal(map[string]any{"type": "user", "turnOrigin": "scheduled", "message": map[string]any{"role": "user", "content": text}})
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		if typedRow(&r) {
			t.Errorf("a scheduled row counted as typed: %q", text)
		}
	}
}

// An accepted suggestion on a cron turn is still the cron's.
func TestScheduledBeatsSuggestion(t *testing.T) {
	var r row
	json.Unmarshal([]byte(`{"type":"user","turnOrigin":"scheduled","promptSource":"suggestion_accepted","message":{"role":"user","content":"check the build"}}`), &r)
	if es := parseRow(&r, false).events; len(es) != 1 || es[0].kind != "boundary" {
		t.Errorf("scheduled suggestion: %+v", es)
	}
}
