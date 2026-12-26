package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// Task 214 (Diego's decision #154): a cookie header goes from its first pair to the end of its line, or, in a text
// that is valid JSON as a whole, to the end of the JSON string it stands in; what is on the next line, and the JSON
// fields after, stay. Every input any review round found leaking is here: none keeps the secret. Each case: the text,
// what must not stay, and what must end the redacted text ("" for "[REDACTED:cookie]" at its end).
func TestCookieHeaderToItsLineEnd(t *testing.T) {
	const priv = "private" + "value"
	const amp = `\` + "u0026" // JSON escapes, in parts so no tool decodes them
	const slash = `\` + "/"
	const tab = `\` + "t"
	const sp = `\` + "u0020"
	for _, c := range []struct{ text, gone, keep string }{
		{"curl -H 'Cookie:a=1; sid=" + priv + "'", priv, ""},
		{"Cookie: user's_pref=dark; sid=" + priv, priv, ""},
		{"Cookie: user`s_pref=dark; sid=" + priv, priv, ""},
		{"Cookie: theme=dark'; sid=" + priv, priv, ""},
		{"Cookie: sid=abc'&" + priv, priv, ""},
		{"curl -H 'Cookie: sid=" + priv + "'|tee report.txt", priv, ""},
		{"curl -H 'Cookie: sid=abc'&" + priv, priv, ""},
		{`curl -H "Cookie: user's=1; sid=` + priv + `" -o x`, priv, ""},
		{`curl -H 'Cookie: user'\''s=1; sid=` + priv + `' -o x`, priv, ""},
		{"Use `Cookie: user's=1; sid=" + priv + "` then restart.", priv, ""},
		{"Use ``Cookie: theme=dark`; sid=" + priv + "`` here.", priv, ""},
		{"curl.exe -H 'Cookie: theme=it''s; sid=" + priv + "' -o x", priv, ""},
		{"curl.exe -H \"Cookie: theme=`\"dark`\"; sid=" + priv + "\" -o x", priv, ""},
		{`curl -H "Cookie: a=foo` + `\` + `nbar; sid=` + priv + `" -o x`, priv, ""},
		{"'Cookie: sid=abc'.x" + priv + "; session=" + priv + "'", priv, ""},
		{"Cookie:sid=abc'" + priv, priv, ""},
		{"curl -H Cookie:sid=abc'&" + priv + "'", priv, ""},
		{`curl -H "Cookie: sid="` + priv + `""`, priv, ""},
		{`curl -H "Cookie: theme=""; sid=` + priv + `" -o x`, priv, ""},
		{`curl -H "Cookie: sid=abc""&` + priv + `"`, priv, ""},
		{`curl -H 'Cookie: sid=abc':` + priv, priv, ""},
		{`curl -H 'Cookie: sid='"` + priv + `" -o report.txt`, priv, ""},
		{`curl -H 'Cookie: theme='"dark"'; sid=` + priv + `' -o x`, priv, ""},
		{`curl -H 'Cookie: sid=abc'\&` + priv, priv, ""},
		{`curl -H "Cookie: theme="a:b"; sid=` + priv + `" -o x`, priv, ""},
		{"'Cookie: a:b=1; sid=" + priv + "'", priv, ""},
		{`INFO {"text":"Cookie: sid=` + priv + `","timeout":30}`, priv, ""}, // JSON inside a log line: its line's end
		{"Set-Cookie: a=1; Path=/; sid=" + priv, priv, ""},
		{"curl -H Cookie: sid=" + priv + "; true; MODE=debug show_mode", priv, ""},
		{"curl -H 'Cookie: sid=" + priv + "\nnext line", priv, "]\nnext line"}, // the next line stays
		{`curl -H "Cookie: "sid"=` + priv + `"`, priv, ""},                       // quotes in a name (Codex)
		{`[REDACTED:cookie]; "sid"=` + priv, priv, ""},                           // v0.3.117's, before a quoted name (Codex)
		{`{"text":"GET / HTTP/1.1\r\nCookie: sid=` + priv + `\r\nHost: x"}`, priv, `]\r\nHost: x"}`}, // after a JSON-escaped line end (Codex), to the next
		{`{"text":"a\tSet-Cookie: sid=` + priv + `"}`, priv, `]"}`},              //
		{"curl -HCookie:sid=" + priv + " https://example.test", priv, ""},        // glued to curl's -H (Codex)
		{"curl -H '[REDACTED:cookie]&" + priv + "'", priv, ""},                   // v0.3.117 stopped at a shell operator (Codex)
		{"curl -H [REDACTED:cookie]|tee " + priv, priv, ""},                      //
		{"curl -H [REDACTED:cookie]'" + priv + "'", priv, ""},                    // or a quote glued to more (Codex)
		{`curl -H [REDACTED:cookie]"` + priv + `"`, priv, ""},                    //
		{`{"command":"curl -H \"[REDACTED:cookie]` + amp + priv + `; sid=` + priv + `\""}`, priv, `]"}`}, // \ alone is no \" close (Codex)
		{`{"text":"[REDACTED:cookie]; \"sid\"=` + priv + `"}`, priv, `]"}`},     // a JSON-escaped quoted name (Codex)
		{`curl -H '[REDACTED:cookie]'"` + priv + `"`, priv, ""},                  // a close glued to another piece (Codex)
		{`curl -H [REDACTED:cookie]\n` + priv, priv, ""},                         // outside JSON \n is a shell escape (Codex)
		{`curl -H Cookie:\ sid=` + priv, priv, ""},                               // a shell-escaped space (Codex)
		{`curl -H '[REDACTED:cookie]'\ ` + priv, priv, ""},                       // after an old marker's quote too (Codex)
		{"curl -H Cookie:\\\tsid=" + priv, priv, ""},                              // a shell-escaped tab (Codex)
		{`curl -H Cookie:" sid=` + priv + `"`, priv, ""},                          // a quote, then the blank (Codex)
		{`curl -H 'Cookie:'" sid=` + priv + `"`, priv, ""},                        // quotes, then the blank (Codex)
		{`curl -H 'Cookie':\ sid=` + priv, priv, ""},                              // a quote before the colon (Codex)
		{`curl -H Cookie\:\ sid=` + priv, priv, ""},                               // a shell-escaped colon (Codex)
		{`curl -H Cookie:sid\=` + priv, priv, ""},                                 // a shell-escaped = (Codex)
		{"Set-Cookie: sid = " + priv + "; Path=/", priv, ""},                      // blanks around the = (Codex)
		{`curl -H "Cookie: sid "=` + priv, priv, ""},                              // and quotes (Codex)
		{`{"command":"curl -H 'Cookie: sid '\\=` + priv + `"}`, priv, `]"}`},       // and a shell-escaped = in JSON (Codex)
		{"[REDACTED:cookie]; user's_pref = " + priv, priv, ""},                    // v0.3.117's, blanks before = (Codex)
		{`[REDACTED:cookie]; user's_pref\=` + priv, priv, ""},                     // or a shell-escaped = (Codex)
		{`curl -H 'Cookie:'\theme=` + priv, priv, ""},                             // in text \t is a shell's t (Codex)
		{"{'Cookie': 'sid=" + priv + "'}", priv, ""},                              // a Python dict's key (Codex), to the end
		{`{"text":"{'Cookie': 'user\\'s_pref=` + priv + `'}"}`, priv, `]"}`},       // in JSON, to its string's end (Codex)
		{`{"text":"{'Cookie': \"sid=` + priv + `\"}"}`, priv, `]"}`},              // or a JSON-escaped double-quoted value (Codex)
		{"Cookie: '' =" + priv, priv, ""},                                         // '' is a name (Codex)
		{`curl -H '[REDACTED:cookie]"; sid=` + priv + `'`, priv, ""},              // v0.3.117's, a " before its ; (Codex)
		{`curl -H '[REDACTED:cookie]" ; sid=` + priv + `'`, priv, ""},             // and a blank (Codex)
		{"[REDACTED:cookie]; sid = " + priv, priv, ""},                            // v0.3.117's, a blank before = (Codex)
		{`[REDACTED:cookie]; sid\=` + priv, priv, ""},                             // or a shell-escaped = (Codex)
		{`[REDACTED:cookie]; s\id\=` + priv, priv, ""},                            // and an escape in the name (Codex)
		{`[REDACTED:cookie]; s\id=` + priv, priv, ""},                             // or only there (Codex)
		{`curl -H "Cookie":" "sid=` + priv, priv, ""},                             // a JSON key's shape in a shell argument (Codex)
		{`curl -H Cookie:$' sid=` + priv + `'`, priv, ""},                         // a shell's $'...' (Codex)
		{`{"command":"curl -H Cookie:$' sid=` + priv + `'"}`, priv, `]"}`},        //
		{`{"Set-Cookie": ['sid=abc]` + priv + `', 'session=` + priv + `']}`, priv, ""}, // a double-quoted key's Python list (Codex)
		{"curl -sHCookie:sid=" + priv + " https://example.test", priv, ""},        // curl's -H among short options (Codex)
		{"curl -4HCookie:sid=" + priv + " https://example.test", priv, ""},        // a digit's too (Codex)
		{`curl "-HCookie:sid=` + priv + `" https://example.test`, priv, ""},       // after a quote (Codex)
		{"curl -#HCookie:sid=" + priv + " https://example.test", priv, ""},        // any short option (Codex)
		{`{"command":"curl\t-HCookie:sid=` + priv + `"}`, priv, `]"}`},             // after a JSON tab (Codex)
		{"curl -" + strings.Repeat("s", 39) + "HCookie:sid=" + priv, priv, ""},    // after many options (Codex)
		{`{"command":"curl\` + "u0020-HCookie:sid=" + priv + `"}`, priv, `]"}`},   // after a JSON-escaped space (Codex)
		{"{'Set-Cookie': ['sid=abc]" + priv + "', 'session=" + priv + "']}", priv, ""}, // a Python dict's list too (Codex)
		{"{'Set-Cookie': [ 'sid=abc]" + priv + "', 'session=" + priv + "']}", priv, ""}, //
		{`{"text":"{\"Set-Cookie\": [\"sid=` + priv + `\", \"session=` + priv + `\"]}","timeout":30}`, priv, `]","timeout":30}`}, // JSON in a JSON string (Codex)
		{`{"text":"{\"Set-Cookie\": [ \"sid=` + priv + `\", \"session=` + priv + `\"]}","timeout":30}`, priv, `]","timeout":30}`}, // a blank after its [ (Codex)
		{`{"text":"x [REDACTED:cookie]; \"sid\"=` + priv + `"}`, priv, `]"}`},     // v0.3.117's before a JSON-escaped quoted name (Codex)
		{`{"command":"curl -H \"Cookie: sid \"=` + priv + `"}`, priv, `]"}`},      //
		{`{"text":"Set-Cookie: sid = ` + priv + `; Path=/"}`, priv, `]"}`},        //
		{`{"command":"curl -H Cookie:\\\t' sid=` + priv + `'"}`, priv, `]"}`},     // a shell-escaped tab in JSON (Codex)
		{`{"command":"curl -H Cookie:sid\\=` + priv + `"}`, priv, `]"}`},          //
		{`{"command":"curl -H Cookie\\:\\ sid=` + priv + `"}`, priv, `]"}`},       // and its JSON form
		{`{"command":"curl -H \"Cookie\":\\ sid=` + priv + `"}`, priv, `]"}`},     // (an unescaped blank would end the argument)
		{`curl -H Cookie:" "' sid=` + priv + `'`, priv, ""},                       // quotes and blanks in turn (Codex)
		{`curl -H Cookie:" [REDACTED:cookie]; sid=` + priv + `"`, priv, ""},       // and a marker after them (Codex)
		{`{"command":"curl -H Cookie:\" \"' sid=` + priv + `'"}`, priv, `]"}`},    //
		{`{"command":"curl -H 'Cookie:'\" sid=` + priv + `\""}`, priv, `]"}`},     //
		{`{"command":"curl -H Cookie:\" sid=` + priv + `\""}`, priv, `]"}`},       //
		{`{"command":"curl -H Cookie:\\ sid=` + priv + `"}`, priv, `]"}`},        // and its JSON form
		{`{"text":"x [REDACTED:cookie]` + amp + priv + `; sid=` + priv + `"}`, priv, `]"}`}, // or at a backslash (Codex)
		// stored by v0.3.117 (the mend reads them again)
		{"[REDACTED:cookie]'; sid=" + priv, priv, ""},
		{`"[REDACTED:cookie]'; sid=` + priv + `"`, priv, `]"`}, // a JSON string: to its end
		{"[REDACTED:cookie]; user's_pref=" + priv, priv, ""},
		{"[REDACTED:cookie]; a" + amp + "b=" + priv, priv, ""},
		{"curl -H '[REDACTED:cookie]; sid=" + priv + "' -o x", priv, ""},
		{`curl -H "[REDACTED:cookie]; sid=` + priv + `" -o x`, priv, ""},
		// a text that is valid JSON as a whole: to the end of the JSON string, the fields after it stay
		{`{"command":"curl -H \"Cookie: user's=1; sid=` + priv + `\" | tee x"}`, priv, `]"}`},
		{`{"command":"curl -H 'Cookie: sid=` + priv + `","timeout":30}`, priv, `]","timeout":30}`},
		{`{"a":"curl -H 'Cookie: sid=` + priv + `","b":"curl -H 'Cookie: tok=x` + priv + `"}`, priv, `]","b":"curl -H '[REDACTED:cookie]"}`},
		{`{"text":"Cookie: a` + amp + `b=dark; sid=` + priv + `"}`, priv, `]"}`},
		{`{"text":"Cookie: a` + slash + `b=dark; sid=` + priv + `"}`, priv, `]"}`},
		{`{"command":"curl -H \"Cookie:a` + amp + `b=abc&` + priv + `\" -o x"}`, priv, `]"}`},
		{"{\"text\":\"Cookie: sid=abc`\",\"timeout\":30}", "abc", `]","timeout":30}`},
		{`{"command":"curl -H 'Cookie:` + tab + `sid=` + priv + `'"}`, priv, `]"}`},
		{`{"text":"x Cookie: a=1;` + tab + `sid=` + priv + `"}`, priv, `]"}`},
		{`{"text":"Cookie:` + sp + `sid=` + priv + `"}`, priv, `]"}`},
		{`{"text":"x Cookie: a=\"foo` + amp + `bar\"; sid=` + priv + `"}`, priv, `]"}`},
		{`{"command":"curl -H \"Cookie: sid=\"\"` + priv + `\" -o x"}`, priv, `]"}`},
		{`{"command":"curl -H 'Cookie: sid=abc'\\&` + priv + `"}`, priv, `]"}`},
		{`{"text":"x [REDACTED:cookie]';` + tab + `sid=` + priv + `"}`, priv, `]"}`},
		{`{"command":"curl -H \"[REDACTED:cookie]; sid=` + priv + `\" -o x","timeout":30}`, priv, `]","timeout":30}`},
	} {
		got := redacted(c.text)
		keep := c.keep
		if keep == "" {
			keep = "[REDACTED:cookie]"
		}
		if strings.Contains(got, c.gone) || !strings.HasSuffix(got, keep) {
			t.Errorf("%q: redacted %q", c.text, got)
		}
		if again := redacted(got); again != got {
			t.Errorf("%q: redacted twice %q, once %q", c.text, again, got)
		}
		if json.Valid([]byte(c.text)) && !json.Valid([]byte(got)) {
			t.Errorf("%q: valid JSON redacted to invalid %q", c.text, got)
		}
	}
	// nor do the quotes around a separator, nor an old marker's odd name: the JSON stays JSON (Codex)
	for _, s := range []string{`{"label Cookie":"sid=example","timeout":30}`, `{"x [REDACTED:cookie];":"sid = example","timeout":30}`,
		`{"text":"{'Cookie': 'sid=example","timeout":30,"note":"don't retry"}`,
		`{"c":"Set-Cookie':[REDACTED:cookie]sida-\r","n":1}`} { // found by the review of 214's fuzz
		got := redacted(s)
		if !json.Valid([]byte(got)) || redacted(got) != got {
			t.Errorf("JSON across a string's end: %q, then %q", got, redacted(got))
		}
	}
	// in JSON a name does not cross a string's end, so the fields after stay (Codex)
	if got := redacted(`{"Cookie:":"sid=` + priv + `","timeout":30}`); !json.Valid([]byte(got)) || !strings.HasSuffix(got, `,"timeout":30}`) {
		t.Errorf("a cookie name across a JSON string's end: %q", got)
	}
	// a JSON key, a newline, its colon (Codex); since task 216 the key stays and its value is a marker string
	if got := redacted("{\"Cookie\"\n: \"sid=" + priv + "\"}"); got != "{\"Cookie\"\n: \"[REDACTED:cookie]\"}" {
		t.Errorf("a JSON key with a newline before its colon: %q", got)
	}
	// an empty header its quote seems to close takes the next pair too: telling a closing quote from text guessed at
	// shell parsing, and each guess left a cookie visible (agreed with Codex; the loss #154 accepted)
	for _, s := range []string{"curl -H 'Cookie:' MODE=debug", "curl -H 'Cookie': MODE=debug", `curl -H Cookie:"" MODE=debug`,
		`{"command":"curl -H \"Cookie: \" MODE=debug"}`, `{"command":"curl -H \"Cookie\": MODE=debug"}`} {
		if got := redacted(s); strings.Contains(got, "MODE") {
			t.Errorf("an empty quoted header before a pair: %q", got)
		}
	}
	for _, s := range []string{"'Cookie: see the documentation'", `"Cookie:"`, "'Cookie:'", "`Cookie:` then a pair",
		"curl -H '[REDACTED:cookie]'; MODE=debug show_mode", // a marker its quote closed: the next command stays
		"curl -H '[REDACTED:cookie];' -o x", "'[REDACTED:cookie]; explanatory text'", // no pair after the ; (Codex)
		"curl -H [REDACTED:cookie]; MODE=debug show_mode", // an old shell word's marker: the next command stays
		`{"text":"Cookie:\nMODE=debug","timeout":30}`, // an empty header in JSON: the next escaped line is no pair (Codex)
		`{"text":"x [REDACTED:cookie]'\nkeep this"}`, // an old marker's quote before a JSON line end (Codex)
		`{"c":"curl -H '[REDACTED:cookie]'\tMODE=x"}`, // a JSON tab after the closing quote is a blank (review of 214)
		// in JSON the key form is a real key's: a string ending in 'Cookie': takes no field after it (review of 214)
		`{"text":"{'Cookie': ","timeout":30}`, `{"a":"Cookie': ","b":"c"}`, `{"a":"'cookie':","b":"c"}`,
		// what mutation testing of 214 found untested: a name glued to a word, a word's n before it (no \n), a double
		// quote and a JSON \" closing a marker, a blank between the closing quote and a ;
		"xcookie: sid=example", "xCookie: sid=example", "inCookie: sid=example", `curl -H "[REDACTED:cookie]" MODE=debug`,
		`{"c":"curl -H \"[REDACTED:cookie]\" MODE=x"}`, "curl -H '[REDACTED:cookie]' ; MODE=debug show_mode"} {
		if got := redacted(s); got != s {
			t.Errorf("no cookie in %q: redacted %q", s, got)
		}
	}
	// a Set-Cookie glued to a word is no header from its S, but its Cookie after the - starts one (mutation testing)
	for _, s := range []string{"xSet-Cookie: sid=example", "xset-cookie: sid=example"} {
		if got, want := redacted(s), s[:5]+"[REDACTED:cookie]"; got != want {
			t.Errorf("%q: redacted %q, want %q", s, got, want)
		}
	}
	// an old marker right after a quote at the text's start (mutation testing)
	if got := redacted("'[REDACTED:cookie]; sid=" + priv); strings.Contains(got, priv) {
		t.Errorf("a quoted old marker at the start: %q", got)
	}
}

// Task 214: a key among a header's pairs is redacted with it, and both kinds are named.
func TestCookieKeepsEveryKind(t *testing.T) {
	got, kinds := redact("curl -H 'Cookie: a=1; t=sk-" + strings.Repeat("q", 20) + "; sid=private" + "value' -o x\nnext")
	if strings.Contains(got, "qqqq") || strings.Contains(got, "privatevalue") || !strings.HasSuffix(got, "]\nnext") || kinds != "cookie,sk-key" {
		t.Errorf("redacted %q, kinds %q", got, kinds)
	}
}

// Task 214: a cookie header in a folder's name ends with that folder, so sibling projects keep two roles (Codex).
func TestCookieFolderKeepsSiblingRoles(t *testing.T) {
	for _, w := range []string{`C:\work\`, `C:/work\`, `a:\work\`, `z:\work\`, `\\?\UNC\server\share\`} { // a drive's or a share's path splits at both (Codex)
		a, b := projectRole(w+`Cookie= sid=abc\alpha`), projectRole(w+`Cookie= sid=abc\beta`)
		if a == b || strings.Contains(a, "abc") || !storedRole(a) {
			t.Errorf("roles %q and %q", a, b)
		}
	}
	nested := `C:\work\Cookie= sid=first\Cookie= sid=second\alpha` // a header in each of two folders (Codex)
	posix := `/work/Cookie= sid=first\second/alpha`                 // a POSIX folder's name may hold a backslash (Codex)
	relative := `work/Cookie= sid=first\second/alpha`               // a relative one too (Codex)
	single := `Cookie= sid=first\second`                            // one relative folder (Codex)
	colon := `/:work/Cookie= sid=first\second/alpha`                // a POSIX : is no drive (Codex)
	letter := `a:work/Cookie= sid=first\second/alpha`               // nor a letter and : with no separator (Codex)
	unc := `UNC\work/Cookie= sid=first\second/alpha`                // nor a bare UNC\, only \\?\UNC\ (Codex)
	for name, got := range map[string]string{"role": projectRole(nested), "shown": redactedFolded(nested),
		"posix role": projectRole(posix), "posix shown": redactedFolded(posix), "relative shown": redactedFolded(relative),
		"single shown": redactedFolded(single) + "alpha", "colon shown": redactedFolded(colon),
		"letter shown": redactedFolded(letter), "letter role": projectRole(letter), "unc shown": redactedFolded(unc),
		"folded key": projectRole(`/work/SK-` + "first" + `\second-` + strings.Repeat("q", 20) + "/alpha")} { // a POSIX name's \ in a folded key too (Codex)
		if strings.Contains(got, "first") || strings.Contains(got, "second") || !strings.Contains(got, "alpha") {
			t.Errorf("%s: %q", name, got)
		}
	}
	// a drive is a letter: 1: and {: are POSIX names, whose \ splits nothing; a bare C: is no drive (mutation testing)
	for _, p := range []string{`1:\work\Cookie= sid=first\second\alpha`, `{:\work\Cookie= sid=first\second\alpha`, "C:"} {
		if got := redactedFolded(p); strings.Contains(got, "second") {
			t.Errorf("%q shown %q", p, got)
		}
	}
}

// Task 214: what v0.3.117 left of a header in a stored event (its text and its tool input) goes on the next import,
// to the line's or the JSON string's end, and a second mend changes nothing.
func TestOldCookieMendedInTheStore(t *testing.T) {
	root := searchStore(t, map[string][][3]string{"sessionid-a": {{"2026-11-10T10:00:00Z", "prompt", "alpha one"}}})
	dbPath := filepath.Join(root, "trace", "trace.db")
	db, err := openDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := "curl -H '[REDACTED:cookie]; sid=private" + "value' -o x"
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text, tool_input, redacted) values ('sessionid-a', 2, '2026-11-10T10:01:00Z', 'assistant', 'tool_use', ?, ?, 'cookie')`,
		old, `{"command":"`+old+`","timeout":30}`)
	mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text, redacted) values ('sessionid-a', 3, '2026-11-10T10:02:00Z', 'user', 'prompt', ?, 'cookie')`,
		"[REDACTED:cookie]; user's_pref=private"+"value") // a pair v0.3.117 could not read (Codex)
	mustExec(t, db, `update mend_state set fingerprint = 'v0.3.117'`) // a store a release before this one mended
	if err := mendEvents(db, 10, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	var text, input, unquoted string
	db.QueryRow(`select text, tool_input from event where seq = 2`).Scan(&text, &input)
	db.QueryRow(`select text from event where seq = 3`).Scan(&unquoted)
	if text != "curl -H '[REDACTED:cookie]" || input != `{"command":"curl -H '[REDACTED:cookie]","timeout":30}` || unquoted != "[REDACTED:cookie]" {
		t.Errorf("after the mend: text %q, tool input %q, unquoted %q", text, input, unquoted)
	}
	var changed, again int
	db.QueryRow(`select total_changes()`).Scan(&changed)
	if err := mendEvents(db, 10, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(`select total_changes()`).Scan(&again)
	if again != changed {
		t.Errorf("a second mend changed %d rows", again-changed)
	}
}
