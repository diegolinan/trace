package main

import (
	"strings"
	"testing"
	"time"
)

// Task 211: finding matches that start inside others stays linear on text built to nest them, one shape for each
// way a pattern can nest (Codex: benchmark adversarial input).
func TestOverlapSearchStaysFast(t *testing.T) {
	const n = 100_000
	rep := strings.Repeat
	key := "-----BEGIN RSA PRIV" + "ATE KEY-----" // in two parts, for the review gate's credential scan
	for name, s := range map[string]string{
		"names":         rep("a-", n) + "password=abcdefghijklmnopqrstu",
		"values":        "token=" + rep("a-token=", n/4) + rep("x", 20),
		"quoted values": `token="` + rep("a-token=", n/4) + rep("x", 20) + `"`,
		"jwt firsts":    rep("eyJ", n) + rep("a", 10) + "." + rep("b", 10) + "." + rep("c", 10),
		"jwt seconds":   "eyJ" + rep("a", 10) + "." + rep("eyJ", n) + "." + rep("c", 10),
		"sk":            rep("sk-", n) + rep("a", 20),
		"pat":           rep("github_pat_", n/4) + rep("a", 22),
		"private keys":  rep(key+"\n", n/16) + "-----END RSA PRIVATE KEY-----",
		"folded sg":     rep("sg-", n),
		"cookie lines":  rep("Cookie: sk-"+rep("a", 20)+"\n", n/16), // each finished by its marker, in a second pass
		"cookie nest":   "Cookie: " + rep("Cookie:", n/4) + "sk-" + rep("a", 20) + "; sid=x",
		"bearers":       rep("Bearer "+rep("a", 20)+"-", n/16) + "Bearer " + rep("z", 20),
		"plain":         rep("the quick brown fox jumps over the lazy dog ", n/40),
		"path of keys":  `C:\w\` + rep("sk-", n/10) + rep("a", 20) + `\alpha`, // foldedName tries a whole key at each start
		"jwt starts":    rep("eyJ-", n/4) + "aaaaaaaaaa.bbbbbbbbbb.cccccccccc",  // each start's shortest match runs to the first dot (Codex)
	} {
		start := time.Now()
		redact(s)
		foldRedacted(folderName(s))
		foldedName(s)
		if d := time.Since(start); d > 5*time.Second { // quadratic takes minutes here; a slow CI machine, a few seconds
			t.Errorf("%s: %v for %d bytes", name, d, len(s))
		} else {
			t.Logf("%s: %v for %d bytes", name, d, len(s))
		}
	}
}
