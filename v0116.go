package main

import (
	"regexp"
	"slices"
	"strings"
)

// v0.3.116 (clean.go and config.go at 1844d03a3) is the one release that wrote redaction markers into project roles
// (task 207); every release before it wrote the path folded as it was. Its role-making is kept here, as it was, only so
// the mend can tell a role it made and make that role again from its path (task 211, agreed with Codex): an exact
// comparison, where guessing its boundaries left one case after another.

const v0116CookiePair = `(?:\[REDACTED:[a-z-]+\]|[^\s=;"'` + "`" + `\\,]+=(?:"[^"\r\n\\]*"|\\"[^"\r\n\\]*\\"|[^\s;"'` + "`" + `\\,|&<>()]*))`

var v0116Secret = []secretPattern{
	{"cookie", regexp.MustCompile(`(?i)["'](?:set-)?cookie["'][ \t]*:\s*(?:"(?:[^"\\]|\\.)*"|\[(?:[^\]"]|"(?:[^"\\]|\\.)*")*\])|\b(?:set-)?cookie(?:[ \t]*[:=][ \t]+(?:"[^"\r\n\\=]*=[^"\r\n\\]*"|` + v0116CookiePair + `)(?:;[ \t]*` + v0116CookiePair + `)*|[ \t]*[:=]` + v0116CookiePair + `)`)},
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
	{"assigned-secret", regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:SECRET|PASSWORD|PASSWD)["']?\s*[:=]\s*(?:"(?:[^"\\\n]|\\.)+"|'(?:[^'\\\n]|\\.)+'|["']?[A-Za-z0-9._~+/-]{16,})`)},
	{"assigned-secret", regexp.MustCompile(`(?i)\b[A-Z0-9_-]*(?:API[_-]?KEY|TOKEN)["']?\s*[:=]\s*(?:"(?:[^"\s\\]|\\.){16,}"|'(?:[^'\s\\]|\\.){16,}'|["']?[A-Za-z0-9._~+/:%=-]{16,})`)},
}

var v0116Folded = []secretPattern{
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

// v0116Role is the role v0.3.116 made for dir: projectRole(dir) = "project:" + foldRedacted(folderName(redacted(dir))).
func v0116Role(dir string) string {
	s := dir
	for _, p := range v0116Secret { // each kind in order, on the text the ones before it left
		s = p.re.ReplaceAllString(s, "[REDACTED:"+p.name+"]")
	}
	f := folderName(s)
	type span struct {
		from, to int
		kind     string
	}
	var spans []span
	for _, p := range v0116Folded {
		for _, ix := range p.re.FindAllStringIndex(f, -1) {
			spans = append(spans, span{ix[0], ix[1], p.name})
		}
	}
	slices.SortStableFunc(spans, func(a, b span) int { return a.from - b.from })
	var b strings.Builder
	at := 0
	for i := 0; i < len(spans); {
		cur := spans[i]
		for i++; i < len(spans) && spans[i].from < cur.to; i++ {
			cur.to = max(cur.to, spans[i].to)
		}
		b.WriteString(f[at:cur.from] + "redacted-" + cur.kind)
		at = cur.to
	}
	return "project:" + b.String() + f[at:]
}
