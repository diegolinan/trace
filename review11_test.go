package main

import (
	"strings"
	"testing"
)

// Review a93d21a4: text that is not JSON never panics on an escape cut short and keeps it as written; its escaped
// blanks are spelled out too, so a key after \n is found; an option group with a digit (curl -4d...) is an option group.
func TestTextEscapesCutShortAndBlanks(t *testing.T) {
	for _, s := range []string{`C:\u`, `x \u00`, `x \u12zz y`, `tail \`} {
		if got := redacted(s); got != s {
			t.Errorf("%q => %q", s, got)
		}
	}
	in := `Bash {"command":"echo x\nsk-` + "ABCDEFGHIJKLMNOPQRST1234 " + strings.Repeat("pad ", 1100)
	if got := redacted(clip(in, 4000)); strings.Contains(got, "ABCDEFGH") {
		t.Errorf("clipped: %.100s", got)
	}
	full := `Bash {"command":"a\u0041\n\"x\" \u00e9 \\ \/ \ud83d\ude00 password=\"abc def\" end"}`
	for i := range len(full) + 1 { // every cut of a text full of escapes: none panics
		redacted(full[:i])
		shownText(full[:i], false)
	}
	key := "sk-" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv"
	if got := redacted("curl -4d" + key + " x"); got != "curl -4d[REDACTED:sk-key] x" {
		t.Errorf("-4d: %s", got)
	}
}
