package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/ncruces/go-sqlite3"
)

// check is one project rule a command can verify. After a tool call whose name matches On and whose file path or
// command matches Match, TRACE runs Run in the session's folder; a non-zero exit is a violation, and its output is
// shown to the agent at once. A rule in context is still broken when nothing checks it (queue Q50, 2026-11-13: B
// wrote files the contract forbids with the contract loaded), so the checks come first and their log is the baseline.
type check struct {
	Name  string `json:"name"`
	On    string `json:"on"`    // tool-name regexp, as in Claude Code's hook matchers; empty: every tool
	Match string `json:"match"` // regexp on the tool's file path or command; empty: any
	Run    string `json:"run"`    // shell command
	Before bool   `json:"before"` // run before the tool call and stop it on failure (SPEC C3), not after
}

// applies says whether the check follows this tool call: On matches the tool's name (empty: every tool) and Match
// the file it wrote or the command it ran. A pattern that does not compile is the error; callers then ignore ok.
func (c check) applies(tool, target string) (ok bool, err error) {
	on, err := regexp.Compile(`^(?:` + c.On + `)$`)
	if err != nil {
		return
	}
	match, err := regexp.Compile(c.Match)
	if err != nil {
		return
	}
	return (c.On == "" || on.MatchString(tool)) && match.MatchString(target), nil
}

// checkLimit is the time all the checks of one tool call share, under the hook's 60 seconds (SPEC C2).
var checkLimit = 45 * time.Second

// checkMatcher is the PostToolUse matcher for the configured checks: empty when there are none, so no hook is
// installed and no tool call starts a process.
func checkMatcher(cs []check) string {
	var ons []string
	for _, c := range cs {
		if c.On == "" {
			return "*"
		}
		ons = append(ons, c.On)
	}
	return strings.Join(ons, "|")
}

// toolTarget is what Match is tested against: the file a tool wrote or the command it ran.
func toolTarget(raw json.RawMessage) string {
	var in map[string]any
	json.Unmarshal(raw, &in)
	var parts []string
	for _, k := range []string{"file_path", "path", "notebook_path", "command"} {
		if s, ok := in[k].(string); ok && s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

// runChecks runs every check that matches this tool call, logs each run, and returns the text the agent sees:
// empty when all passed. A check whose patterns do not compile is reported, never skipped silently.
func runChecks(store *lazyStore, in hookInput, cs []check, shell shellFunc) string {
	failed, notes := checkFindings(store, in, cs, shell)
	// Claude Code swaps hook text over 10,000 characters for a file path and a preview the agent may never open.
	return clip(strings.Join(append(notes, failed...), "\n\n"), 9000)
}

// checkFindings runs every check that matches this tool call and logs each run: failed are the checks that failed,
// notes those that could not judge (misconfigured, or out of time), which never stop a call (SPEC C3).
func checkFindings(store *lazyStore, in hookInput, cs []check, shell shellFunc) (failed, notes []string) {
	db := store.open()
	target := toolTarget(in.ToolInput)
	ctx, cancel := context.WithTimeout(context.Background(), checkLimit)
	defer cancel()
	var busy [][]any // runs the store was too busy to log: tried again after every verdict, so never at a check's cost
	limit := time.Now().Add(checkLimit + 3*time.Second)
	defer func() { logCheckRuns(store, busy, limit) }()
	for _, c := range cs {
		applies, err := c.applies(in.ToolName, target)
		if err != nil {
			notes = append(notes, fmt.Sprintf("TRACE check %q is misconfigured: %v", c.Name, err))
			continue
		}
		if !applies {
			continue
		}
		if ctx.Err() != nil {
			notes = append(notes, fmt.Sprintf("TRACE check %q was not run: the checks' %s for this tool call ran out.", c.Name, checkLimit))
			continue
		}
		text, cut, run := runCheck(ctx, db != nil || store.busy, in, c, target, shell)
		if run != nil && (db == nil || !logCheckRun(db, run)) {
			busy = append(busy, run)
		}
		if cut {
			notes = append(notes, fmt.Sprintf("TRACE check %q was not run: the checks' %s for this tool call ran out.", c.Name, checkLimit))
		} else if text != "" {
			failed = append(failed, text)
		}
	}
	return failed, notes
}

// runCheck runs one check: the failure text, or "" when it passed; cut when a check before the call was stopped by
// the limit, which gives no verdict, so the call goes on; run is its check_run row, built only when it can be logged.
func runCheck(ctx context.Context, rows bool, in hookInput, c check, target string, shell shellFunc) (failure string, cut bool, run []any) {
	text, err := shell(ctx, in.Cwd, c.Run, "TRACE_TOOL="+in.ToolName, "TRACE_TARGET="+target) // SPEC C4
	// taken first: redacting a long output must not turn a failure into a cut
	cut = c.Before && errors.Is(err, errCheckCut)
	if rows { // redacted first: a cut can halve a secret
		run = []any{time.Now().UTC().Format(time.RFC3339), in.SessionID, c.Name, in.ToolName, redacted(target), err == nil, clip(redacted(text), 4000)}
	}
	if err == nil || cut {
		return "", cut, run
	}
	return checkFailure(c, in.ToolName, err, redacted(text)), false, run
}

// logCheckRun logs a check's run at once, never waiting for the lock, so it takes no check's time (SPEC C3); false
// when the store was busy (A11a).
func logCheckRun(db *sql.DB, run []any) bool {
	if db == nil {
		return true
	}
	_, err := db.ExecContext(context.WithValue(context.Background(), noWait{}, true), "insert into check_run(ts, session_id, name, tool, target, ok, output) values (?, ?, ?, ?, ?, ?, ?)", run...)
	if err != nil && !isBusy(err) {
		fmt.Fprintln(os.Stderr, "trace: a check's run was not logged:", err)
	}
	return err == nil || !isBusy(err)
}

func isBusy(err error) bool { return errors.Is(err, sqlite3.BUSY) || errors.Is(err, sqlite3.LOCKED) }

// logCheckRuns tries the busy runs again, for up to 10 s and until limit, a few seconds after the checks' own (SPEC
// C2; a reopening started before it may end about two seconds after), so every run is logged unless another process
// holds the store that long; a store the hook could not open because it was busy is opened again first.
func logCheckRuns(store *lazyStore, runs [][]any, limit time.Time) {
	if len(runs) == 0 {
		return
	}
	stop := time.Now().Add(10 * time.Second)
	if limit.Before(stop) {
		stop = limit
	}
	db := store.reopen(stop)
	if db == nil {
		fmt.Fprintln(os.Stderr, "trace:", len(runs), "check runs were not logged: the store could not be opened")
		return
	}
	for i := 0; i < len(runs); {
		if logCheckRun(db, runs[i]) { // never waits: an insert past stop costs milliseconds, not a lost run
			i++
			continue
		}
		if time.Now().After(stop) {
			fmt.Fprintln(os.Stderr, "trace:", len(runs)-i, "check runs were not logged: the store stayed busy")
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// checkFailure is what the agent reads about a failed check: after the call, fix it; before, the call did not run.
func checkFailure(c check, tool string, err error, text string) string {
	how := fmt.Sprintf("failed after %s (%v). Fix this before going on", tool, err)
	if c.Before {
		how = fmt.Sprintf("failed, so %s did not run (%v). Do what it asks, or ask the user", tool, err)
	}
	return fmt.Sprintf("TRACE check %q %s:\n%s", c.Name, how, clip(strings.TrimSpace(text), 2000))
}

// runShell runs one check command in dir with the platform's shell, until ctx ends. Then shellCommand's Cancel
// ends every process the command started; WaitDelay stops the wait for a pipe a stray child still holds.
// A check the limit stopped returns errCheckCut; one that ended on its own before it does not, even if a child it left
// holds the output past the limit (task 163): Go calls Cancel only when ctx ends before it has seen the process end.
// Limit (advise trace-163e): a shell that dies by SIGKILL as Cancel races Wait is taken as cut, whoever sent it.
func runShell(ctx context.Context, dir, command string, env ...string) (string, error) {
	cmd := shellCommand(ctx, command)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = 2 * time.Second
	var stopped atomic.Bool
	stop := cmd.Cancel
	cmd.Cancel = func() error {
		err := stop()
		stopped.Store(err == nil) // an error: it had ended already
		return err
	}
	b, err := cmd.CombinedOutput()
	ps := cmd.ProcessState
	switch {
	case ps == nil && ctx.Err() != nil && errors.Is(err, ctx.Err()): // the limit ran out before it started (review 43f36a0f9052a3db); another start error stays (16efab832668a0cc)
		err = fmt.Errorf("%w (%v)", errCheckCut, err)
	case stopped.Load() && (ps == nil || endedByStop(ps)): // and not an exit of its own that won the race
		err = fmt.Errorf("%w (%v)", errCheckCut, err)
	case ps != nil && ps.Success():
		err = nil // it passed; a child it left held the output, or the limit came after its exit (review 3f1021bd1c74bd6e)
	}
	return string(b), err
}

// errCheckCut is a check the limit stopped: no verdict.
var errCheckCut = errors.New("stopped by the limit")

// anyCheckApplies says whether a check would run (or report itself misconfigured) for this tool call, so the common
// call opens no database and starts no process.
func anyCheckApplies(in hookInput, cs []check) bool {
	target := toolTarget(in.ToolInput)
	for _, c := range cs {
		if ok, err := c.applies(in.ToolName, target); ok || err != nil {
			return true
		}
	}
	return false
}

// ruleHook answers PostToolUse and UserPromptSubmit: the tasks due (a prompt only), the failed checks, then the rule
// card when it is due (reinject.go), as one output under Claude Code's 10,000-character cap. Checks run in the session's
// own folder.
func ruleHook(in hookInput, role, host, dbPath string, checks bool, w io.Writer) error {
	store := &lazyStore{path: dbPath}
	if in.Event == "UserPromptSubmit" {
		return promptHook(in, role, host, store, w)
	}
	defer store.close()
	parts := slices.DeleteFunc([]string{promptNow(in), // each part timed for hooktimes.jsonl (SPEC Y2e)
		timed("tasks", func() string { return dueTasks(in, host, store).text() }),
		timed("checks", func() string { return checksAfter(in, checks, store) }),
		timed("net", func() string { return promptNet(in, store, beforeNet) }),
		timed("recall", func() string { return decidedBefore(in, role, host, store) }),
		timed("card", func() string { return dueCard(in, role, host, store) }),
		timed("back", func() string { return userBack(in, host, store) })}, func(s string) bool { return s == "" })
	if len(parts) == 0 {
		return nil
	}
	return contextOut(w, in.Event, clip(strings.Join(parts, "\n\n"), outMax))
}

// outMax is where a hook's text is clipped, under Claude Code's 10,000-character cap; a prompt's clip at the end of a
// line adds "\n…", so it prints at most 4 bytes more (promptHook).
const outMax = 9500

// promptPart is what one part of a prompt's hook gave: its text and, for the tasks, what naming them marked.
type promptPart struct {
	text   string
	tasks  reminders
	panicV any
}

// promptHook is ruleHook for a prompt (SPEC A11a, task 271). Its parts run one after another, each in a goroutine,
// within promptBudget of the run's start. When the time runs out in a part, the hook prints the time and the parts
// done, names that part in the timing line and leaves it and those after it for a later prompt: the part's result is
// main's only if main takes it in time, over an unbuffered channel; else the part gives back what it marked itself.
// A reminder that is not wholly in what was written, clipped or lost to a failed write, gives back its marks too.
func promptHook(in hookInput, role, host string, store *lazyStore, w io.Writer) error {
	start := hookBegan()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cleanup, stopCleanup := context.WithDeadline(context.Background(), start.Add(hookBudget))
	defer stopCleanup()
	r := &promptRun{start: start, ctx: ctx, cancel: cancel, cleanup: cleanup, store: store, parts: []promptPart{{text: promptNow(in)}}}
	store.ctx, store.soon = ctx, start.Add(promptBudget*3/4)
	// the tasks part runs first, right after the time: what is left of the output is its room (advise trace-271r1)
	store.room = outMax - len(r.parts[0].text) - len("\n\n")
	r.run(promptSteps(in, role, host, store))
	err := r.say(w, in.Event)
	r.settle()
	return err
}

// promptStep is one part of a prompt's hook, named for the timing line (SPEC Y2e).
type promptStep struct {
	step string
	run  func() promptPart
}

// promptSteps are a prompt's parts, in the order they run and print.
func promptSteps(in hookInput, role, host string, store *lazyStore) []promptStep {
	pause := beforeNet // read before any part starts: a part left running never reads the seam (advise trace-271zg)
	return []promptStep{
		{"tasks", func() promptPart { r := dueTasks(in, host, store); return promptPart{text: r.text(), tasks: r} }},
		{"checks", func() promptPart { return promptPart{text: checksAfter(in, false, store)} }},
		{"net", func() promptPart { return promptPart{text: promptNet(in, store, pause)} }},
		{"recall", func() promptPart { return promptPart{text: decidedBefore(in, role, host, store)} }},
		{"card", func() promptPart { return promptPart{text: dueCard(in, role, host, store)} }},
		{"back", func() promptPart { return promptPart{text: userBack(in, host, store)} }},
	}
}

// promptRun is one prompt's hook run: its time, the store its parts share, and the parts done (SPEC A11a).
type promptRun struct {
	start     time.Time
	ctx       context.Context // ends when the prompt's time runs out: a part cut then makes no mark it has not started
	cancel    context.CancelFunc
	cleanup   context.Context // ends with the hook's 8 s: giving back and closing stay within them
	store     *lazyStore
	parts     []promptPart
	left      <-chan struct{} // closed when a tasks part cut by the time has given back its marks
	abandoned bool            // a part left running owns the store (it closes it)
}

// inTime says whether the prompt's time for its parts still lasts.
func (r *promptRun) inTime() bool { return time.Now().Before(r.start.Add(promptBudget)) }

// end is when the hook's 8 s end.
func (r *promptRun) end() time.Time { return r.start.Add(hookBudget) }

// run runs the steps one after another while the time lasts; where it runs out, that part is named as cut and it and
// those after it are left for a later prompt. One not started yet then is not started at all (Codex publish review
// 56932f7499d8).
func (r *promptRun) run(steps []promptStep) {
	for _, p := range steps {
		if !r.inTime() || !r.runPart(p) {
			cutAt(p.step)
			r.cancel()
			return
		}
	}
}

// runPart runs p in a goroutine and takes its result while the time lasts; false when the time ran out. The result is
// main's only if main takes it in time, over an unbuffered channel; else the part gives back what it marked itself.
func (r *promptRun) runPart(p promptStep) bool {
	got, ended := make(chan promptPart), make(chan struct{})
	go r.work(p, got, ended)
	timer := time.NewTimer(time.Until(r.start.Add(promptBudget)))
	defer timer.Stop()
	select {
	case d := <-got:
		if d.panicV != nil {
			r.giveUp(d)
		}
		if r.inTime() {
			r.parts = append(r.parts, d)
			return true
		}
		// taken in the same pick as the expired timer: late, so not said; main owns it and gives its marks back
		// (advise trace-271w)
		r.giveBack(d.tasks, false)
		return false
	case <-timer.C:
		r.abandoned = true
		if p.step == "tasks" {
			r.left = ended
		}
		return false
	}
}

// work is p's goroutine: it hands its result to main, or, once the time ran out, gives back what it marked and closes
// the store, which are its own then.
func (r *promptRun) work(p promptStep, got chan<- promptPart, ended chan<- struct{}) {
	defer close(ended)
	var d promptPart
	func() {
		defer func() { d.panicV = recover() }()
		d = timedPart(p.step, p.run)
	}()
	select {
	case got <- d:
	case <-r.ctx.Done():
		d.tasks.takeBack(r.cleanup, r.store.db, false) // nothing of it was said
		r.store.close()
	}
}

// giveUp is a part's panic: nothing is printed, so the reminders named so far give back their marks first, and the
// panic goes on where failOpen catches it (SPEC Y1).
func (r *promptRun) giveUp(d promptPart) {
	for _, p := range append(r.parts, d) {
		r.giveBack(p.tasks, false)
	}
	waitAtMost(time.Until(r.end()), r.store.close) // a close that stalls is left to the process's end
	panic(d.panicV)
}

// giveBack gives back what t marked and did not say, within the hook's 8 s: past them the host would drop even what
// was written (Codex review 17d1864c6a80c828); giving back left running then is the A11a residual.
func (r *promptRun) giveBack(t reminders, said bool) {
	if t.owesBack(said) {
		giveBackBy(r.end(), r.cleanup, r.store.path, t, said)
	}
}

// say writes the parts done, clipped to the output, and gives back the reminders whose marks did not reach the agent:
// said is written, and the reminders' block whole before the clip; with their room kept it always is, and if a later
// change broke that, nothing of it would count as said (advise trace-271r1).
func (r *promptRun) say(w io.Writer, event string) error {
	full, tasks, tasksEnd := joinParts(r.parts)
	text, kept := clipOutput(full)
	err := contextOut(w, event, text)
	r.giveBack(tasks, err == nil && tasksEnd <= kept)
	return err
}

// settle waits, within the hook's 8 s, for a tasks part cut by the time to give back its marks (main.go exits when the
// hook returns), and closes the store unless a part left running owns it (Codex publish review 81431531de54).
func (r *promptRun) settle() {
	if r.left != nil {
		select {
		case <-r.left:
		case <-r.cleanup.Done():
		}
	}
	if !r.abandoned {
		waitAtMost(time.Until(r.end()), r.store.close)
	}
}

// joinParts is the parts' text, with the reminders they said and the byte their block ends at (0: none). A tasks part
// with nothing to say but claims of its own still gives them back (Codex review df8498001fe8776a).
func joinParts(parts []promptPart) (string, reminders, int) {
	var b strings.Builder
	var tasks reminders
	tasksEnd := 0
	for _, p := range parts {
		if p.text == "" {
			if len(p.tasks.claimed) > 0 {
				tasks = p.tasks
			}
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(p.text)
		if len(p.tasks.lines) > 0 {
			tasks, tasksEnd = p.tasks, b.Len()
		}
	}
	return b.String(), tasks, tasksEnd
}

// clipOutput is full clipped to outMax, and how many of its bytes are kept. A clip right at a line's end puts its "…"
// on a line of its own, so a line ending there keeps its told command intact (Codex 99273c002b1d, 3126292a73c5).
func clipOutput(full string) (string, int) {
	text, kept := clipAt(full, outMax)
	if kept < len(full) && full[kept] == '\n' {
		text = full[:kept] + "\n…"
	}
	return text, kept
}

// timedPart runs a prompt's part as step (SPEC Y2e).
func timedPart(step string, run func() promptPart) promptPart {
	defer addStep(step, time.Now())
	return run()
}

// openGiveBack opens the store giveBack writes to; a test makes it stall, as a slow disk would.
var openGiveBack = openHookDB

// giveBackBy gives back, within the hook's time (ending at end), the marks of the reminders not said (notShown). The
// opener is read before the worker starts, so a worker left running never reads it (advise trace-271ze).
func giveBackBy(end time.Time, ctx context.Context, path string, r reminders, said bool) {
	open := openGiveBack
	waitAtMost(time.Until(end), func() { giveBack(ctx, open, path, r, said) })
}

// giveBack gives back the marks of the reminders not said, over a store of its own: after a cut the hook's store
// belongs to the part left running.
func giveBack(ctx context.Context, open func(string) (*sql.DB, error), path string, r reminders, said bool) {
	d, err := open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "trace: reminders not shown keep their marks:", err)
		return
	}
	defer d.Close()
	if err := r.takeBack(ctx, d, said); err != nil {
		fmt.Fprintln(os.Stderr, "trace: reminders not shown keep their marks:", err)
	}
}

// promptNow is the time for a prompt, which the host stamps with none (SPEC A11a); a tool call gets "".
func promptNow(in hookInput) string {
	if in.Event != "UserPromptSubmit" {
		return ""
	}
	return "Now: " + showAt(clockNow(), time.Local) + "." // the start block says the zone rule once; this stays short
}

// backAfter is how long the user must have been quiet in a session for their next prompt to say they are back.
const backAfter = 30 * time.Minute

// notTyped tells a prompt the host submitted for someone else (another session, a subagent, a background task or
// TRACE's alarm, told by alarmText as the import tells it) from one the user typed.
var notTyped = regexp.MustCompile(`^\s*$|^\s*(<cross-session-message|<agent-message|<task-notification|\[\[bridge-)`)

// fireWindow is how long a fire can wait for its turn; seconds are what real transcripts show.
const fireWindow = 5 * time.Minute

// loopWakeup is the whole prompt Claude Code submits when a /loop wakes with nothing new.
var loopWakeup = regexp.MustCompile(`^\s*\[\d+ prior /loop wakeups? found nothing actionable; loop is healthy\.\]\s*$`)

// typedPrompt says the prompt is one the user typed in a session: not a subagent's, a hand-back, a task notice, the
// alarm or a scheduled turn (SPEC A11b, D6a).
func typedPrompt(in hookInput, host string) bool {
	return in.Event == "UserPromptSubmit" && in.AgentID == "" && in.SessionID != "" && !notTyped.MatchString(in.Prompt) &&
		!alarmText(in.Prompt) && !(host == "claude-code" && scheduledPrompt(in))
}

// userBack says the user is back when they type a prompt backAfter or more after their previous one in this session,
// so a question still unanswered is asked again, whole, now and not at the end of other turns (SPEC A11b, TRACE #121).
// The prompt being answered is not stored yet: the import runs at each Stop.
// A scheduled prompt (cron, /loop) is not the user either: Claude Code writes its row, turnOrigin "scheduled", before
// the hook runs.
func userBack(in hookInput, host string, store *lazyStore) string {
	if !typedPrompt(in, host) {
		return ""
	}
	if _, err := os.Stat(store.path); err != nil {
		return ""
	}
	d := store.open()
	if d == nil {
		return ""
	}
	var ts string
	if d.QueryRow(`select ts from event where session_id = ? and speaker = 'user' and kind in ('prompt', 'steering')
		order by ts desc, id desc limit 1`, in.SessionID).Scan(&ts) != nil {
		return ""
	}
	last, err := time.Parse(time.RFC3339, ts)
	gap := clockNow().Sub(last)
	if err != nil || gap < backAfter {
		return ""
	}
	return fmt.Sprintf("%s writes again, %s after their previous message here: if a question you asked is still unanswered "+
		"and this message is not about something else, ask it again now, whole, so it reads on its own.", userName(), sinceText(gap))
}

// scheduledPrompt says the prompt is a scheduled turn (SPEC A11b). When the hook runs, Claude Code has written the
// fire row (system, scheduled_task_fire, with the prompt's first 200 characters) but not yet the prompt's own row
// (scheduledFireId: the fire row's uuid). So the prompt is scheduled when a recent fire with no
// row yet holds its first 200 characters, or when the last user row is a recent scheduled one with its words and no
// reply yet (its row written already). Two
// crons firing back to back each keep their own fire, and a fire whose turn never came covers only a prompt with its
// very words, and only for fireWindow. A /loop wakeup notice is scheduled only while a recent fire waits.
func scheduledPrompt(in hookInput) bool {
	type fire struct {
		prompt string
		at     time.Time
	}
	fires := map[string]fire{}   // every fire in the tail, by uuid
	waiting := map[string]bool{} // fires with no row yet
	var row *fire                // the last user row, when it is a scheduled one with no reply yet: its whole words
	rowID := ""                  // and its promptId
	typed := false               // a typed row with the hook's prompt_id
	for _, l := range fileTail(in.Transcript) {
		var r struct {
			Type            string   `json:"type"`
			Subtype         string   `json:"subtype"`
			UUID            string   `json:"uuid"`
			Prompt          string   `json:"prompt"`
			Timestamp       string   `json:"timestamp"`
			ScheduledFireID string   `json:"scheduledFireId"`
			TurnOrigin      string   `json:"turnOrigin"`
			PromptID        string   `json:"promptId"`
			Message         *message `json:"message"`
		}
		if json.Unmarshal(l, &r) != nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, r.Timestamp) // unreadable: too old to count
		switch r.Type {
		case "system":
			if r.Subtype == "scheduled_task_fire" {
				fires[r.UUID], waiting[r.UUID] = fire{r.Prompt, at}, true
			}
		case "assistant":
			row = nil // that turn has begun: its row is not this prompt's
		case "user":
			row, rowID = nil, ""
			if r.TurnOrigin == "scheduled" && r.Message != nil {
				s, _ := asText(r.Message.Content)
				row, rowID = &fire{s, at}, r.PromptID
			}
			if r.ScheduledFireID != "" {
				delete(waiting, r.ScheduledFireID)
			} else if r.TurnOrigin == "human" {
				clear(waiting) // a fire's row comes before any later typed turn, so these never ran
				typed = typed || in.PromptID != "" && r.PromptID == in.PromptID
			}
		}
	}
	if typed { // this very prompt's row is on disk, and it is the user's
		return false
	}
	recent := func(at time.Time) bool { age := clockNow().Sub(at); return age >= -time.Minute && age <= fireWindow } // a clock stepped back a little
	// Its row may be written already: the same prompt id, whatever the clock; with no id from the hook, recent same words.
	if row != nil {
		if in.PromptID != "" {
			if in.PromptID == rowID {
				return true
			}
		} else if recent(row.at) && strings.TrimSpace(row.prompt) != "" && strings.TrimSpace(row.prompt) == strings.TrimSpace(in.Prompt) {
			return true
		}
	}
	// shortcut: the hook's input names no fire, so text is the only link; until the next typed turn, a prompt sharing
	// the first 200 characters with a fire whose turn never came loses the line. Link by id if the host ever passes one.
	// shortcut: a fire more than fileTail's 512 KiB back is missed (real transcripts show tens of KB between a fire and its row); read
	// further back if a turn ever writes that much before a queued fire's hook.
	// The fire row holds the prompt with each run of spaces and newlines made one space, cut to 200 characters; build the same and compare as is, a space at either end included.
	one := strings.Join(strings.Fields(in.Prompt), " ")
	if one != "" && strings.TrimLeftFunc(in.Prompt, unicode.IsSpace) != in.Prompt {
		one = " " + one
	}
	if one != "" && strings.TrimRightFunc(in.Prompt, unicode.IsSpace) != in.Prompt {
		one += " "
	}
	p := []rune(one)
	cut := string(p[:min(len(p), 200)])
	for id := range waiting {
		f := fires[id]
		if recent(f.at) && (strings.TrimSpace(f.prompt) != "" && f.prompt == cut ||
			strings.HasPrefix(f.prompt, "/loop ") && loopWakeup.MatchString(in.Prompt)) { // the notice only for a /loop's fire
			return true
		}
	}
	return false
}

// checksAfter is what the checks after a tool call found, when checks run in this folder (SPEC G6: the session's own
// folder, not a repository root above it).
func checksAfter(in hookInput, checks bool, store *lazyStore) string {
	if after := checksWhen(cfg.Checks, false); checks && in.Event == "PostToolUse" && anyCheckApplies(in, after) {
		return runChecks(store, in, after, runShell)
	}
	return ""
}

// dueCard is the rule card when enough new context has come in since it was last shown, else "". Subagents get no
// card: their payload names the parent's transcript, so its size would be the parent's.
func dueCard(in hookInput, role, host string, store *lazyStore) string {
	if cfg.Reinject == nil || in.AgentID != "" {
		return ""
	}
	ctx := contextTokens(in.Transcript, host)
	if ctx <= 0 {
		return ""
	}
	d := store.open()
	if d == nil {
		return ""
	}
	text, _ := sessionCard(d, in.Cwd, in.Transcript, role, host, reinjectBudget())
	out, _, err := reinjectionUntil(store.cutCtx(), d, in.SessionID, ctx, text, reinjectFactor(), time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, "trace: re-injection:", shown(err))
	}
	return out
}

// lazyStore opens the store the first time it is needed, so a tool call that needs nothing opens nothing; nil when
// it cannot be opened (the hook then runs without it).
type lazyStore struct {
	path   string
	db     *sql.DB
	failed bool // tried once: the hook's other parts go without, not each with a second of its own (SPEC A11a)
	busy   bool // it failed because another process held the lock: check runs may open it again (C3)
	ctx    context.Context // ends when a prompt's time runs out: a part cut then makes no mark it has not started (A11a)
	soon   time.Time       // a prompt's parts are near their end: the tasks part completes no further reminder (A11a)
	room   int             // the bytes a prompt's reminders may take, after its time (A11a); 0: no limit
}

// cutCtx is the context a prompt part's marks are written under; a tool call's never ends.
func (s *lazyStore) cutCtx() context.Context {
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

// storeOf is a lazyStore over an open store, or over none for nil.
func storeOf(db *sql.DB) *lazyStore { return &lazyStore{db: db, failed: db == nil} }

// reopen opens again a store that was busy, while stop has not passed (an attempt started before it may wait up to
// two seconds past it, still within the host's 60 s); nil when it cannot.
func (s *lazyStore) reopen(stop time.Time) *sql.DB {
	for s.db == nil && s.busy && time.Now().Before(stop) {
		d, err := openHookDB(s.path)
		if err == nil {
			s.db, s.failed, s.busy = d, false, false
			break
		}
		s.busy = isBusy(err)
		time.Sleep(50 * time.Millisecond)
	}
	return s.db
}

func (s *lazyStore) open() *sql.DB {
	if s.db == nil && !s.failed {
		start := time.Now()
		d, err := openHookDB(s.path)
		addStep("open", start) // SPEC Y2e; inside the step that first needed the store
		if err != nil {
			s.failed, s.busy = true, isBusy(err)
			fmt.Fprintln(os.Stderr, "trace: running without the store:", err)
			return nil
		}
		s.db = d
	}
	return s.db
}

func (s *lazyStore) close() {
	if s.db != nil {
		s.db.Close()
	}
}
