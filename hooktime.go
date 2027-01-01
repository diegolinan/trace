package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Hook timing (SPEC Y2e, task 167): Claude Code records a hook's duration only when the hook printed something, so
// TRACE times every run itself and appends one line to <home>/health/hooktimes.jsonl: the event, the whole run and
// each timed step, in milliseconds, and the characters it printed. No content, no session or project: numbers only.

// hookSteps are this process's timed steps; one process answers one hook, but tests run hooks side by side.
var (
	hookSteps   = map[string]float64{}
	hookStepsMu sync.Mutex
)

// Prompt budget (SPEC A11a, task 271): the host cancels a prompt's hook at 10 s and then drops all it printed, so a
// prompt's parts have promptBudget from the start of the run, and all its work, the output-size row included, hookBudget.
// hookStart is that start (runHook's clock); a hook called directly, as tests do, starts when it is called. Variables
// so tests can shorten them.
var (
	promptBudget, hookBudget = 6 * time.Second, 8 * time.Second
	hookStart                time.Time
	hookCut                  string // the part a prompt's hook left unfinished when its time ran out
)

// hookBegan is the start the prompt budget counts from.
func hookBegan() time.Time {
	if hookStart.IsZero() {
		return time.Now()
	}
	return hookStart
}

// cutAt names the part the prompt's time ran out in, for the timing line.
func cutAt(step string) {
	hookStepsMu.Lock()
	defer hookStepsMu.Unlock()
	hookCut = step
}

// wasCut says whether this hook's time ran out in one of its parts.
func wasCut() bool {
	hookStepsMu.Lock()
	defer hookStepsMu.Unlock()
	return hookCut != ""
}

// timed runs f and adds its time to step.
func timed(step string, f func() string) string {
	defer addStep(step, time.Now())
	return f()
}

func addStep(step string, start time.Time) {
	hookStepsMu.Lock()
	defer hookStepsMu.Unlock()
	hookSteps[step] += ms(time.Since(start))
}

func ms(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/100) / 10 }

type hookTiming struct {
	TS    string             `json:"ts"`
	Event string             `json:"event"`
	MS    float64            `json:"ms"`
	Out   int                `json:"out_chars"` // always there, 0 and false included (task 196)
	Err   bool               `json:"error"`
	Steps map[string]float64 `json:"steps_ms,omitempty"`
	Cut   string             `json:"cut,omitempty"` // the part a prompt's time ran out in (SPEC A11a)
}

// hookTimesMax is the size at which the file starts over, the old one kept as hooktimes.1.jsonl.
const hookTimesMax = 4 << 20

// logHookTime appends the run's line; a file that cannot be written loses the line, never the hook.
func logHookTime(home string, in hookInput, host, projects string, start time.Time, out string, failed bool) {
	if ok, _ := admitted(in, host, projects); !ok || home == "" || in.Event == "" {
		return // a hook out of scope leaves no trace (Codex review de50d7e0)
	}
	event := "unknown" // only an event TRACE listens to is written as given: the name comes from the host (a34704fe)
	for _, e := range hookEvents {
		if e.name == in.Event {
			event = in.Event
		}
	}
	dir := healthDir(home)
	if os.MkdirAll(dir, 0o755) != nil {
		return
	}
	path := filepath.Join(dir, "hooktimes.jsonl")
	// shortcut: best effort; two hooks rotating at once can lose the kept file (timing numbers only). Agreed with Codex
	// on 2026-12-19 as P3 with no cross-process lock on the hook path (SPEC Y2e); add one only if the history matters.
	if st, err := os.Stat(path); err == nil && st.Size() > hookTimesMax {
		os.Rename(path, filepath.Join(dir, "hooktimes.1.jsonl"))
	}
	hookStepsMu.Lock()
	line, _ := json.Marshal(hookTiming{time.Now().UTC().Format(time.RFC3339), event, ms(time.Since(start)), len([]rune(out)), failed, hookSteps, hookCut})
	hookStepsMu.Unlock()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(line, '\n'))
}
