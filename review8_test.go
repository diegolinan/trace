package main

import (
	"strings"
	"testing"
)

// Review 4b9ae99d: a marked old tool call with no line and a long input, whose shown text was clipped (not JSON), gets
// that text made again from the input the mend redacts.
func TestMendRebuildsAClippedMarkedToolCall(t *testing.T) {
	f := newMutFix(t)
	f.write(t, "s1.jsonl", mutLines(mutUser("u1", 0, "hello")))
	f.importAll(t)
	in := `{"command":"echo [REDACTED:sk-key] s\u006b-` + "ABCDEFGHIJKLMNOPQRST1234 " + strings.Repeat("pad ", 1200) + `"}`
	mustExec(t, f.db, `insert into event(session_id, seq, ts, speaker, kind, text, tool_name, tool_input) select session_id, 9, ts, 'assistant', 'tool_call', ?, 'Bash', ? from event where uuid = 'u1:0'`,
		"Bash "+clip(in, 4000), in)
	mend213(t, f)
	var text, input string
	f.db.QueryRow(`select text, tool_input from event where seq = 9`).Scan(&text, &input)
	if strings.Contains(text, "ABCDEFGH") || strings.Contains(input, "ABCDEFGH") || !strings.HasPrefix(text, "Bash {") {
		t.Errorf("text %.120s\ninput %.120s", text, input)
	}
}

// Review 532dfac0: in a tool call as shown, a fragment glued to an old marker through an escape is the secret's too.
func TestSwallowGluedInAToolCall(t *testing.T) {
	in := `Bash {"command":"[REDACTED:sk-key]\u002e` + frag213 + `"}`
	if got := shownText(in, false); strings.Contains(got, frag213) || got != `Bash {"command":"[REDACTED:sk-key]"}` {
		t.Errorf("%s => %s", in, got)
	}
}
