package main

import (
	"encoding/json"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The one place secrets are removed before anything is stored (a single redaction choke point).
// The raw copy is not redacted: it is a byte copy of a transcript that already sits on this disk.
type secretPattern struct {
	name string
	re   *regexp.Regexp
}

var secretPatterns = []secretPattern{
	// A JSON key takes its string or array (over lines too); a header, which must start with a name=value pair or a
	// marker, takes the rest of its line (task 214); a key among its pairs is a marker by a later pass (task 211).
	{"cookie", plainCookie},
	{"cookie", quotedOldMarker},
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)},
	{"openrouter-key", regexp.MustCompile(`sk-or-v1-[A-Za-z0-9]{20,}`)},
	{"sk-key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`)},
	{"sk-key", optionKey}, // glued to a one-letter option (curl -dsk-...; task 215)
	// The prefixes no word holds need no word boundary before them, so a key glued to a flag (-dghp_...) is one (Codex).
	{"github-token", regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{30,}`)},
	{"github-pat", regexp.MustCompile(`github_pat_[A-Za-z0-9_]{22,}`)},
	{"slack-webhook", regexp.MustCompile(`(?i:https://hooks\.slack\.com)/services/+[A-Za-z0-9]+(?:/+[A-Za-z0-9]+){0,2}`)}, // a host has no case; its 3 parts
	{"sendgrid-key", regexp.MustCompile(`SG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}`)}, // no \b after either: a key can end in -
	// No ? or # in either part: an @ in a query or fragment is no user (task 247, as review 75c2826d for any scheme).
	{"db-url-credentials", regexp.MustCompile(`\b(?:postgres(?:ql)?|mysql|mongodb(?:\+srv)?|redis|amqp)://[^:@/?#\s]+:[^@/?#\s]+@`)},
	// any other scheme's user:password@, the user possibly empty (redis://:pw@); found by TruffleHog (tasks 243, 245).
	// No double quote, backtick, brace or angle bracket in either: a URL ending in JSON or code is not a user (store,
	// 245). A ' may be in both, as in o'brien or pa'ss: valid in a URL's user and password (review 04bf09a5). A scheme
	// of any length, one letter too (review 7f26b562). No ? or #: an @ in a query or fragment is no user (review 75c2826d).
	// No \b before it: _https://...@ in Markdown has none (review 6b576e93). The password runs to the authority's last @,
	// so one holding @ goes whole (review 128b9605); the user may hold @ too, an email not escaped (review 6a83d22e).
	{"url-credentials", regexp.MustCompile("(?i)[a-z][a-z0-9+.-]*://[^:/?#\\s\"`{}<>]*:[^/?#\\s\"`{}<>]+@")},
	// An HTTP(S) URL whose scheme's colon is a blank: https //u:p@h (task 189). Not https //u p@h, which ordinary text
	// has (https //example.com alice@example.org: branch review 6b3bdd4fe1905ca6); evidence is redacted before its
	// punctuation becomes blanks, so it holds no such URL.
	{"url-credentials", regexp.MustCompile("(?i)https? //[^:/?#\\s\"`{}<>]*:[^/?#\\s\"`{}<>]+@")}, // _https too
	{"google-oauth-secret", regexp.MustCompile(`GOCSPX-[A-Za-z0-9_-]{20,}`)},
	{"mailgun-key", regexp.MustCompile(`\bkey-[0-9a-f]{32}\b`)},
	{"aws-key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
	{"bearer", regexp.MustCompile(`(?i)\bbearer[\s\x{00A0}]+[A-Za-z0-9._~+/-]{20,}=*`)}, // a no-break space too (task 211)
	// A password or secret's quoted value goes whole, whatever its length; a token's or key's needs 16 characters, as
	// "unexpected token: "return"" is a parser's words.
	{"assigned-secret", regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:SECRET|PASSWORD|PASSWD)["']?\s*[:=]\s*(?:"(?:[^"\\\n]|\\.)+"|'(?:[^'\\\n]|\\.)+'|["']?[A-Za-z0-9._~+/-]{16,})`)},
	// A key's value goes whole, colons included ("id:private" keeps no part).
	{"assigned-secret", assignedKey},
	// An API key's quoted value may hold blanks, to its closing quote on the line (task 189); a token's may not, as
	// `unexpected token: "hello world again"` is a parser's words.
	{"assigned-secret", quotedAPIKey},
	{"assigned-secret", jsonKeyString},
	{"assigned-secret", escapedKeyString},
	{"assigned-secret", escapedSecret},
	{"assigned-secret", escapedKey},
}

// escapedSecret and escapedKey are the two above with escaped quotes, in a text that is not JSON (echo {\"password\":
// \"x\"}; task 222); in a JSON text nestedSpans reads such a string decoded instead.
var (
	escapedSecret = regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:SECRET|PASSWORD|PASSWD)(?:\\+["'])?\s*[:=]\s*` + escapedValue(`\n`, `*`))
	escapedKey    = regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:API[_-]?KEY|TOKEN)(?:\\+["'])?\s*[:=]\s*` + escapedValue(`\s`, `{16,}`))
	// escapedKeyString is jsonKeyString a level deep or more: a quoted key's closed string value, blanks in it too
	// (echo {\"token\":\"abc defghijklmnopqrst\"}; review 62fcf564). A key in quotes is JSON's, not a parser's words.
	escapedKeyString = regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:API[_-]?KEY|TOKEN)\\+"\s*:\s*` + escapedClosed(`\n`, `{16,}`))
)

// escapedValue is a value in escaped quotes, a level deep or more: it ends at a quote with as many backslashes as its
// opening one (one with more is a deeper quote in it); with no such quote, where it can go no further (the line's end),
// so no tail shows, as cover takes every match's union. not is what it never holds, count how many it holds.
func escapedValue(not, count string) string { return escapedQuoted(not, count, false) }

// escapedClosed is escapedValue's closed values only: one that never closes is not taken.
func escapedClosed(not, count string) string { return escapedQuoted(not, count, true) }

func escapedQuoted(not, count string, closed bool) string {
	var alts []string
	for _, k := range []int{1, 3, 7, 15, 31} { // \" then \\\" then \\\\\\\" ...: a string escaped once to five times (review f8184956)
		q := `\\{` + strconv.Itoa(k) + `}"`
		in := `[^\\` + not + `]|\\+[^\\"` + not + `]|\\{` + strconv.Itoa(k+1) + `,}"`
		if k > 1 {
			in += `|\\{1,` + strconv.Itoa(k-1) + `}"`
		}
		end := `(?:` + q + `|\\*)`
		if closed {
			end = q
		}
		alts = append(alts, q+`(?:`+in+`)`+count+end)
	}
	if !closed {
		alts = append(alts, `\\{32,}"[^`+not+`]*`) // deeper still: as far as it can go, so no tail shows
	}
	return `(?:` + strings.Join(alts, "|") + `)`
}

// cookieName is a pair's name: quotes too (user's_pref, a shell's "sid"=x), and any backslash escape (a shell's
// user'\''s, a JSON \u escape; Codex). cookieRes adds the quotes and blanks before its =.
const cookieName = `(?:[^\s=;\\,]|\\[^\s=])+`

// oddName is a pair's name v0.3.117 could not read (a quote or a JSON escape in it), so a marker it left before one
// ([REDACTED:cookie]; user's_pref=x) is read on, while one before an ordinary name ends a shell word's header and the
// next command stays ([REDACTED:cookie]; MODE=debug show_mode).
// quotes is the mode's quote class: in JSON no raw ", which would end the string (Codex).
// A shell escape counts too (s\id=x; Codex), but not a \n or \r, a JSON line's end.
func oddName(quotes string) string {
	esc := `(?:` + jsonEsc + `|\\[^\s=nr"])`
	return `(?:[^\s=;"\\,]|` + esc + `)*(?:` + quotes + `|` + esc + `)(?:[^\s=;"\\,]|` + quotes + `|` + esc + `)*` + hws + `*\\{0,2}=`
}

const (
	cookieMarker = `(?:(?:set-)?cookie` + hws + `*[:=]` + hws + `*)*\[REDACTED:[a-z-]+\]`
	hws          = `(?:[ \t]|\\{1,3}t|\\{1,2}[ \t])` // a header's blank: a JSON-escaped tab, a shell-escaped blank (Cookie:\ sid=x) and their JSON forms too (Codex)
	jsonEsc      = `\\(?:u[0-9a-fA-F]{4}|/)` // a JSON-escaped character in a name (a\/b; Codex)
)

// plainCookie is the cookie kind: a JSON key with its string or array, or a header from its first pair to the end of
// its line, all of it (task 214, Diego's decision #154: where a quoted header ends cannot be told reliably from text, so
// the rest of the line goes with it), or a marker an earlier TRACE left with pairs after it. quotedOldMarker is such a
// marker right after a quote ('[REDACTED:cookie]; sid=x', v0.3.117's), whose ; is read on before any pair.
// plainCookieJSON and quotedOldMarkerJSON are them for a text that is valid JSON as a whole (a tool's input), where a
// header ends with the JSON string it stands in, so the fields after it stay.
// In JSON a name holds no raw ", which would end its string, and a \n or \r escape ends a header (Codex); outside JSON a
// backslash escapes any character, \n too: a shell's. In JSON the key form is a real key's, "cookie": a string ending in 'Cookie': would take the field after it (review of 214).
var plainCookie, quotedOldMarker = cookieRes(`[^\r\n]*`, cookieName, `['"`+"`]", `\\[^\r\n]`, `["'](?:set-)?cookie["']`) // \ then a space too
var plainCookieJSON, quotedOldMarkerJSON = cookieRes(`(?:[^"\\\r\n]|\\[^nr\r\n])*`, `(?:[^\s=;"\\,]|\\[^nr\s])+`, `(?:['`+"`"+`]|\\")`, `\\[^nr\s]`, `"(?:set-)?cookie"`) // nor a \n or \r escape

func cookieRes(rest, name, quotes, escape, key string) (plain, oldQuoted *regexp.Regexp) {
	// shell quoting around a header's separator: quotes and blanks in any run ('Cookie':\ sid=x, Cookie:" "' sid=x'; Codex)
	shq := `(?:\$?` + quotes + `|\\"|\[|` + hws + `)*` // in JSON no raw ", which ends a string; a list's [, a shell's $'' too (Codex)
	name += shq + `\\{0,2}=`                                        // and before a pair's = (sid "=x, sid\=x, sid = x; Codex)
	headerStart := shq + `(?:` + cookieMarker + `|` + name + `)` // a first pair or a marker: 'Cookie: see the docs' is text
	// a key's double-quoted string or array; a single-quoted key's string or list (a Python dict's) goes to the end like
	// a header (Codex)
	plain = regexp.MustCompile(`(?i)'(?:set-)?cookie'\s*:\s*['\[]` + rest +
		`|` + key + `\s*:\s*(?:"(?:[^"\\]|\\.)*"|\[(?:[^\]"]|"(?:[^"\\]|\\.)*")*\])` +
		`|(?:set-)?cookie` + shq + `\\{0,2}[:=]` + headerStart + rest + // its word boundary is startSkips'; Cookie\: is a shell's colon (Codex)
		// v0.3.117's marker before a pair: after quotes and a ; (it ended a value before a quote), or before a marker or a
		// name it could not read (Codex)
		`|\[REDACTED:cookie\](?:(?:` + quotes + `)+` + hws + `*;` + hws + `*` + headerStart + `|;` + hws + `*(?:` + cookieMarker + `|` + oddName(quotes) + `|(?:[^\s=;"\\,]|\\[^\s=])+(?:` + hws + `+\\{0,2}|\\{1,2})=))` + rest + // or a blank or \ before = (sid = x, sid\=x; Codex)
		// or glued to where it stopped a value: a shell operator, a backslash or quotes before more (&x, a JSON escape, 'x'; Codex)
		`|\[REDACTED:cookie\](?:[|&<>()]|` + escape + `|` + quotes + `+(?:[^\s;'"` + "`" + `\\]|` + escape + `))` + rest)
	oldQuoted = regexp.MustCompile(`(?i)\[REDACTED:cookie\]` + hws + `*;` + hws + `*` + headerStart + rest)
	return plain, oldQuoted
}

// jsonPatterns are secretPatterns for a text that is valid JSON as a whole.
var jsonPatterns = func() []secretPattern {
	ps := slices.DeleteFunc(slices.Clone(secretPatterns), func(p secretPattern) bool {
		return p.re == escapedSecret || p.re == escapedKey || p.re == escapedKeyString
	})
	for i := range ps {
		switch ps[i].re {
		case plainCookie:
			ps[i].re = plainCookieJSON
		case quotedOldMarker:
			ps[i].re = quotedOldMarkerJSON
		case quotedAPIKey:
			ps[i].re = quotedAPIKeyJSON
		case assignedKey:
			ps[i].re = assignedKeyJSON
		}
	}
	return ps
}()

// prefixedPatterns are secretPatterns for a tool call as shown (Bash {...}), read as text: a key's quoted value is
// read in its JSON form, so it does not cross the JSON's strings (publish review trace-629aad92578a-25bab1961f87,
// agreed with Codex in advise trace-232); every other pattern is the text's.
var prefixedPatterns = func() []secretPattern {
	ps := slices.Clone(secretPatterns)
	for i := range ps {
		switch ps[i].re {
		case quotedAPIKey:
			ps[i].re = quotedAPIKeyJSON
		case assignedKey:
			ps[i].re = assignedKeyJSON
		}
	}
	return ps
}()

// assignedKey is an API key's or token's value with no blank, 16 characters or more, quoted or not; in JSON
// (assignedKeyJSON) a single-quoted one holds no " either, which ends the string it is in (branch review
// 56bddf084acf97db, decision #200: {"a":"API_KEY='abc","status":"it's ok"} lost its status).
var assignedKey = regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:API[_-]?KEY|TOKEN)["']?\s*[:=]\s*(?:"(?:[^"\s\\]|\\.){16,}"|'(?:[^'\s\\]|\\.){16,}'|["']?[A-Za-z0-9._~+/:%=-]{16,})`)
var assignedKeyJSON = regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:API[_-]?KEY|TOKEN)["']?\s*[:=]\s*(?:"(?:[^"\s\\]|\\.){16,}"|'(?:[^'"\s\\]|\\.){16,}'|["']?[A-Za-z0-9._~+/:%=-]{16,})`)

// quotedAPIKey is an API key's quoted value holding blanks, to its closing quote on the line (task 189). In JSON
// (quotedAPIKeyJSON) a single-quoted one holds no ", which ends the string it is in (publish review
// trace-629aad92578a-f5e5902ddda9: {"a":"API_KEY='abc def","status":"it's ok"} lost its status); outside JSON a " may
// be part of the value, as in API_KEY='abc"def ghijklmnop'.
var quotedAPIKey = regexp.MustCompile(`(?i)\b[A-Z0-9_-]*API[_-]?KEY["']?\s*[:=]\s*(?:"(?:[^"\\\n]|\\.){16,}"|'(?:[^'\\\n]|\\.){16,}')`)
// In JSON a raw " after API_KEY= closes the string it is in (a value's own quotes are escaped there), so only the
// single-quoted form is read (advise trace-232: ["API_KEY=", 1234567890123456, "ok"] lost its number).
var quotedAPIKeyJSON = regexp.MustCompile(`(?i)\b[A-Z0-9_-]*API[_-]?KEY["']?\s*[:=]\s*'(?:[^'"\\\n]|\\.){16,}'`)

// jsonKeyString is a quoted API key's or token's string value of 16 characters or more, blanks in it too, in JSON or
// in a text holding JSON: the pattern before it stops at a blank, so "abc defghijklmnopqrst" kept it all (Codex,
// reviews 54a76891, 62fcf564). A key in quotes is JSON's, not a parser's words (unexpected token: "x y").
var jsonKeyString = regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:API[_-]?KEY|TOKEN)"\s*:\s*"(?:[^"\\\n]|\\.){16,}"`)

var markerAt = regexp.MustCompile(`^\[REDACTED:[a-z-]+\]`) // bounded: no scan past a marker's few characters

// optionKey is a key glued to a one-letter option (curl -dsk-...): ordinary text has its shape (-ask-the-user-...,
// msg-queue-...), so startSkips takes it only after an option, holding a key (task 215). Not in a name already folded:
// there an option cannot be told from a word (d--ask-team-proj2024x), and a role wrongly redacted the
// mend makes for good (Diego, 2026-12-25, #155).
var optionKey = regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`)

// startSkips says no match of re starts at s[at]: quotedOldMarker starts only right after a quote; plainCookie's
// header starts at a word's start or after a JSON-escaped \n, \r or \t (an HTTP dump in a JSON string; Codex), and it
// does not read on a marker between a quote and its like, which closed the argument ('[REDACTED:cookie]'; MODE=x keeps
// its command); a key glued to an option starts only after one (afterOption).
func startSkips(re *regexp.Regexp, s string, at int) bool {
	quoted := at > 0 && strings.IndexByte("'\"`", s[at-1]) >= 0
	switch re {
	case quotedOldMarker, quotedOldMarkerJSON:
		return !quoted
	case plainCookie, plainCookieJSON:
		// (No guard for an empty header its quote seems to close: each one guessed at shell parsing and left a cookie
		// visible, so 'Cookie:' MODE=x loses MODE=x, the loss #154 accepted; agreed with Codex.)
		return inWord(s, at) || quoted && closedMarker(s, at, re == plainCookieJSON)
	case optionKey:
		// after an option that carries data (curl -d, -u, -H) a key needs no upper-case letter (review 4b9ae99d)
		return !afterOption(s, at) || !randomKey(s[at+3:], strings.IndexByte("dDuH", s[at-1]) < 0)
	}
	return false
}

// afterOption says s[at], with room for a key's prefix, comes right after a one-letter option (-d) that starts s or
// follows a blank, a quote, a no-break space or a JSON-escaped \n, \r or \t.
func afterOption(s string, at int) bool {
	if at < 2 || at+3 > len(s) || !('a' <= s[at-1]|32 && s[at-1]|32 <= 'z') {
		return false
	}
	dash := at - 2
	if s[dash] != '-' { // a run of short options ending in one that carries data (curl -sLd...; review b7a92d03)
		if strings.IndexByte("dDuH", s[at-1]) < 0 {
			return false
		}
		for dash >= 0 && at-1-dash <= 6 && ('a' <= s[dash]|32 && s[dash]|32 <= 'z' || '0' <= s[dash] && s[dash] <= '9') { // curl -4d too (review a93d21a4)
			dash--
		}
		if dash < 0 || s[dash] != '-' || at-1-dash > 6 {
			return false
		}
	}
	return dash == 0 || afterBlank(s, dash)
}

// afterBlank says s[at] follows a blank, a quote, a no-break space or a JSON-escaped \n, \r or \t.
func afterBlank(s string, at int) bool {
	b := s[at-1]
	return strings.IndexByte(" \t\r\n\"'`", b) >= 0 || at > 1 && (s[at-2] == '\\' && strings.IndexByte("nrt", b) >= 0 || s[at-2] == 0xc2 && b == 0xa0)
}

// randomKey says a key's text after its prefix, in its first 64 characters, holds a run of 16 letters or digits with a
// digit and, with upper, an upper-case letter in it, as a random key does and words, a slug or a name do not. Without
// upper (after an option that carries data) the letters and digits count across - and _, so a key split in pieces of
// 8 is found too (task 229, agreed with Codex in advise trace-229).
func randomKey(t string, upper bool) bool {
	t = keyText.FindString(t[:min(len(t), 64)])
	if !upper {
		return len(t)-strings.Count(t, "-")-strings.Count(t, "_") >= 16 && strings.ContainsAny(t, "0123456789")
	}
	if !strings.ContainsFunc(t, unicode.IsUpper) {
		return false
	}
	return slices.ContainsFunc(strings.FieldsFunc(t, func(r rune) bool { return r == '-' || r == '_' }), func(run string) bool {
		return len(run) >= 16 && strings.ContainsAny(run, "0123456789")
	})
}

var keyText = regexp.MustCompile(`^[A-Za-z0-9_-]*`)

// inWord says a header's name at s[at] is glued to a word before it, so it starts no header: not after a JSON-escaped
// \n, \r or \t, nor after an H, curl's -H with any short options before it (-sHCookie:, -#HCookie:); reading those
// options guessed at curl and left cookies visible, so any glued H counts (agreed with Codex).
func inWord(s string, at int) bool {
	if at == 0 || at >= len(s) || strings.IndexByte("cCsS", s[at]) < 0 || !syntax.IsWordChar(rune(s[at-1])) {
		return false
	}
	return !(at > 1 && s[at-2] == '\\' && strings.IndexByte("nrt", s[at-1]) >= 0 || s[at-1] == 'H')
}

// closedMarker says s[at] starts a marker that the quote before it closes, which ended the argument.
func closedMarker(s string, at int, json bool) bool {
	closer := s[at-1 : at]
	if closer == `"` && at > 1 && s[at-2] == '\\' {
		closer = `\"` // \" closes with \", not a backslash alone (Codex)
	}
	m := markerAt.FindString(s[at:])
	if m == "" || !strings.HasPrefix(s[at+len(m):], closer) {
		return false
	}
	// the close ends the argument only before a blank (a JSON \t too), an operator or the text's end; glued to another
	// piece ('[REDACTED:cookie]'"x") it is the same argument, read on (Codex). A JSON string's end or \n stops every
	// match by itself.
	after := at + len(m) + len(closer)
	return after == len(s) || strings.IndexByte(" \t\r\n;|&<>()", s[after]) >= 0 || json && strings.HasPrefix(s[after:], `\t`)
}

// foldedPatterns are the token kinds as a folder's name spells them (folderName: every character not a letter or a
// digit becomes "-", any case), for a role or a transcript folder made from a path that held one (task 207). Only the
// kinds with a fixed prefix: a password, cookie, bearer, key or database URL folded is a shape ordinary folder names
// have ("password-manager-application"), so those are caught only where the path is still whole (SPEC P4).
var foldedPatterns = []secretPattern{
	{"openrouter-key", regexp.MustCompile(`(?i)sk-or-v1-[a-z0-9]{20,}`)},
	{"sk-key", regexp.MustCompile(`(?i)\bsk-[a-z0-9-]{20,}`)},
	{"github-token", regexp.MustCompile(`(?i)gh[pousr]-[a-z0-9]{30,}`)}, // glued to a word too, as the whole kinds are
	{"github-pat", regexp.MustCompile(`(?i)github-pat-[a-z0-9-]{22,}`)},
	{"slack-webhook", regexp.MustCompile(`(?i)https---hooks-slack-com-services-+[a-z0-9]+(?:-+[a-z0-9]+){0,2}`)}, // its 3 parts, not the folders after (Codex)
	{"sendgrid-key", regexp.MustCompile(`(?i)\bsg-[a-z0-9-]{22}-[a-z0-9-]{43}`)},
	{"google-oauth-secret", regexp.MustCompile(`(?i)gocspx-[a-z0-9-]{20,}`)},
	{"mailgun-key", regexp.MustCompile(`(?i)\bkey-[0-9a-f]{32}\b`)},
	{"aws-key", regexp.MustCompile(`(?i)\bakia[0-9a-z]{16}\b`)},
	{"jwt", regexp.MustCompile(`(?i)\beyj[a-z0-9-]{10,}-[a-z0-9-]{10,}-[a-z0-9-]{10,}`)},
}

// secretSpan is one match of a secret pattern: where, which kind, and the marker that replaces it.
type secretSpan struct {
	from, to   int
	kind, mark string
}

// spans are the union of every match of every pattern in s from every start (task 211), so a secret that starts inside
// another's match is covered whole. Go's regexp finds where a match can start; from there cover runs every start at
// once, but for the starts startSkips leaves out. cover takes every parse, not only Go's first: a cookie pair's marker
// read as a name takes the value after it ("Cookie: [REDACTED:sk-key]=x" takes x), and private-key's lazy body would
// reach any later END, so private-key keeps Go's matches, looked for again from the last five characters of each (two
// keys can share "-----").
func spans(s string, patterns []secretPattern, mark func(kind string) string) []secretSpan {
	var out []secretSpan
	for _, p := range patterns {
		for pos := 0; pos < len(s); {
			ix := p.re.FindStringIndex(s[pos:])
			if ix == nil {
				break
			}
			a, b := pos+ix[0], pos+ix[1]
			if p.name == "private-key" {
				out = append(out, secretSpan{a, b, p.name, mark(p.name)})
				pos = max(a+1, b-5)
				continue
			}
			var found [][2]int
			found, pos = cover(programs[p.re], s, a, b, func(at int) bool { return startSkips(p.re, s, at) })
			for _, f := range found {
				if p.re == plainCookie || p.re == plainCookieJSON { // the pattern's array ends at its first ]
					f[1] = max(f[1], cookieArrayEnd(s, f[0]))
				}
				out = append(out, secretSpan{f[0], f[1], p.name, mark(p.name)})
			}
		}
	}
	return out
}

// cookieArrayEnd is where the array of a cookie key at s[from] ("cookie": [...]) closes, brackets inside strings
// skipped, so arrays inside it no longer end it at their first ] (task 231; agreed with Codex, advise trace-231: a
// regular expression cannot count brackets); -1 when s[from] starts no such array or it does not close (an array cut
// short is task 272's).
func cookieArrayEnd(s string, from int) int {
	m := cookieKeyArray.FindStringIndex(s[from:])
	if m == nil || m[0] != 0 {
		return -1
	}
	open := m[1] - 1
	depth := 0
	for i := from + open; i < len(s); i++ {
		switch s[i] {
		case '"', '\'': // a single-quoted string too, in text that is not JSON (valid JSON has none outside a
			// double-quoted one): a [ or ] in it is no bracket (publish review trace-629aad92578a-25eed1359ff5)
			q := s[i]
			for i++; i < len(s) && s[i] != q; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '[':
			depth++
		case ']':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// cookieKeyArray is a JSON cookie key's array, anchored, so each match is looked at only where it starts (branch
// review 594ac0b545e1acd1); a single-quoted key's (a Python dict's) keeps the pattern's reading to its line's end, as
// its strings are not JSON's (branch review 91c9ef031ecdc792; task 272).
var cookieKeyArray = regexp.MustCompile(`(?i)^"(?:set-)?cookie"\s*:\s*\[`)

// programs are the patterns' compiled programs, for cover.
var programs = map[*regexp.Regexp]*syntax.Prog{}

func init() {
	for _, list := range [][]secretPattern{secretPatterns, jsonPatterns, foldedPatterns} {
		for _, p := range list {
			r, err := syntax.Parse(p.re.String(), syntax.Perl) // as regexp.Compile parses it
			if err == nil {
				programs[p.re], err = syntax.Compile(r.Simplify())
			}
			if err != nil {
				panic(err)
			}
		}
	}
}

// threads are an NFA's live states, one thread each, with the start it came from, in the order they were added.
type threads struct {
	sparse, dense []uint32
	start         []int
}

func newThreads(n int) *threads { return &threads{make([]uint32, n), make([]uint32, 0, n), make([]int, n)} }

func (t *threads) has(pc uint32) bool {
	i := t.sparse[pc]
	return int(i) < len(t.dense) && t.dense[i] == pc
}

func (t *threads) put(pc uint32, start int) {
	t.sparse[pc] = uint32(len(t.dense))
	t.dense = append(t.dense, pc)
	t.start[pc] = start
}

// cover runs prog over s from a with a thread from every start while any thread is alive or the start lies inside what
// has matched or inside s[a:b], Go's match (so a skipped start is not handed back to Go, which would find the end of the
// next one again), its assertions on the text's real neighbours (no slice-made word boundary). A state holds one
// thread, the earliest start's (threads are added in start order), so the run is linear. It returns the matches'
// union, joined as found, and where it stopped, past a.
func cover(prog *syntax.Prog, s string, a, b int, skip func(int) bool) ([][2]int, int) {
	m := &nfa{prog: prog, s: s, end: b}
	cur, next := newThreads(len(prog.Inst)), newThreads(len(prog.Inst))
	for i := a; ; {
		if (i == a || len(cur.dense) > 0 || i < m.end) && !skip(i) {
			m.add(cur, uint32(prog.Start), i, i)
		}
		if m.done(cur, a, i) {
			return m.out, max(i, a+1)
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		next.dense = next.dense[:0]
		for _, pc := range cur.dense {
			if in := &prog.Inst[pc]; stepRune(in, r) {
				m.add(next, in.Out, cur.start[pc], i+w)
			}
		}
		cur, next = next, cur
		i += w
	}
}

// nfa is cover's run of prog over s: the matches so far, joined where they overlap, and how far they reach.
type nfa struct {
	prog *syntax.Prog
	s    string
	out  [][2]int
	end  int
}

// done says the run stops at i: no thread is alive past a and past every match, or s has ended.
func (m *nfa) done(cur *threads, a, i int) bool {
	return len(cur.dense) == 0 && i >= m.end && i > a || i >= len(m.s)
}

// add puts the thread at pc, started at start, on l at offset i, following the instructions that consume nothing.
func (m *nfa) add(l *threads, pc uint32, start, i int) {
	if l.has(pc) {
		return
	}
	l.put(pc, start)
	switch in := &m.prog.Inst[pc]; in.Op {
	case syntax.InstAlt, syntax.InstAltMatch:
		m.add(l, in.Out, start, i)
		m.add(l, in.Arg, start, i)
	case syntax.InstNop, syntax.InstCapture:
		m.add(l, in.Out, start, i)
	case syntax.InstEmptyWidth:
		if syntax.EmptyOp(in.Arg)&^emptyAt(m.s, i) == 0 {
			m.add(l, in.Out, start, i)
		}
	case syntax.InstMatch:
		m.match(start, i)
	}
}

// match records a match from start to i; matches end in order, so it joins the ones it overlaps.
func (m *nfa) match(start, i int) {
	for len(m.out) > 0 && m.out[len(m.out)-1][1] > start {
		start = min(start, m.out[len(m.out)-1][0])
		m.out = m.out[:len(m.out)-1]
	}
	m.out = append(m.out, [2]int{start, i})
	m.end = max(m.end, i)
}

// emptyAt is which empty-width assertions hold at offset i of s, as regexp reads its neighbours.
func emptyAt(s string, i int) syntax.EmptyOp {
	r1, r2 := rune(-1), rune(-1)
	if i > 0 {
		r1, _ = utf8.DecodeLastRuneInString(s[:i])
	}
	if i < len(s) {
		r2, _ = utf8.DecodeRuneInString(s[i:])
	}
	return syntax.EmptyOpContext(r1, r2)
}

// joined are found sorted by start with each run of overlapping spans made one, named and marked by the one that
// starts first (the earlier pattern on a tie).
func joined(found []secretSpan) []secretSpan {
	found = slices.Clone(found)
	slices.SortStableFunc(found, func(a, b secretSpan) int { return a.from - b.from })
	var out []secretSpan
	for _, f := range found {
		if n := len(out); n > 0 && f.from < out[n-1].to {
			out[n-1].to = max(out[n-1].to, f.to)
		} else {
			out = append(out, f)
		}
	}
	return out
}

// replaceSpans replaces each run of overlapping spans in s once, by its first one's mark.
func replaceSpans(s string, found []secretSpan) string {
	var b strings.Builder
	at := 0
	for _, r := range joined(found) {
		b.WriteString(s[at:r.from] + r.mark)
		at = r.to
	}
	return b.String() + s[at:]
}

// inOriginal maps an offset of s with the runs rs replaced back onto s: inside a marker, to its run's start or end.
// Each run's marker offset and the shift after it are kept, so a lookup is a binary search (thousands of cookie headers
// finished by markers stay linear; Codex).
type inOriginal struct {
	rs         []secretSpan
	at, shift []int
}

func newInOriginal(rs []secretSpan) inOriginal {
	m := inOriginal{rs, make([]int, len(rs)), make([]int, len(rs))}
	shift := 0
	for i, r := range rs {
		m.at[i] = r.from - shift
		shift += r.to - r.from - len(r.mark)
		m.shift[i] = shift
	}
	return m
}

func (m inOriginal) of(x int, end bool) int {
	i, _ := slices.BinarySearch(m.at, x) // the first marker starting at or after x
	if i--; i < 0 {
		return x
	}
	if r := m.rs[i]; x < m.at[i]+len(r.mark) {
		if end {
			return r.to
		}
		return r.from
	}
	return x + m.shift[i]
}

// secretSpans are the secrets in s (passes). A JSON text is read with its escapes spelled out, as a secret written
// \u003d or s\u006b- is one (task 217).
// textUnescaped is a text that is not JSON with each whole JSON escape in it spelled out (\n as a line's end, \u0041
// as A), and starts and ends each byte's run in s; a backslash that starts no whole escape (C:\u, \u12zz, one at the
// end) stays as written, as never decoded, so a cut escape cannot panic (review a93d21a4).
func textUnescaped(s string) (u string, starts, ends []int) {
	if !strings.Contains(s, `\`) {
		return s, nil, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		text, n := s[i:i+1], 1
		if s[i] == '\\' && i+1 < len(s) {
			if c, ok := jsonEscapes[s[i+1]]; ok {
				text, n = c, 2
			} else if s[i+1] == 'u' && i+6 <= len(s) && isHex4(s[i+2:i+6]) {
				text, n = string(hex4(s[i+2:i+6])), 6
			}
		}
		b.WriteString(text)
		for range len(text) {
			starts, ends = append(starts, i), append(ends, i+n)
		}
		i += n
	}
	return b.String(), starts, ends
}

func isHex4(h string) bool {
	for i := range 4 {
		if c := h[i] | 0x20; !('0' <= h[i] && h[i] <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// wordThenObject is where the JSON object starts in s when s is one word, a blank, then a JSON object (a tool call as
// shown: Bash {"command":...}); 0 when it is not so.
func wordThenObject(s string) int {
	i := strings.IndexByte(s, ' ')
	if i <= 0 || strings.ContainsAny(s[:i], "\t\r\n:=") || !strings.HasPrefix(s[i+1:], "{") || !json.Valid([]byte(s[i+1:])) || json.Valid([]byte(s)) {
		return 0
	}
	return i + 1
}

func secretSpans(s string) []secretSpan {
	if i := wordThenObject(s); i > 0 {
		// a word then JSON, a tool call as shown (Bash {"command":...}): read as text, and the JSON also as JSON, its
		// escapes decoded (review 62fcf564); cover takes the union, so it never redacts less than text alone
		all := passes(s, prefixedPatterns, false)
		for _, m := range secretSpans(s[i:]) {
			all = append(all, secretSpan{m.from + i, m.to + i, m.kind, m.mark})
		}
		return all
	}
	if !json.Valid([]byte(s)) { // chosen once: a later pass's text, its strings marked, may not be JSON
		all := passes(s, secretPatterns, false)
		if u, starts, ends := textUnescaped(s); u != s { // its escapes spelled out too: a clipped tool call (reviews b7a92d03, a93d21a4)
			for _, m := range passes(u, secretPatterns, false) {
				all = append(all, secretSpan{starts[m.from], ends[m.to-1], m.kind, m.mark})
			}
		}
		return all
	}
	u, starts, ends := unescaped(s)
	if u == s {
		return append(passes(s, jsonPatterns, true), nestedSpans(s)...)
	}
	// only the spelled-out text: read as written too, a \u000a would not end a header (ponytail review)
	var all []secretSpan
	for _, m := range passes(u, jsonPatterns, true) {
		all = append(all, secretSpan{starts[m.from], ends[m.to-1], m.kind, m.mark})
	}
	return append(all, nestedSpans(s)...)
}

// nestedSpans are the secrets in the strings of the JSON text s that hold an escaped quote (JSON or a command inside
// a JSON string): each such string is read decoded, a level deeper each time, and its matches are mapped back onto
// its escapes, their markers escaped as the string's text, so s stays JSON (task 221). The text's own matches come
// first, so where both cover a run its marker goes (a cookie header to its string's end, #154).
func nestedSpans(s string) []secretSpan {
	var found []secretSpan
	for i := 0; i < len(s); i++ {
		if s[i] != '"' {
			continue
		}
		j := i + 1
		for s[j] != '"' { // s is valid JSON: every string ends
			if s[j] == '\\' {
				j++
			}
			j++
		}
		if strings.Contains(s[i+1:j], `\`) { // any escape can hide a key: a quote (review 2a2b2911), a letter or digit glued to it (9a371270, 8aa57f6e)
			text, starts, ends := decoded(s[i+1:j], i+1)
			for _, m := range secretSpans(text) {
				found = append(found, secretSpan{starts[m.from], ends[m.to-1], m.kind, inString.Replace(m.mark)})
			}
		}
		i = j
	}
	return found
}

var inString = strings.NewReplacer(`\`, `\\`, `"`, `\"`) // a marker's characters a JSON string holds escaped

// decoded is the JSON string body b (at its offset in the text) as the characters it holds, with each byte's run in
// the text: the escape it came from, or itself. A lone surrogate is U+FFFD, half of a character no pattern holds.
func decoded(b string, at int) (text string, starts, ends []int) {
	var t strings.Builder
	for i := 0; i < len(b); {
		c, n := b[i:i+1], 1
		if b[i] == '\\' {
			c, n = jsonEscapes[b[i+1]], 2
			if b[i+1] == 'u' {
				c, n = string(hex4(b[i+2:i+6])), 6
			}
		}
		t.WriteString(c)
		for range len(c) {
			starts, ends = append(starts, at+i), append(ends, at+i+n)
		}
		i += n
	}
	return t.String(), starts, ends
}

var jsonEscapes = map[byte]string{'"': `"`, '\\': `\`, '/': "/", 'b': "\b", 'f': "\f", 'n': "\n", 'r': "\r", 't': "\t"}

// unescaped is the JSON text s with each escape that spells a character a string may hold as written (\u0041, \/)
// written so, and a \u escape of a blank, a quote or a backslash as its short escape (\n, \", \\): the same JSON, which
// patterns read as they read one written plainly. starts and ends are each of its bytes' run in s: the escape it came
// from, or itself. Another control character keeps its \u escape.
func unescaped(s string) (u string, starts, ends []int) {
	if !strings.Contains(s, `\u`) && !strings.Contains(s, `\/`) {
		return s, nil, nil
	}
	var b strings.Builder
	put := func(text string, from, to int) {
		b.WriteString(text)
		for range len(text) {
			starts, ends = append(starts, from), append(ends, to)
		}
	}
	for i := 0; i < len(s); {
		if s[i] != '\\' { // outside a string, JSON has no backslash
			put(s[i:i+1], i, i+1)
			i++
			continue
		}
		text, n := unescape(s[i:])
		put(text, i, i+n)
		i += n
	}
	return b.String(), starts, ends
}

// unescape is the spelling unescaped gives the escape that starts e, and its length in e.
func unescape(e string) (string, int) {
	switch e[1] {
	case '/':
		return "/", 2
	case 'u':
	default:
		return e[:2], 2
	}
	r := hex4(e[2:6])
	if short, ok := shortEscapes[r]; ok {
		return short, 6
	}
	if r < 0x20 {
		return e[:6], 6
	}
	return string(r), 6 // a surrogate, half of a character no pattern holds, as U+FFFD
}

// shortEscapes are the characters a string holds only escaped, as JSON writes them short.
var shortEscapes = map[rune]string{'\n': `\n`, '\r': `\r`, '\t': `\t`, '"': `\"`, '\\': `\\`}

// hex4 is the code of a \u escape's 4 hex digits, which a valid JSON text holds.
func hex4(h string) rune {
	v, _ := strconv.ParseUint(h, 16, 32)
	return rune(v)
}

// passes are the whole kinds' matches in s and the ones a marker finishes (a cookie header whose pair was a key):
// each later pass runs on s with the earlier matches replaced, and its matches are mapped back onto s, until the
// replaced text stops changing. Each pass that changes it covers more of s or joins runs, so it ends.
func passes(s string, patterns []secretPattern, inJSON bool) []secretSpan {
	all := spans(s, patterns, wholeMark)
	if inJSON {
		valuesOnly(s, all)
	}
	for last := s; ; {
		t := replaceSpans(s, all)
		if t == last {
			break
		}
		last = t
		back := newInOriginal(joined(all))
		more := spans(t, patterns, wholeMark)
		if len(more) == 0 {
			break
		}
		if inJSON {
			valuesOnly(t, more)
		}
		for _, m := range more {
			all = append(all, secretSpan{back.of(m.from, false), back.of(m.to, true), m.kind, m.mark})
		}
	}
	return all
}

// jsonKeyHead is a JSON key, its closing quote and colon, at a match's start: the key's opening quote is in the match
// (a cookie key's) or just before it (a password's, its name from a word boundary on).
var jsonKeyHead = regexp.MustCompile(`^"?[^"\\]*"\s*:\s*`)

// valuesOnly has each match in the JSON text s that is a key and its whole value take the value only, marked as a JSON
// string, so the key and the text's shape stay (task 216, #157).
func valuesOnly(s string, found []secretSpan) {
	for i, f := range found {
		head := jsonKeyHead.FindString(s[f.from:f.to])
		at := f.from + len(head)
		if head != "" && strings.HasPrefix(s[at:f.to], `"`) { // part of a string value (a space stopped the pattern): all of it (review b49c4181)
			found[i].to = max(f.to, jsonStringEnd(s, at))
		}
		if json.Valid([]byte(s[at:found[i].to])) { // with no key, a whole JSON value: a string marker keeps it JSON
			found[i].from = at
			found[i].mark = `"` + f.mark + `"`
		}
	}
}

// jsonStringEnd is the end of the JSON string that opens at at, past its closing quote; s is valid JSON.
func jsonStringEnd(s string, at int) int {
	for j := at + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '"':
			return j + 1
		}
	}
	return len(s)
}

func wholeMark(kind string) string  { return "[REDACTED:" + kind + "]" }
func foldedMark(kind string) string { return "redacted-" + kind }

// foldRedacted is a folder-name-shaped s with the token kinds it spells replaced by redacted-<kind> (task 207).
func foldRedacted(s string) string { return replaceSpans(s, spans(s, foldedPatterns, foldedMark)) }

// redactedFolded is s, shown, with what foldedName takes from it as a path replaced in s itself: whole kinds marked
// [REDACTED:kind], folded ones redacted-kind (task 211).
func redactedFolded(s string) string {
	p := strings.TrimPrefix(s, `\\?\`)
	_, found := pathSpans(p, p != s)
	byteOf := make([]int, 0, len(p)+1) // a rune index of p to its byte offset
	for i := range p {
		byteOf = append(byteOf, i)
	}
	byteOf = append(byteOf, len(p))
	for i := range found {
		found[i].from, found[i].to = byteOf[found[i].from], byteOf[found[i].to]
	}
	return s[:len(s)-len(p)] + replaceSpans(p, found)
}

// foldedName is folderName(path) with the secrets pathSpans finds replaced; a whole kind's marker is folded as redacting
// the path before folding it gave, so roles already stored stay the same. It is not folded again whole: the role has
// lost its folder separators, so a whole fold reads keys across folders and inside markers that are not there, and
// would merge two projects; a role whose folders, joined, spell a key fails storedRole and shows unreadable instead.
func foldedName(path string) string {
	p := strings.TrimPrefix(path, `\\?\`)
	f, found := pathSpans(p, p != path)
	for i, m := range found {
		if strings.HasPrefix(m.mark, "[") {
			found[i].mark = folderName(m.mark)
		}
	}
	return replaceSpans(f, found)
}

// pathSpans are the secrets of the path p as runs of its folded spelling f (folderName: one ASCII character for each
// rune of p), found in one pass so neither kind breaks the other's match (task 211): the whole kinds on p as given,
// marked [REDACTED:kind], and the folded ones on f, marked redacted-kind; where both match, the longer run goes, as
// overlapping runs are joined (a folded github-pat- past a whole one a - ended; Codex).
// extended says p had Windows' \\?\ prefix, stripped.
// pathSeps are p's folder separators. A path interpreted as Windows (a drive letter, a colon and a separator; \\; or one
// that had \\?\) splits at both; any other at / only, as a POSIX folder's name may hold a backslash: a wrong Windows
// guess would leak, a wrong POSIX one only over-redacts or merges sibling roles, so doubtful shapes (//server/share)
// stay POSIX (agreed with Codex).
func pathSeps(p string, extended bool) string {
	drive := len(p) > 2 && p[1] == ':' && 'a' <= p[0]|0x20 && p[0]|0x20 <= 'z' && (p[2] == '\\' || p[2] == '/')
	if extended || drive || strings.HasPrefix(p, `\\`) {
		return `\/`
	}
	return "/"
}

func pathSpans(p string, extended bool) (string, []secretSpan) {
	f := strings.ToLower(notAlnum.ReplaceAllString(p, "-")) // folderName's fold, its prefix already off
	seps := pathSeps(p, extended)
	at := make([]int, len(p)+1) // a byte offset of p to its rune's index, which is its offset in f
	var sep []bool              // a rune index of p: a folder separator there
	n := 0
	for i, r := range p {
		at[i] = n
		sep = append(sep, strings.ContainsRune(seps, r))
		n++
	}
	at[len(p)] = n
	var found []secretSpan
	for _, m := range secretSpans(p) {
		if m.kind != "cookie" {
			found = append(found, secretSpan{at[m.from], at[m.to], m.kind, m.mark})
		}
	}
	found = append(found, folderCookies(p, seps, at)...)
	for _, fp := range foldedPatterns {
		found = append(found, foldedSpans(f, sep, fp)...)
	}
	return f, found
}

// folderCookies are the cookie headers of the path p, as runs of its folded spelling (at: a byte offset of p to its
// rune's index). A header in a folder's name ends with the folder, so it is read folder by folder: sibling projects
// stay two, and a header in each of two folders goes in each (task 214; Codex).
func folderCookies(p, seps string, at []int) []secretSpan {
	var found []secretSpan
	for c := 0; c < len(p); { // an empty last folder holds no header
		e := strings.IndexAny(p[c:], seps)
		if e < 0 {
			e = len(p) - c
		}
		for _, m := range secretSpans(p[c : c+e]) {
			if m.kind == "cookie" {
				found = append(found, secretSpan{at[c+m.from], at[c+m.to], m.kind, m.mark})
			}
		}
		c += e + 1
	}
	return found
}

// foldedSpans are fp's matches in the folded path f (sep: a separator at that index). A folded key lies inside one
// folder's name, so it is looked for folder by folder and never takes the folders after it (Codex: a folded-only SK-
// inside a whole key); whole keys are matched on the whole path. A Slack webhook's credentials are its path, so its
// folded spelling is looked for over the whole path.
func foldedSpans(f string, sep []bool, fp secretPattern) []secretSpan {
	var found []secretSpan
	n := len(sep)
	for c := 0; c <= n; {
		e := c
		for e < n && (fp.name == "slack-webhook" || !sep[e]) {
			e++
		}
		for _, m := range spans(f[c:e], []secretPattern{fp}, foldedMark) {
			m.from, m.to = m.from+c, m.to+c
			found = append(found, m)
		}
		c = e + 1
	}
	return found
}

// stepRune says whether a rune instruction consumes r.
func stepRune(in *syntax.Inst, r rune) bool {
	switch in.Op {
	case syntax.InstRune:
		return in.MatchRune(r)
	case syntax.InstRune1:
		return r == in.Rune[0]
	case syntax.InstRuneAny:
		return true
	case syntax.InstRuneAnyNotNL:
		return r != '\n'
	}
	return false
}

// redacted is s with its secrets replaced, for text stored outside events (SPEC P1).
func redacted(s string) string { r, _ := redact(s); return r }

// redact replaces secrets with a marker and says which kinds it found ("" when none): every kind is matched on the text
// as given, overlapping matches are replaced once, and every kind that matched is named (task 211).
func redact(s string) (string, string) {
	found := secretSpans(s)
	kinds := make([]string, len(found))
	for i, f := range found {
		kinds[i] = f.kind
	}
	return replaceSpans(s, found), kindsIn(strings.Join(kinds, ","))
}

// kindsIn is the secret kinds named in a comma-separated list, each once, in the order redact checks them.
func kindsIn(list string) string {
	named := map[string]bool{}
	for _, k := range strings.Split(list, ",") {
		named[k] = true
	}
	var out []string
	for _, p := range secretPatterns {
		if named[p.name] {
			out = append(out, p.name)
			delete(named, p.name) // two patterns share assigned-secret
		}
	}
	return strings.Join(out, ",")
}

type anchorHit struct{ typ, value string }

var (
	pathRe = regexp.MustCompile(`(?:[A-Za-z]:[\\/])?(?:[\w.-]+[\\/])+[\w.-]+\.(?:md|go|mjs|js|ts|json|jsonl|py|sh|txt|yaml|yml|toml|db|ps1|html|csv)\b`)
	urlRe  = regexp.MustCompile(`https?://[^\s<>"'\x60)\]]+`)
)

// anchors extracts code-made tags: tools, paths, urls and the configured extra ones. Commit ids are text, not tags
// (SPEC G5).
func anchors(text, kind, toolName string) []anchorHit {
	var out []anchorHit
	seen := map[string]bool{}
	put := func(t, v string) {
		if !seen[t+v] {
			seen[t+v] = true
			out = append(out, anchorHit{t, v})
		}
	}
	if toolName != "" {
		put("tool", toolName)
	}
	switch kind {
	case "thinking", "injected", "summary":
		return out // anchors come from what was said or done, not from reasoning or re-sent text
	}
	textAnchors(text, put)
	if (kind == "prompt" || kind == "steering") && pinRe.MatchString(text) {
		put("pin", "user")
	}
	return out
}

// textAnchors puts the paths, the configured extra anchors and the urls a text names.
func textAnchors(text string, put func(typ, value string)) {
	slashed := strings.ReplaceAll(text, `\`, "/")
	for _, m := range pathRe.FindAllString(slashed, 200) {
		put("path", m)
	}
	for _, a := range extraAnchors {
		for _, m := range a.re.FindAllString(text, 50) {
			put(a.name, m)
		}
	}
	for _, m := range urlRe.FindAllString(text, 50) {
		put("url", strings.TrimRight(m, ".,;:"))
	}
}

// secretNamed is a text that held a secret or names a kind of one: a lesson's evidence never splits such a result at
// JSON's punctuation (SPEC L1).
var secretNamed = regexp.MustCompile(`(?i)\[REDACTED:|password|passwd|pwd|secret|token|api[ _-]?key|credential`)

// splitsAtJSON says a lesson's evidence may split this redacted result at JSON's punctuation (SPEC L1): not when it names a
// secret, was cut at import, or holds a JSON escape other than \\ (\u, \/, \n...), which can hide the space or text a pattern needs.
func splitsAtJSON(text string) bool {
	return !secretNamed.MatchString(withoutNamedSafe(text)) && !strings.Contains(text, " chars cut, full text in the raw copy") && !strings.Contains(strings.ReplaceAll(text, `\\`, ""), `\`) // a path's \\ hides no space
}

// withoutNamedSafe is text without the words that name no secret though secretNamed would read one (task 190, advise
// trace-190): a model's token counts, a tokenizer, and a field of a plain name whose whole value was redacted, its
// secret gone. A marker in a longer value or under a key that is no plain name still names one.
func withoutNamedSafe(text string) string {
	// the field first, so a "tokenizer" key keeps its name; then the words, again while one goes, as a match takes the
	// blank the next one needs (review 4509279e9df00b17)
	s := redactedField.ReplaceAllStringFunc(withoutTokenCounts(text), func(f string) string {
		m := redactedField.FindStringSubmatch(f)
		if !slices.ContainsFunc(secretPatterns, func(p secretPattern) bool { return p.name == m[1] }) {
			return f // a kind the redactor never writes is no redaction (review 0a6768caf196e8b9)
		}
		return m[2]
	})
	for t := tokenizerWord.ReplaceAllString(s, "$1$2"); t != s; t = tokenizerWord.ReplaceAllString(s, "$1$2") {
		s = t
	}
	return s
}

var (
	// edges in any script: RE2's \b knows only ASCII, so tokenizer密钥 would pass as a word (review bc9cb1fb77d82b99)
	tokenizerWord = regexp.MustCompile(`(?i)(^|[^\p{L}\p{M}\p{N}_])tokeni[sz](?:e|es|ed|er|ers|ing|ation)([^\p{L}\p{M}\p{N}_]|$)`)
	redactedField = regexp.MustCompile(`"[A-Za-z][A-Za-z0-9_-]*"\s*:\s*"\[REDACTED:([a-z0-9-]+)\]"\s*([,}\]])`)
)

// hidesSecret says splitting this result at JSON's punctuation shows a secret the redactor missed in it whole, so it is
// no lesson's evidence at all (SPEC L1).
func hidesSecret(text string) bool { _, kinds := redact(wordsSpaced(text)); return kinds != "" }

// wordsSpaced is text split at JSON's punctuation with its words one ASCII space apart, as the matcher sees them: a
// no-break space splits words for strings.Fields but is no \s for the redaction patterns.
func wordsSpaced(text string) string { return strings.Join(strings.Fields(jsonSpaced(text)), " ") }

// tokenCounts are fields named like a model's usage counters ("…_tokens") whose value is a number. Such a number could
// be a code, but the same field written with spaces is quotable too, and no pattern redacts a bare number (SPEC L1's bar).
// Only the word "tokens" leaves the field's name: password_reset_tokens still names a password.
var tokenCounts = regexp.MustCompile(`(?i)"(?:\w*_?tokens|tokens_in_context_window)"\s*:\s*\d+\s*[,}]`)

func withoutTokenCounts(text string) string {
	return tokenCounts.ReplaceAllStringFunc(text, func(s string) string { return tokensWord.ReplaceAllString(s, "count") })
}

var tokensWord = regexp.MustCompile(`(?i)tokens`)
