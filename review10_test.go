package main

import (
	"strings"
	"testing"
)

// Review b7a92d03: a text that is not JSON (a tool call clipped at 4,000 characters) is read with its \u escapes
// spelled out too, so an escaped key in it is found; and a key glued to a run of short options ending in one that
// carries data (curl -sdsk-...) is found as after -d.
func TestEscapesInTextAndCombinedOptions(t *testing.T) {
	in := `Bash {"command":"echo s\u006b-` + "ABCDEFGHIJKLMNOPQRST1234 " + strings.Repeat("pad ", 1100)
	if got := shownText(clip(in, 4000), false); strings.Contains(got, "ABCDEFGH") {
		t.Errorf("clipped tool call: %.100s", got)
	}
	key := "sk-" + "proj-Ab3dEf6hIj9kLm2nOp5qRs8tUv"
	for in, want := range map[string]string{
		"curl -sd" + key + " x":  "curl -sd[REDACTED:sk-key] x",
		"curl -sLd" + key + " x": "curl -sLd[REDACTED:sk-key] x",
	} {
		if got := redacted(in); got != want {
			t.Errorf("%s => %s", in, got)
		}
	}
	if s := "run it with -xyzask-" + "the-user-question-about-tests-first"; redacted(s) != s {
		t.Errorf("%s => %s", s, redacted(s))
	}
}
