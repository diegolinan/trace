package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// loopLine is what a Claude Code main session hears when one failure came back 3 times in a turn (SPEC W10).
const loopLine = "trace: the same failure came back 3 times this turn: %s. Try a materially different approach, or ask %s."

// errorLine and testSummary are TokenEconomizer's ERR_RE (tokeneconomizer/loopguard/state.py:20-28, MIT, ported from
// TokenEconomizer, changed): split in two so a line naming an error wins over a failing-test summary, with a Go compile,
// vet or test line (after a tool's name, as vet writes it) and the first line of a PowerShell error record (5.1 and 7)
// added.
var (
	errorLine   = regexp.MustCompile(`(?i)Traceback \(most recent call last\)|\b\w*Error\b|\bFAILED\b|\bassert\b|Exception|errors during collection|^\s*(?:[\w.-]+: )?\S+\.go:\d+(?::\d+)?: |(?-i:^[\w.-]+ : \S|^[A-Z][a-z]+-[A-Z]\w*: )`)
	testSummary = regexp.MustCompile(`(?i)^# fail [1-9]|^not ok \d|\b[1-9]\d* (?:failing|failures?)\b|Failures: [1-9]|(?-i:^--- FAIL: |^FAIL\t|^FAIL$)`)
	lineCol     = regexp.MustCompile(`:\d+(?::\d+)?:`)
	hexNumber   = regexp.MustCompile(`0[xX][0-9a-fA-F]+|\b[0-9a-fA-F]{7,}\b`)
)

// failureLine is the first line of a failing output that names an error, else the first failing-test summary, else "".
func failureLine(out string) string {
	lines := strings.Split(out, "\n")
	for _, re := range []*regexp.Regexp{errorLine, testSummary} {
		for _, l := range lines {
			if l = strings.TrimRight(l, "\r"); re.MatchString(l) {
				return l
			}
		}
	}
	return ""
}

// failureSig is a failure line without the digits of its line:col or its hexadecimal numbers, so the same failure at
// another line or address is one; ported from TokenEconomizer's _failure_sig (loopguard/state.py:124-138), changed:
// it keeps paths and other digits, which TE drops, merging different failures.
func failureSig(line string) string {
	return strings.TrimSpace(hexNumber.ReplaceAllString(lineCol.ReplaceAllString(line, "::"), ""))
}

// markTurn starts a turn for the loop guard: a typed prompt writes a new key (SPEC W10).
func markTurn(in hookInput, home string) {
	if !isOn(cfg.LoopGuard) || home == "" {
		return
	}
	dir := filepath.Join(home, "nudge")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(nudgeFile(dir, in.SessionID, "turn"), []byte(fmt.Sprint(time.Now().UnixNano())), 0o644)
}

// loopGuard is loopLine when this main-session failure's signature is 3 of the turn's last 8 counted failures, the
// first time in the turn; else "". Each counted failure is appended to one file and read back, so parallel calls lose
// none.
func loopGuard(in hookInput, home string) string {
	line := failureLine(in.Error)
	if !isOn(cfg.LoopGuard) || in.AgentID != "" || in.IsInterrupt || line == "" || home == "" {
		return ""
	}
	dir := filepath.Join(home, "nudge")
	turn, _ := os.ReadFile(nudgeFile(dir, in.SessionID, "turn"))
	sig := sha(failureSig(line))
	log := appendFailure(nudgeFile(dir, in.SessionID, "loops"), string(turn)+"\t"+sig+"\n") // the hash only: output can hold secrets (SPEC P)
	if repeats(log, string(turn), sig) < 3 || !firstNudge(dir, in.SessionID, "loop-"+string(turn)) {
		return ""
	}
	return fmt.Sprintf(loopLine, clip(strings.TrimSpace(line), 120), userName())
}

// nudgeFile is dir/<session>-<what>, the session reduced to the characters a file name keeps.
func nudgeFile(dir, session, what string) string {
	return filepath.Join(dir, notNameChar.ReplaceAllString(session, "")+"-"+what)
}

// appendFailure appends one line to path in one write and returns the whole file after it.
func appendFailure(path, line string) string {
	os.MkdirAll(filepath.Dir(path), 0o755)
	if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		f.WriteString(line)
		f.Close()
	}
	b, _ := os.ReadFile(path)
	return string(b)
}

// repeats counts sig among the last 8 failures of turn in log.
func repeats(log, turn, sig string) int {
	var sigs []string
	for _, l := range strings.Split(log, "\n") {
		if f := strings.Split(l, "\t"); len(f) == 2 && f[0] == turn {
			sigs = append(sigs, f[1])
		}
	}
	n := 0
	for _, s := range sigs[max(0, len(sigs)-8):] {
		if s == sig {
			n++
		}
	}
	return n
}
