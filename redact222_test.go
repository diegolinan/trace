package main

import (
	"strings"
	"testing"
)

// Task 222: in a text that is not JSON (a command, a log), a secret's key with escaped quotes (echo {\"password\":
// \"abc\"}), one level or more, goes with its value under one marker; with no closing quote on its line, to the line's
// end. A token's or key's value still needs 16 characters. Redacting twice changes nothing.
func TestEscapedSecretsInTextAreRedacted(t *testing.T) {
	const m = "[REDACTED:assigned-secret]"
	for _, c := range []struct{ in, want string }{
		{`echo {\"password\": \"abc\"}`, `echo {\"` + m + `}`},
		{`x {\\\"password\\\": \\\"abc\\\"} y`, `x {\\\"` + m + `} y`},                         // a level deeper
		{`echo {\"client_secret\": \"ab\\\"cd\"} next`, `echo {\"` + m + `} next`},             // a quote in it
		{`echo {\"password\": \"ab\\cd\"} next`, `echo {\"` + m + `} next`},                    // a backslash in it
		{"echo \\\"password\\\": \\\"abc def\nnext", "echo \\\"" + m + "\nnext"},               // no closing quote
		{`set passwd=\"hunter2\" ok`, `set ` + m + ` ok`},                                      // an assignment
		{`curl -d {\"api_key\": \"abcdefghijklmnopqrst\", \"n\": 1}`, `curl -d {\"` + m + `, \"n\": 1}`},
		{`x token=\"abcdefghijklmnopqrstu more`, `x ` + m + ` more`},                            // no closing quote: to the blank
		{`echo {\"token\": \"abc\"}`, `echo {\"token\": \"abc\"}`},                             // under 16 characters
		{`error: unexpected token: \"return\" here`, `error: unexpected token: \"return\" here`}, // a parser's words
		{`echo \"hello\"`, `echo \"hello\"`},
		{strings.Repeat(`\`, 15) + `"password` + strings.Repeat(`\`, 15) + `": ` + strings.Repeat(`\`, 15) + `"abc` + strings.Repeat(`\`, 15) + `" y`,
			strings.Repeat(`\`, 15) + `"` + m + ` y`}, // four levels deeper (review f8184956)
		{`x password: ` + strings.Repeat(`\`, 63) + `"abc def` + strings.Repeat(`\`, 63) + "\" y\nnext", "x " + m + "\nnext"}, // past five: to the line's end
	} {
		got := redacted(c.in)
		if got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.in, got, c.want)
		}
		if again := redacted(got); again != got {
			t.Errorf("%s: redacted twice: %s", c.in, again)
		}
	}
	for _, in := range []string{
		`echo {\"Cookie\": \"sid=hunter2\"} done`,
		`curl -d "{\"user\":\"ana\",\"password\":\"hunter2\"}" https://x`,
	} {
		if got := redacted(in); strings.Contains(got, "hunter2") || redacted(got) != got {
			t.Errorf("%s => %s", in, got)
		}
	}
}
