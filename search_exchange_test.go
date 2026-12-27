package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// exchangeStore is one session of two exchanges, with what must never come through a hit's context: thinking,
// injected text and a secret. (An excluded session needs no case: a hit's exchange is read from the hit's own
// session, whose hits search does not show.)
func exchangeStore(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const ts = "2026-11-10T10:30:00.000Z"
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('cccccccc-ex', 'claude-code', 'project:w', 'C:\w', ?, ?)`, ts, ts)
	for i, e := range []struct{ sid, speaker, kind, text string }{
		{"cccccccc-ex", "user", "prompt", "please ship the zebra build " + strings.Repeat("w", 300)},
		{"cccccccc-ex", "assistant", "thinking", "THINKNONCE about zebra"},
		{"cccccccc-ex", "assistant", "tool_call", "Bash deploy zebra"},
		{"cccccccc-ex", "user", "injected", "INJECTNONCE reminder"},
		{"cccccccc-ex", "assistant", "reply", "Shipped the zebra build, all green"},
		{"cccccccc-ex", "user", "prompt", "now tell me about kumquat"},
		{"cccccccc-ex", "assistant", "reply", "kumquat key sk-ant-api03-" + strings.Repeat("A", 40)},
	} {
		mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text) values (?, ?, ?, ?, ?, ?)`, e.sid, i+1, ts, e.speaker, e.kind, e.text)
	}
	return root
}

// SPEC Q6 (task 239): each hit shows the user's message that opened its exchange and the agent's last text in it.
func TestSearchHitExchange(t *testing.T) {
	root := exchangeStore(t)
	never := []string{"THINKNONCE", "INJECTNONCE", "AAAAAAAAAAAAAAAAAAAA"}
	search := func(args ...string) string {
		t.Helper()
		out, _ := traceOut(t, root, 0, append([]string{"search"}, args...)...)
		for _, n := range never {
			if strings.Contains(out, n) {
				t.Fatalf("search %v shows %s:\n%s", args, n, out)
			}
		}
		return out
	}
	// a tool call: its exchange's user message, cut, and the agent's last text
	out := search("Bash", "deploy")
	if !strings.Contains(out, "  > user: please ship the zebra build "+strings.Repeat("w", 172)+"…") ||
		!strings.Contains(out, "  < agent: Shipped the zebra build, all green") {
		t.Fatalf("a tool call's exchange:\n%s", out)
	}
	// the agent's last text itself: only the user's message
	if out = search("Shipped", "green"); !strings.Contains(out, "  > user: please ship") || strings.Contains(out, "< agent:") {
		t.Fatalf("the agent's last text:\n%s", out)
	}
	// the user's message itself: only the agent's reply, redacted
	if out = search("now", "tell", "kumquat"); strings.Contains(out, "> user:") || !strings.Contains(out, "  < agent: kumquat key [REDACTED") {
		t.Fatalf("the user's message:\n%s", out)
	}
	// -oneline: one line per hit, no context, the hint still last
	out = search("-oneline", "zebra")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if strings.Contains(out, "> user:") || strings.Contains(out, "< agent:") || !strings.HasPrefix(lines[len(lines)-1], showHint) || len(lines) != 4 {
		t.Fatalf("-oneline:\n%s", out)
	}
	if !strings.Contains(lines[0], "[cccccccc #") || len([]rune(lines[0])) > 220 {
		t.Fatalf("-oneline line:\n%s", lines[0])
	}
}
