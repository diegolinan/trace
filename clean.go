package main

import (
	"regexp"
	"slices"
	"strings"
)

// The one place secrets are removed before anything is stored (a single redaction choke point).
// The raw copy is not redacted: it is a byte copy of a transcript that already sits on this disk.
var secretPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	// First, so no other pattern takes part of a cookie and hides the rest. A JSON key takes its string or array (over
	// lines too); a plain header, which must start with a name=value pair (or "a=b" quoted), takes the rest of the line
	// but stops at an unescaped quote or a \n escape, where a JSON string holding it ends.
	{"cookie", regexp.MustCompile(`(?i)["'](?:set-)?cookie["'][ \t]*:\s*(?:"(?:[^"\\]|\\.)*"|\[(?:[^\]"]|"(?:[^"\\]|\\.)*")*\])|\b(?:set-)?cookie(?:[ \t]*[:=][ \t]+(?:"[^"\r\n\\=]*=[^"\r\n\\]*"|`+cookiePair+`)(?:;[ \t]*`+cookiePair+`)*|[ \t]*[:=]`+cookiePair+`)`)},
	// ("Cookie: a=1; b=2" is a header; "Cookie:a=1" with no space is taken as an unquoted shell word, which any ; ends.)
	{"private-key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)},
	{"openrouter-key", regexp.MustCompile(`sk-or-v1-[A-Za-z0-9]{20,}`)},
	{"sk-key", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`)},
	{"github-token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`)},
	{"github-pat", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{22,}`)},
	{"slack-webhook", regexp.MustCompile(`https://hooks\.slack\.com/services/[A-Za-z0-9/]+`)},
	{"sendgrid-key", regexp.MustCompile(`\bSG\.[A-Za-z0-9_-]{22}\.[A-Za-z0-9_-]{43}\b`)},
	{"db-url-credentials", regexp.MustCompile(`\b(?:postgres(?:ql)?|mysql|mongodb(?:\+srv)?|redis|amqp)://[^:@/\s]+:[^@/\s]+@`)},
	{"google-oauth-secret", regexp.MustCompile(`\bGOCSPX-[A-Za-z0-9_-]{20,}`)},
	{"mailgun-key", regexp.MustCompile(`\bkey-[0-9a-f]{32}\b`)},
	{"aws-key", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}`)},
	{"bearer", regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]{20,}=*`)},
	// A password or secret's quoted value goes whole, whatever its length; a token's or key's needs 16 characters, as
	// "unexpected token: "return"" is a parser's words.
	{"assigned-secret", regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:SECRET|PASSWORD|PASSWD)["']?\s*[:=]\s*(?:"(?:[^"\\\n]|\\.)+"|'(?:[^'\\\n]|\\.)+'|["']?[A-Za-z0-9._~+/-]{16,})`)},
	// A key's value goes whole, colons included ("id:private" keeps no part).
	{"assigned-secret", regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:API[_-]?KEY|TOKEN)["']?\s*[:=]\s*(?:"(?:[^"\s\\]|\\.){16,}"|'(?:[^'\s\\]|\\.){16,}'|["']?[A-Za-z0-9._~+/:%=-]{16,})`)},
}

// cookiePair is one name=value of a plain cookie header (RFC 6265 shape) or an earlier redaction's marker: the value is
// quoted (JSON-escaped too) or runs to a space, a quote, a backtick, a backslash, a comma or a semicolon, so the match
// never takes text around the header (a shell argument's quote, the next option, a JSON string's end).
const cookiePair = `(?:\[REDACTED:[a-z-]+\]|[^\s=;"'` + "`" + `\\,]+=(?:"[^"\r\n\\]*"|\\"[^"\r\n\\]*\\"|[^\s;"'` + "`" + `\\,|&<>()]*))`

// foldedPatterns are the token kinds as a folder's name spells them (folderName: every character not a letter or a
// digit becomes "-", any case), for a role or a transcript folder made from a path that held one (task 207). Only the
// kinds with a fixed prefix: a password, cookie, bearer, key or database URL folded is a shape ordinary folder names
// have ("password-manager-application"), so those are caught only where the path is still whole (SPEC P4).
var foldedPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"openrouter-key", regexp.MustCompile(`(?i)sk-or-v1-[a-z0-9]{20,}`)},
	{"sk-key", regexp.MustCompile(`(?i)\bsk-[a-z0-9-]{20,}`)},
	{"github-token", regexp.MustCompile(`(?i)\bgh[pousr]-[a-z0-9]{30,}`)},
	{"github-pat", regexp.MustCompile(`(?i)\bgithub-pat-[a-z0-9-]{22,}`)},
	{"slack-webhook", regexp.MustCompile(`(?i)https---hooks-slack-com-services-[a-z0-9-]+`)},
	{"sendgrid-key", regexp.MustCompile(`(?i)\bsg-[a-z0-9-]{22}-[a-z0-9-]{43}`)},
	{"google-oauth-secret", regexp.MustCompile(`(?i)\bgocspx-[a-z0-9-]{20,}`)},
	{"mailgun-key", regexp.MustCompile(`(?i)\bkey-[0-9a-f]{32}\b`)},
	{"aws-key", regexp.MustCompile(`(?i)\bakia[0-9a-z]{16}\b`)},
	{"jwt", regexp.MustCompile(`(?i)\beyj[a-z0-9-]{10,}-[a-z0-9-]{10,}-[a-z0-9-]{10,}`)},
}

// foldRedacted is a folder-name-shaped s with the token kinds it spells replaced by redacted-<kind>. Every kind is
// matched on the whole s first and overlapping matches are joined, so one kind's match inside another's (an sk- in a
// SendGrid key) never leaves the rest of the other out (Codex's review of 207).
func foldRedacted(s string) string {
	type span struct {
		from, to int
		kind     string
	}
	var spans []span
	for _, p := range foldedPatterns {
		for _, ix := range p.re.FindAllStringIndex(s, -1) {
			spans = append(spans, span{ix[0], ix[1], p.name})
		}
	}
	if len(spans) == 0 {
		return s
	}
	slices.SortStableFunc(spans, func(a, b span) int { return a.from - b.from })
	var b strings.Builder
	at := 0
	for i := 0; i < len(spans); {
		cur := spans[i]
		for i++; i < len(spans) && spans[i].from < cur.to; i++ {
			cur.to = max(cur.to, spans[i].to)
		}
		b.WriteString(s[at:cur.from] + "redacted-" + cur.kind)
		at = cur.to
	}
	return b.String() + s[at:]
}

// redacted is s with its secrets replaced, for text stored outside events (SPEC P1).
func redacted(s string) string { r, _ := redact(s); return r }

// redact replaces secrets with a marker and says which kinds it removed ("" when none).
func redact(s string) (string, string) {
	var hit []string
	for _, p := range secretPatterns {
		if p.re.MatchString(s) {
			s = p.re.ReplaceAllString(s, "[REDACTED:"+p.name+"]")
			if !slices.Contains(hit, p.name) { // two patterns share assigned-secret
				hit = append(hit, p.name)
			}
		}
	}
	return s, strings.Join(hit, ",")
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
	return !secretNamed.MatchString(withoutTokenCounts(text)) && !strings.Contains(text, " chars cut, full text in the raw copy") && !strings.Contains(strings.ReplaceAll(text, `\\`, ""), `\`) // a path's \\ hides no space
}

// hidesSecret says splitting this result at JSON's punctuation shows a secret the redactor missed in it whole, so it is
// no lesson's evidence at all (SPEC L1).
func hidesSecret(text string) bool { _, kinds := redact(wordsSpaced(text)); return kinds != "" }

// wordsSpaced is text split at JSON's punctuation with its words one ASCII space apart, as the matcher sees them: a
// no-break space splits words for strings.Fields but is no \s for the redaction patterns.
func wordsSpaced(text string) string { return strings.Join(strings.Fields(jsonSpaced(text)), " ") }

// tokenCounts are fields named like a model's usage counters ("…_tokens") whose value is a number. Such a number could
// be a code, but the same field written with spaces is quotable too, and no pattern redacts a bare number (SPEC L1's bar).
// Only the word "tokens" leaves the field's name: password_reset_tokens still names a password.
var tokenCounts = regexp.MustCompile(`(?i)"\w*_?tokens"\s*:\s*\d+\s*[,}]`)

func withoutTokenCounts(text string) string {
	return tokenCounts.ReplaceAllStringFunc(text, func(s string) string { return tokensWord.ReplaceAllString(s, "count") })
}

var tokensWord = regexp.MustCompile(`(?i)tokens`)
