package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Task 215 (SPEC P1): a key glued to a command's one-letter option (curl -dsk-...) is found, the option kept; so is
// one in a path before it is folded into a role. Ordinary text of that shape stays: a key holds a run of 16 letters or
// digits with a digit and a capital in it, which a slug of words does not.
func TestKeyGluedToAnOption(t *testing.T) {
	key := "sk-" + "proj-Ab3dEf6hIj9kLm2nOp5qRs8tUv" // split, so the diff holds no key's shape (review.sh's scan)
	for _, c := range []struct{ in, want string }{
		{"curl -d" + key + " https://api.example.com", "curl -d[REDACTED:sk-key] https://api.example.com"},
		{"-H" + key, "-H[REDACTED:sk-key]"},
		{"run\t-u" + key, "run\t-u[REDACTED:sk-key]"},
		{"curl '-d" + key + "'", "curl '-d[REDACTED:sk-key]'"},
		{"x -dsk-" + "ab_Cd3efghijklmnopqrs", "x -d[REDACTED:sk-key]"},          // a run of 16 with a digit, after a _
		{"x\u00a0-dsk-" + "proj-Ab3dEf6hIj9kLm2nOp5qRs", "x\u00a0-d[REDACTED:sk-key]"}, // a no-break space
		{"x -zsk-" + "ab_Cd3efghijklmnopq-rest", "x -z[REDACTED:sk-key]"},             // option z, a run of exactly 16
		{"sk-" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv", "[REDACTED:sk-key]"},               // at the text's start
		{"x -ask-" + "proj-Ab3dEf6hIj9kLm2nOp5qRs8tUv", "x -a[REDACTED:sk-key]"},       // option a
		{"curl -dsk-" + "abcdefghijklmnopqrstuvwxyz123456", "curl -d[REDACTED:sk-key]"}, // a data option: no upper case needed (review 4b9ae99d)
		{"x -usk-" + "abcd3efghijklmnopqrst-lower", "x -u[REDACTED:sk-key]"},
		// task 229: after a data option the letters and digits count across - and _, no run of 16 needed
		{"curl -dsk-" + "abcdefgh_ijklmnop_qrstuvwx_12345678", "curl -d[REDACTED:sk-key]"},
		{"x -usk-" + "abcdefgh-ijklmnop-qrstuvwx-12345678", "x -u[REDACTED:sk-key]"},
		{"x -Hsk-" + "abcdefgh_ijklmnop-qrstuvwx_1234", "x -H[REDACTED:sk-key]"},
		{"x -dsk-" + "ab_Cd3efghijklmnop-rest-of-it-here", "x -d[REDACTED:sk-key]"}, // a run of 15, after a data option
	} {
		if got, _ := redact(c.in); got != c.want {
			t.Errorf("redact(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, in := range []string{`{"command":"curl -d` + key + `","timeout":30}`, `{"command":"printf x\n-d` + key + `"}`, `{"command":"a\t-u` + key + `"}`} {
		if got, _ := redact(in); strings.Contains(got, "Ab3dEf") || !strings.Contains(got, `-d[REDACTED:sk-key]`) && !strings.Contains(got, `-u[REDACTED:sk-key]`) || !json.Valid([]byte(got)) {
			t.Errorf("in JSON: %q", got)
		}
	}
	for _, plain := range []string{
		"run it with -ask-" + "the-user-question-about-tests-first",
		"x -ask-" + "Q3-roadmap-review-meeting-notes-v2-final",
		"x -ask-" + "AskUserQuestionTool-timeout-seconds",  // a long word, no digit
		"x -zsk-" + "ab_Cd3efghijklmnop-rest-of-it-here",  // a run of 15, after an option that carries no data
		"x -dsk-" + "the-user-question-about-tests-first", // after a data option, no digit (task 229)
		"x -ask-" + "abcd3efghijklmnopqrst-lower-case-run", // no upper-case letter after an option that carries no data
		"see msg-queue-consumer-group-name-for-orders",
		"word-dsk-" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv", // glued to a word, not an option: still out of reach (SPEC P1)
		"a xdsk-" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv",  // a letter with no - before it
		"a -9sk-" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv",  // an option that is not a letter
		"a ddsk-" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv",  // a letter after a blank, no - before it
		"scan-dsk-" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv", // an n with no backslash before it
		"à-dsk-" + "Ab3dEf6hIj9kLm2nOp5qRs8tUv",    // a letter ending in 0xa0, not a no-break space
		"x -ds", "x -dsk", "x -dsk-",               // the text ends after the option
	} {
		if got, _ := redact(plain); got != plain {
			t.Errorf("redact(%q) = %q", plain, got)
		}
	}
}

// A path still whole is read with optionKey before it is folded, so a project's role holds no key; a name already
// folded is left as it is, since there an option looks like a word (#155).
func TestFoldedKeyGluedToAnOption(t *testing.T) {
	if got := projectRole(`C:\work\curl -dsk-` + `proj-Ab3dEf6hIj9kLm2nOp5qRs8tUv`); !strings.Contains(got, "redacted-sk-key") || strings.Contains(got, "ab3def") {
		t.Errorf("projectRole = %q", got)
	}
	for _, plain := range []string{
		folderName(`C:\ask-` + `the-user-question-about-tests-first-and-more`),
		folderName(`D:\ask-team\MyAwesomeProjectName`),
		folderName(`D:\ask-team\Project2024Example2`),
		folderName(`D:\x -dsk-` + `ab3def6hij9klm2nop5qrs8tuv`), // a key folded already: out of reach (SPEC P1)
	} {
		if got := foldRedacted(plain); got != plain {
			t.Errorf("foldRedacted(%q) = %q", plain, got)
		}
	}
}
