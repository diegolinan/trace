package main

import "testing"

// Task 230: in a text that is not JSON (a tool call cut short) a complete escape spelling a character glued to a
// marker goes with it, as in JSON; an escape cut short or not hex stops the run and nothing panics.
func TestGluedEscapeOutsideJSON(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`cmd [REDACTED:sk-key]\u002eprivatevalue more`, `cmd [REDACTED:sk-key] more`},
		{`cmd [REDACTED:sk-key]abc\/def\u002Exyz more`, `cmd [REDACTED:sk-key] more`},
		{`cmd [REDACTED:sk-key]\u0020more`, `cmd [REDACTED:sk-key]\u0020more`}, // a blank spelled out ends the run
		{`cmd [REDACTED:sk-key]\n more`, `cmd [REDACTED:sk-key]\n more`},
		{`cmd [REDACTED:sk-key]\u00`, `cmd [REDACTED:sk-key]\u00`}, // cut inside the escape
		{`cmd [REDACTED:sk-key]\u00zzrest`, `cmd [REDACTED:sk-key]\u00zzrest`},
		{`cmd [REDACTED:sk-key]\`, `cmd [REDACTED:sk-key]\`},
	} {
		if got := swallowGlued(c.in); got != c.want {
			t.Errorf("swallowGlued(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
