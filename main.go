// TRACE, Transcript Recall And Continuity Engine: a coding agent's own memory. A memory trace is neuroscience's
// name for the physical mark a memory leaves, the engram. Every Claude Code session in scope is copied verbatim
// into one SQLite file, by code, with no model in the loop; hooks show the next session where the last one stopped.
// Settings live in <home>/config.json (config.go).
//
// Usage:
//
//	trace install -host claude-code   add hooks that run this home to Claude Code's user settings, then import
//	                                  (uninstall removes them; -migrate takes over hooks that name no home;
//	                                  -folder <dir>: that folder's .claude/settings.local.json instead, and its scope;
//	                                  -user <name>: the name the agents call you, asked when none is saved;
//	                                  -extras cap,nudge,guards,skills,reads|none: the optional parts, asked when not answered;
//	                                  -backup-to <folder>|<host:path>|none: where the daily copy goes, asked when not answered)
//	trace install -host codex   a Codex-only memory for the current folder: config.json and an AGENTS.md line
//	-home <folder>          on any command: the TRACE home to use (default $TRACE_HOME, else ~/.trace)
//	trace backup [-check]   copy the memory to config.json's backup_to now (the hooks do it daily); -check checks the newest
//	trace restore -from <dest>/<host>   rebuild an empty home from a daily copy
//	trace import            read new bytes of every transcript in scope; safe to run any time
//	trace hook              for host hooks: starts a detached import and returns at once, exit 0 (a Stop that holds the
//	                        turn for a task not told exits 2)
//	trace resume            where the last session in this folder stopped, for agents without hooks (-host codex)
//	trace search [-n 10] [-who user|assistant|subagent] [-all] [-since 2026-11-01 [11:30] | 3h] [-until ...] [-zone UTC-3] <words>
//	                        (no words with -since or -until: what was said in that window, oldest first)
//	trace show [-n 3] [-all] <session>#<seq>   a search hit with what was said around it
//	                        flags always go before the words; a flag after them is refused (SPEC E6)
//	trace rules             the rule card a session in this folder gets (re-injection, opt-in)
//	trace stats
//	trace task add -text "<what>" [-at "YYYY-MM-DD HH:MM" [-zone UTC-3]] [-self] | done <id> | drop <id> | told <id> <marker> | list   the user's tasks
//	trace lesson add -text "<lesson>" -evidence "<words of a tool result>" [-machine] [-about <regexp>] | drop <id> | list [-all]   what agents learned by testing
//	trace alarm [-stop]     fires tasks at their time; started by the start hook and task add -at (-stop: stop it)
//	trace keep <folder>     recall the sessions of a project inside the system temp folder (config.json "keep")
//	trace check-ignore -v <folder>   whether sessions there are kept out of recall, and why
//	trace statusline        for Claude Code's status line: the model requests since the last typed message, after a
//	                        red badge when this session's memory is failing (SPEC Y3)
//	trace tools refresh | apply [<tool>...] | restore [<tool>...]   tools left out of the request (SPEC W9)
//	trace version          the installed version (also -version, --version)
//	trace help             this list of commands (also -h, -help, --help); trace task help: the guide to the board
package main

import (
	"cmp"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// usage is the list of commands: on stderr with exit 2 for a bare trace, on stdout for trace help (SPEC E7).
const usage = "usage: trace install -host claude-code|codex | uninstall -host ... | import | restore [-from <dest>/<host>] | backup [-check] | hook | resume | search <words> | show <session>#<seq> | rules | stats | doctor | task add|done|drop|told|list|help (task help: the guide to the board) | rule add|drop|list | lesson add|drop|list | alarm [-stop] | keep <folder> | check-ignore -v <folder> | statusline | tools refresh|apply|restore | version | help"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	cmd := os.Args[1]
	if isVersionArg(cmd) { // before the home and config.json, so it answers even when they are broken (SPEC E3)
		fmt.Println(versionString(version, buildInfo()))
		return
	}
	if cmd == "help" || cmd == "-h" || cmd == "-help" || cmd == "--help" { // as E3: no home, no config.json (SPEC E7)
		fmt.Println(usage)
		return
	}
	o, err := parseArgs(cmd, os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "trace:", err)
		if o.cmd == "hook" && cmd != "hook" {
			return // "trace -home X hook" is refused, but exit 0: Claude Code reads exit 2 as "block"
		}
		if cmd == "hook" {
			beatError(o.home, readHookInput(os.Stdin), err, time.Now()) // a broken config.json is seen too (SPEC Y1)
			return                                                      // fail open: a hook must never block the host's turn; Claude Code reads exit 2 as "block"
		}
		os.Exit(exitCode(err))
	}
	if cmd == "hook" {
		runHook(o)
		return
	}
	run, ok := commands[cmd]
	if !ok {
		fail(fmt.Errorf("unknown command %q", cmd))
	}
	if err := run(o); err != nil {
		fail(err)
	}
}

// opts are one command's settings: its flags, with what config.json and the defaults fill in for the flags not given.
type opts struct {
	cmd, home, dbPath, projects, history, codexDir, host, notID, archive, scope, trigger, who, since, until, mode string
	text, at, zone, level, under, kind, points, quote, replaces, about, evidence, folder, user, extras            string
	backupTo, from, every, session                                                                                string
	n                                                                                                             int
	all, migrate, stop, final, self, decision, machine, allProjects, verbose, check, adopt, ready, oneline        bool
	waits, then                                                                                                   listFlag // waits: -after and -needs, "after:"/"needs:" + value, in the order given (SPEC T5)
	given                                                                                                         map[string]bool
	args                                                                                                          []string
	otherStore                                                                                                    bool // -db names a store other than the home's (SPEC I8b)
}

// usageError is a command line trace cannot run: it ends with exit 2, every other error with 1 (exitCode); a hook
// ends with 0 whatever it is.
type usageError struct{ error }

func exitCode(err error) int {
	if errors.As(err, new(usageError)) {
		return 2
	}
	return 1
}

// subcommands are the commands whose first word, a subcommand, comes before their flags.
var subcommands = map[string]bool{"task": true, "rule": true, "lesson": true, "tools": true}

// parseArgs reads the flags, then config.json from the home they name, then fills the defaults.
func parseArgs(cmd string, args []string) (opts, error) {
	o := opts{cmd: cmd}
	// A hook must never exit 2 on a bad flag: Claude Code reads exit 2 as "block".
	onErr := flag.ExitOnError
	if cmd == "hook" {
		onErr = flag.ContinueOnError
	}
	given, n := args, 0
	if subcommands[cmd] {
		n = min(1, len(args)) // flag parsing stops at the first word, so the subcommand comes off first
	}
	sub := args[:n:n] // capped, so appending to it never writes over args
	args = args[n:]
	fs := o.flagSet(onErr)
	if real, err := flagBeforeCommand(fs, cmd, given); err != nil { // before any home is read (SPEC E6)
		o.cmd = real
		return o, usageError{err}
	}
	if strings.HasPrefix(cmd, "-") { // a first word that names no flag: before its words' flags are judged (SPEC E6)
		return o, fmt.Errorf("unknown command %q", cmd)
	}
	if err := fs.Parse(args); err != nil {
		return o, usageError{err} // only a hook gets here (ContinueOnError)
	}
	if f := flagAfterWords(fs); f != "" { // before any home is read (SPEC E6)
		msg := fmt.Sprintf("-%s comes after the words; put flags before them (for task, rule and lesson, right after the subcommand); nothing done", f)
		if line := inOrder(fs, cmd, given); line != "" {
			msg += "; in that order it is: " + line
		}
		return o, usageError{errors.New(msg)}
	}
	o.args = append(sub, fs.Args()...)
	o.given = map[string]bool{}
	fs.Visit(func(f *flag.Flag) { o.given[f.Name] = true })
	if err := o.resolveHome(); err != nil {
		return o, usageError{err}
	}
	var err error
	if cfg, err = loadConfig(o.home); err != nil {
		return o, fmt.Errorf("config.json is not valid JSON, nothing done: %w", err)
	}
	o.defaults()
	if err := o.checkHost(); err != nil {
		return o, err
	}
	cfg.Scope = scopeList(o.scope) // the hook's scope gate and the import read the same scope
	compileConfig()
	return o, nil
}

// flagSet is every flag trace takes, bound to o. Install reads a hook entry's -home with it too (hookHome), so the
// two never disagree on what a hook command means. Flags are parsed before config.json is read, because -home says
// which config to read; the defaults that come from the config are filled in afterwards for the flags not given.
func (o *opts) flagSet(onErr flag.ErrorHandling) *flag.FlagSet {
	fs := flag.NewFlagSet(o.cmd, onErr)
	fs.StringVar(&o.home, "home", "", "TRACE home: config.json and, unless config moves it, the data (default $TRACE_HOME, else ~/.trace)")
	fs.StringVar(&o.dbPath, "db", "", "database file (default <data>/trace.db)")
	fs.StringVar(&o.projects, "projects", "", "Claude Code transcripts folder (empty: none; default $CLAUDE_CONFIG_DIR/projects, else ~/.claude/projects, unless config says claude: false)")
	fs.StringVar(&o.history, "history", "", "Claude Code prompt log (empty: none; default $CLAUDE_CONFIG_DIR/history.jsonl, else ~/.claude/history.jsonl, unless config says claude: false)")
	fs.StringVar(&o.codexDir, "codex", codexHome(), "Codex home, for its session rollouts (empty: no Codex)")
	fs.StringVar(&o.host, "host", "", "install, uninstall (required), hook (default claude-code), resume (default codex): claude-code or codex")
	fs.StringVar(&o.folder, "folder", "", "install, uninstall -host claude-code: that folder's .claude/settings.local.json instead of the user settings (SPEC H1)")
	fs.StringVar(&o.notID, "not", "", "resume: a session id to leave out (default: the session written to in the last two minutes)")
	fs.StringVar(&o.session, "session", "", "resume: where this session stopped, by its id or the start of it (a shared folder lists them, SPEC G4a)")
	fs.StringVar(&o.archive, "archive", "", "raw copies folder (empty: no copy; default <data>/raw; a -db of another store: none, and import, backup and restore ask for it)")
	fs.StringVar(&o.scope, "scope", "", "folders in scope, comma-separated (empty: all; default from config)")
	fs.StringVar(&o.trigger, "trigger", "manual", "what started this import (hook name)")
	fs.IntVar(&o.n, "n", 10, "hits")
	fs.StringVar(&o.who, "who", "", "only this speaker")
	fs.BoolVar(&o.all, "all", false, "also search thinking, tool results, summaries, injected text and excluded sessions")
	fs.BoolVar(&o.oneline, "oneline", false, "search: one line per hit, without its exchange (SPEC Q6)")
	fs.StringVar(&o.since, "since", "", "search: only what was said from this day (YYYY-MM-DD), minute (YYYY-MM-DD HH:MM, in -zone), RFC 3339 time or span back (90m, 3h, 2d)")
	fs.StringVar(&o.until, "until", "", "search: only what was said up to the end of this day, minute, time or span back, as -since")
	fs.StringVar(&o.mode, "mode", "", "install -host codex (required): agents (a block in AGENTS.md) or hooks (Codex hooks in CODEX_HOME/hooks.json)")
	fs.StringVar(&o.text, "text", "", "task add: what the task is; lesson add: what the agent learned by testing (SPEC L1); rule add: what a short answer decided, the agent's reading (D1b); rule list: only the records holding every word (D3)")
	fs.StringVar(&o.evidence, "evidence", "", "lesson add: at least 3 words of the tool result in this session that showed it (SPEC L1)")
	fs.BoolVar(&o.machine, "machine", false, "lesson add: a lesson for every session of this store, not only this folder (SPEC L1)")
	fs.StringVar(&o.at, "at", "", "task add: when, as YYYY-MM-DD HH:MM in -zone (default the computer's zone) or RFC 3339")
	fs.StringVar(&o.zone, "zone", "", "task add -at, search -since/-until: the zone they are in, as an offset (UTC-3) or a zone name (America/Los_Angeles); default the computer's")
	fs.BoolVar(&o.stop, "stop", false, "alarm: stop the running alarm and wait for it to exit")
	fs.Var(waitFlag{&o.waits, "after:"}, "after", "task add: a task this one waits on (repeatable)")
	fs.Var(waitFlag{&o.waits, "needs:"}, "needs", "task add: something else this one waits on, in words (repeatable)")
	fs.Var(&o.then, "then", "task add: a criterion of done, Given / When / Then in words (repeatable)")
	fs.StringVar(&o.level, "level", "", "task add: epic, story, task (default) or subtask (SPEC T10)")
	fs.StringVar(&o.under, "under", "", "task add: the open task one level up this one goes under (SPEC T11)")
	fs.StringVar(&o.kind, "kind", "", "task add: a story's kind: story (default), bug, chore, spike or impediment (SPEC T14)")
	fs.StringVar(&o.points, "points", "", "task add: a story's points: 1, 2, 3, 5, 8 or 13 (SPEC T15)")
	fs.StringVar(&o.every, "every", "", "task add -at: repeat it: day, week, <n>d or <n>h; task done adds the next one (SPEC T32)")
	fs.BoolVar(&o.final, "final", false, "task done: a repeating task's work is over: close it as done and add no next one (SPEC T32)")
	fs.BoolVar(&o.ready, "ready", false, "task list: only the tasks that wait on nothing (SPEC T3b)")
	fs.BoolVar(&o.self, "self", false, "task add: the agent adds it on its own; no message of the user asked for it")
	fs.StringVar(&o.quote, "quote", "", "rule add: the user's words that set the rule, at least 3 or the whole message, as he typed them (SPEC D1)")
	fs.BoolVar(&o.decision, "decision", false, "rule add: a decision about the work, not a rule of how to work (SPEC D1)")
	fs.StringVar(&o.replaces, "replaces", "", "rule add, lesson add: the record this one replaces (SPEC D2, L2)")
	fs.StringVar(&o.about, "about", "", "rule add, lesson add: a regexp of the files or commands the record is about; it comes back before such a tool call (SPEC D11, L5)")
	fs.StringVar(&o.user, "user", "", "install: the name the agents call the person, saved as config.json's \"user\"; asked at the terminal when config.json has none (SPEC U1, U4)")
	fs.BoolVar(&o.allProjects, "all-projects", false, "install -host claude-code: with no -folder and no scope, keep every conversation on this machine without asking (SPEC U5)")
	fs.StringVar(&o.extras, "extras", "", "install -host claude-code: the optional parts, comma-separated: "+extraWords()+", or none; replaces the saved answers, and a part left out is turned off (SPEC W5)")
	fs.StringVar(&o.backupTo, "backup-to", "", "install: where the daily copy of the memory goes, a folder or host:path (ssh), or none; asked when not answered (SPEC V6)")
	fs.BoolVar(&o.check, "check", false, "backup: check the newest copy instead of making one (SPEC V5)")
	fs.BoolVar(&o.adopt, "adopt", false, "backup: take the copies backup.json records as sent to the current destination, without sending them again (SPEC V3)")
	fs.StringVar(&o.from, "from", "", "restore: rebuild this home from a daily copy, <dest>/<host> (SPEC R2)")
	fs.BoolVar(&o.migrate, "migrate", false, "install, uninstall: take over TRACE hooks that name no home (installed before -home existed)")
	fs.BoolVar(&o.verbose, "v", false, "check-ignore: say why (git's form; the answer always says why, SPEC I20)")
	fs.String("repo", "", "ignored: kept so hooks written for an older TRACE still run (SPEC G5)")
	return fs
}

// resolveHome is the -home flag, else the default home, always absolute: the home is written into hooks and
// AGENTS.md, which run from other folders.
func (o *opts) resolveHome() error {
	if !o.given["home"] {
		o.home = traceHome()
	}
	h, err := filepath.Abs(o.home)
	if o.home == "" || err != nil {
		return fmt.Errorf("-home needs a folder")
	}
	o.home, activeHome = h, h
	return nil
}

// defaults fills each flag not given from config.json and the home.
func (o *opts) defaults() {
	data := dataDir(o.home, cfg)
	def := func(name string, p *string, v string) {
		if !o.given[name] {
			*p = v
		}
	}
	def("db", &o.dbPath, filepath.Join(data, "trace.db"))
	if claudeOn(cfg) {
		def("projects", &o.projects, under(claudeDir(), "projects"))
		def("history", &o.history, under(claudeDir(), "history.jsonl"))
	}
	def("archive", &o.archive, filepath.Join(data, "raw"))
	o.otherStore = o.given["db"] && !samePath(o.dbPath, filepath.Join(data, "trace.db"))
	if o.rawUnchosen() {
		o.archive = "" // the home's raw folder is never written for another store (SPEC I8b, task 267)
	}
	def("scope", &o.scope, string(cfg.Scope))
	switch o.cmd {
	case "hook":
		def("host", &o.host, "claude-code") // the hooks installed before -host existed are Claude Code's
	case "resume":
		def("host", &o.host, map[bool]string{true: "claude-code", false: "codex"}[claudeOn(cfg)]) // SPEC S3
	}
}

// claudeOn says whether a config imports Claude Code's sessions: unless it says claude: false.
func claudeOn(c config) bool {
	return c.Claude == nil || *c.Claude
}

func (o *opts) checkHost() error {
	if o.given["host"] && o.host != "claude-code" && o.host != "codex" {
		return fmt.Errorf("unknown -host %q: claude-code or codex", o.host)
	}
	return nil
}

// samePath says whether the path given spells home, / or \ and . aside. Letter case counts (a Windows folder may be
// case-sensitive, Codex review ee7e576bd0f43862), a .. never matches (after a link it names another folder than the
// one it cleans to, review daea4015e66cde37) and links are not followed: the home's store spelled so counts as another
// store, which asks for -archive and writes no raw copies (SPEC I8b).
func samePath(given, home string) bool {
	if slices.Contains(strings.FieldsFunc(given, func(r rune) bool { return r == '/' || r == filepath.Separator }), "..") {
		return false
	}
	a, errA := filepath.Abs(given)
	b, errB := filepath.Abs(home)
	return errA == nil && errB == nil && a == b
}

// rawUnchosen says whether this run works on another store with no -archive given: it then imports nothing on its own
// and refuses import, backup and restore, so no raw folder is ever guessed for it (SPEC I8b, task 267).
func (o opts) rawUnchosen() bool { return o.otherStore && !o.given["archive"] }

// open opens this run's store with own (openDB, openReadOnly); another store with no -archive is opened read-only as it
// is, so search, show, resume, task and rule change not a byte of it and a write is refused by SQLite (task 277).
func (o opts) open(own func(string) (*sql.DB, error)) (*sql.DB, error) {
	if o.rawUnchosen() {
		return openOtherStore(o.dbPath)
	}
	return own(o.dbPath)
}

// needArchive refuses a command that would write or send raw copies of another store when -archive was not given.
func (o opts) needArchive() error {
	if !o.rawUnchosen() {
		return nil
	}
	none := `, or -archive "" for none`
	if o.cmd == "restore" {
		none = ""
	}
	return fmt.Errorf("%s is not this home's store: give -archive <folder> for its raw copies%s; nothing done (SPEC I8b)", o.dbPath, none)
}

// importFn runs the import these settings name, with trigger as its reason; nothing for another store with no
// -archive, whose search, show, task, rule and resume read what is stored (SPEC I8b).
func (o opts) importFn(trigger string) func(*sql.DB) error {
	if o.rawUnchosen() {
		return nil // importLocked then opens nothing: no lock file, no migration (task 277)
	}
	return func(db *sql.DB) error {
		return runImport(db, o.projects, o.history, o.codexDir, o.archive, o.scope, trigger)
	}
}

// commands are every command but hook, which fails open and is run apart.
var commands = map[string]func(opts) error{
	"install":      cmdInstall,
	"uninstall":    cmdInstall,
	"resume":       cmdResume,
	"import":       cmdImport,
	"restore":      cmdRestore,
	"backup":       cmdBackup,
	"search":       cmdSearch,
	"show":         cmdShow,
	"stats":        cmdStats,
	"doctor":       cmdDoctor,
	"rules":        cmdRules,
	"task":         cmdTask,
	"rule":         cmdRecords,
	"lesson":       cmdRecords,
	"alarm":        cmdAlarm,
	"keep":         cmdKeep,
	"check-ignore": cmdCheckIgnore,
	"tools":        cmdTools,
	"statusline":   func(o opts) error { return statusline(os.Stdin, os.Stdout, o.projects) },
}

// runHook answers a host hook. Fail open: a hook error must never block or fail the host's turn.
// The heartbeat is written before the hook runs, so the import it starts sees the request, and after, where its error
// is visible (SPEC Y1).
// hookOtherStore is runHook's o.otherStore for sessionStart: stopped tasks are not brought up from another store.
var hookOtherStore bool

func runHook(o opts) {
	hookOtherStore = o.otherStore
	defer func() { hookOtherStore = false }()
	// another store with no -archive: the hook opens nothing and writes no heartbeat or timing line (SPEC I8b, task 280)
	if err := o.needArchive(); err != nil {
		fmt.Fprintln(os.Stderr, "trace hook:", err)
		return
	}
	var in hookInput
	out := stdoutTee{w: os.Stdout} // what reached stdout, for a run that panics after printing (advise trace-196)
	start := time.Now()
	hookStart = start // a prompt's budget counts from here (SPEC A11a)
	defer func() { hookStart = time.Time{} }()
	cutAt("") // one process answers one hook; tests run several in one
	failOpen(func() {
		run := func(db *sql.DB, trigger string) error { return o.importFn(trigger)(db) }
		if o.otherStore { // another store is never backed up, -archive or not: no wake, no lock touched (task 278)
			was := hookBackup
			hookBackup = func(hookInput, string, []string) {}
			defer func() { hookBackup = was }()
		}
		in = readHookInput(os.Stdin)
		beat, wrote := beatBefore(o.home, in, o.host, o.projects, time.Now())
		err := hook(in, os.Args[2:], o.dbPath, o.host, o.projects, run, &out)
		printed := out.printed.String()
		werr := out.err
		if werr != nil {
			unraise() // all or part of it did not leave: the stopped tasks come up again rather than be lost (SPEC T34a)
		}
		row := func() { timed("out_row", func() string { logHookOut(o.dbPath, in, printed); return "" }) }
		if in.Event != "UserPromptSubmit" {
			row()
		} else if !wasCut() { // the host drops what was printed if the run passes its 10 s (SPEC A11a)
			waitAtMost(time.Until(start.Add(hookBudget)), row)
		}
		h := holdTurn{}
		held := errors.As(err, &h)
		if held {
			err = nil // A8's hold is no error
		}
		if werr != nil { // the agent got part of its output or none: not a healthy run (review 4d158df5930516f3)
			err = errors.Join(err, fmt.Errorf("writing the output: %w", werr))
		}
		health := func() {
			beatAfter(o.home, in, o.host, o.projects, beat, wrote, err, time.Now())
			logHookTime(o.home, in, o.host, o.projects, start, printed, err != nil) // SPEC Y2e: what reached the agent
		}
		if in.Event == "UserPromptSubmit" { // a disk that stalls here must not make the host drop the prompt's output (A11a)
			waitAtMost(healthWait(start), health)
		} else {
			health()
		}
		if held {
			fmt.Fprintln(os.Stderr, h.reason)
			os.Exit(2) // the one exit 2 a hook gives: a Claude Code Stop that keeps the turn going (SPEC A8)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "trace hook:", shown(err))
		}
	}, func(err error) {
		health := func() {
			defer logHookTime(o.home, in, o.host, o.projects, start, out.printed.String(), true) // even if the heartbeat panics (SPEC Y2e)
			beatFailed(o.home, in, o.host, o.projects, err, time.Now())
		}
		if in.Event == "UserPromptSubmit" { // bounded as after a run that ended (A11a; advise trace-271w)
			waitAtMost(healthWait(start), health)
		} else {
			health()
		}
	})
}

// stdoutTee is a hook's output: written to w as the hook writes it, so a prompt's output has left before it gives back
// what a reminder not shown marked (SPEC A11a), and kept as printed, with the first write error; a short write is one.
type stdoutTee struct {
	w       io.Writer
	printed strings.Builder
	err     error
}

func (t *stdoutTee) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	t.printed.Write(p[:n])
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	if t.err == nil {
		t.err = err
	}
	return n, err
}

// healthFloor is the least a prompt's heartbeat and timing line get, even when the run used all its 8 s: they say what
// happened, a cut included, so a healthy disk gets the time to write them. A wait, not a promise they are written: a
// panic in the normal path's writes waits once more in failOpen, about 9 s at worst, under the host's 10 s (Codex
// review ece0de63766f2d50, advise trace-271y).
const healthFloor = 500 * time.Millisecond

// healthWait is how long a prompt's run waits for its heartbeat and timing line: what is left of hookBudget, and at
// least healthFloor.
func healthWait(start time.Time) time.Duration { return max(time.Until(start.Add(hookBudget)), healthFloor) }

// waitAtMost runs f and waits for it d at most; past d it leaves f running, which only a process about to end may do.
// A panic in f is raised again here, where failOpen catches it (SPEC Y1).
func waitAtMost(d time.Duration, f func()) {
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		f()
	}()
	select {
	case p := <-done:
		if p != nil {
			panic(p)
		}
	case <-time.After(d):
	}
}

// logHookOut records how many characters a hook call wrote to the agent (SPEC K2); a call that wrote nothing logs
// nothing, and a store that cannot be opened loses the row, never the output.
func logHookOut(dbPath string, in hookInput, out string) {
	if out == "" || in.SessionID == "" {
		return
	}
	db, err := openHookDB(dbPath) // the host waits for this process: a busy store loses the row, not 10 s (SPEC A11a)
	if err != nil {
		return
	}
	defer db.Close()
	event := in.Event
	if in.Source != "" {
		event += ":" + in.Source
	}
	db.Exec(`insert into hook_out(ts, session_id, event, chars) values (?, ?, ?, ?)`,
		time.Now().UTC().Format(storedTS), in.SessionID, event, len([]rune(out)))
}

// failOpen runs f and turns a panic into a line on stderr, then passes it to onPanic, itself guarded (SPEC Y1). A panic
// exits 2, which both hosts read as "block" on UserPromptSubmit, PostToolUse and Stop; recovered, the hook returns to
// main and exits 0.
func failOpen(f func(), onPanic func(error)) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintln(os.Stderr, "trace hook: internal error:", r)
			failOpen(func() { onPanic(fmt.Errorf("internal error: %v", r)) }, func(error) {})
		}
	}()
	f()
}

// cmdInstall installs or uninstalls the integration for -host, then imports once. Nothing is written until the host
// is known: without -host, install used to mean Claude Code.
func cmdInstall(o opts) error {
	if !o.given["host"] {
		return fmt.Errorf("%s needs -host claude-code or -host codex; nothing done", o.cmd)
	}
	if o.cmd == "uninstall" {
		fmt.Print(backupStays()) // SPEC V6
	}
	if o.host == "codex" {
		if o.folder != "" {
			return fmt.Errorf("-folder is for -host claude-code; Codex installs for the folder it runs in, so run %s from the project folder; nothing done", o.cmd)
		}
		return o.installCodex()
	}
	return o.installClaude()
}

// exeFor is this binary's path when the integration runs it (need), else "".
func exeFor(need bool) (string, error) {
	if !need {
		return "", nil
	}
	return selfPath()
}

func (o opts) installClaude() error {
	exe, err := exeFor(o.cmd == "install")
	if err != nil {
		return err
	}
	if o.folder != "" {
		o.folder = filepath.Clean(o.folder) // with a trailing separator the project would be outside its own scope (SPEC U6)
	}
	// a settings file past an unreachable "..": nothing read, written or removed there, the skill beside it included
	// (review 881f40f76e87c9c2)
	if err := reachable(settingsFor(o.folder)); err != nil {
		return err
	}
	if o.cmd != "install" {
		path := settingsFor(o.folder)
		if err := install(path, "", o.home, nil, o.migrate, os.Stdout); err != nil { // no name, no folder check (SPEC U10)
			return err
		}
		skillErr := removeSkill(skillPath(path), os.Stdout) // SPEC Q7: a failure here still forgets the hooks removed
		return errors.Join(skillErr, forgetAdded(o.home, path))
	}
	if !claudeOn(cfg) {
		fmt.Println("note: this home's config.json says claude: false, so Claude Code will see this memory but its own sessions are not imported")
	}
	in, err := o.checkClaude(exe)
	if err != nil {
		return err
	}
	return in.write()
}

func (o opts) installCodex() error {
	cwd, _ := os.Getwd()
	if o.cmd == "uninstall" {
		return uninstallCodex(o.home, cwd, o.codexDir, o.migrate, os.Stdout)
	}
	exe, err := exeFor(o.mode == "hooks")
	if err != nil {
		return err
	}
	user, err := o.name() // before any check that writes (SPEC U11)
	if err != nil {
		return err
	}
	to, save, err := o.backupAnswer(cfg) // SPEC V6
	if err != nil {
		return err
	}
	if err := installCodex(o.home, cwd, o.codexDir, o.mode, exe, user, o.migrate, os.Stdout); err != nil {
		return err
	}
	if err := saveBackupTo(o.home, to, save); err != nil {
		return err
	}
	// The scope config.json holds now: the one installCodex just wrote, or the one already there (SPEC I2).
	c, err := loadConfig(o.home)
	if err != nil {
		return err
	}
	where := map[string]string{"agents": "open your Codex sessions in " + cwd + ": its AGENTS.md asks them to run trace resume",
		"hooks": "the hooks run in every Codex session once you trust them, and this memory keeps those that run in " + string(c.Scope)}[o.mode]
	startHint(os.Stdout, cfg.User, user, where)
	return o.firstImport("", "", string(c.Scope))
}

// firstImport is the import an install ends with; when it fails the integration stays installed.
func (o opts) firstImport(projects, history, scope string) error {
	if o.rawUnchosen() {
		return nil // another store imports only with -archive (SPEC I8b)
	}
	fmt.Println("first import...")
	err := askedImport(o.dbPath, time.Minute, "install", func(db *sql.DB) error {
		return runImport(db, projects, history, o.codexDir, o.archive, scope, "install")
	})
	if err != nil {
		return fmt.Errorf("the integration is installed, but the first import failed; run `trace import -home %s` again to retry:\n%w", o.home, err)
	}
	return nil
}

// cmdResume prints where the last session in this folder stopped. AGENTS.md mode: the agent runs this itself when a
// session starts, instead of a hook.
func cmdResume(o opts) error {
	if err := importOnce(o.dbPath, 5*time.Second, o.importFn("resume")); err != nil {
		fmt.Fprintln(os.Stderr, "trace: import failed, showing what is stored:", shown(err))
	}
	cwd, _ := os.Getwd()
	role := roleFor(cwd, projectRole(cwd))
	db, err := o.open(openReadOnly)
	if err != nil {
		return err
	}
	defer db.Close()
	if o.given["session"] { // the session named, never a guess, even when the value came out empty (SPEC G4a)
		id, err := sessionIn(db, o.host, cwd, o.session)
		if err != nil {
			return err
		}
		// its own role and folder pick the rules, not the folder the command ran in
		db.QueryRow("select role, coalesce(cwd, ?) from session where id = ?", cwd, id).Scan(&role, &cwd)
		var buf strings.Builder
		if err := resumeBlock(db, id, "resume", role, o.host, cwd, &buf); err != nil {
			return err
		}
		fmt.Print(buf.String())
		return nil
	}
	skip := o.notID
	if skip == "" && !sharedFolder(cwd) { // shared: a guess could hide the session just closed, the one wanted
		skip = liveSession(db, o.host, role, cwd)
	}
	var buf strings.Builder
	if err := resumeBlock(db, skip, "startup", role, o.host, cwd, &buf); err != nil {
		return err
	}
	if buf.Len() == 0 {
		fmt.Printf("No earlier %s session in this folder.\n", hostName(o.host))
		explainEmptyResume(db, o, role, skip, cwd)
	}
	fmt.Print(buf.String() + keepHint(cwd)) // apart from the block, which reads as "no earlier session" when empty
	return nil
}

// explainEmptyResume says why resume showed nothing: S1 left out the one session that has something to show (SPEC
// S4), or the stored sessions are kept out of recall because they ran in a temporary folder (S6, I4).
func explainEmptyResume(db *sql.DB, o opts, role, skip, cwd string) {
	if skip != "" && o.notID == "" {
		var again strings.Builder
		if resumeBlock(db, "x", "startup", role, o.host, cwd, &again) == nil && again.Len() > 0 {
			fmt.Printf("The newest one, %s, wrote in the last two minutes, so it was taken as the session asking; run it again with `-not x` to see it.\n", skip)
			return
		}
	}
	var kept int
	db.QueryRow("select count(*) from session where host = ? and role = ? and excluded is not null", o.host, role).Scan(&kept)
	if kept > 0 {
		fmt.Printf("%d sessions here are stored but kept out of this block: %s; `trace search -all <words>` finds what is in these.\n", kept, keptOutWhy(cwd))
	}
}

// keptOutWhy is why S6's sessions are kept out: this folder's temp root and the way out when it is excluded itself;
// else only that they ran inside the system temp folder (other folders of the role, or rows with no folder).
func keptOutWhy(cwd string) string {
	if root := tempRootOf(cwd); root != "" {
		return fmt.Sprintf("they ran inside the system temp folder %s, which other sessions do not recall. If this folder is a project, run %s", root, keepCmd(cwd))
	}
	return "they ran inside the system temp folder, which other sessions do not recall"
}

// cmdImport waits for a running import: the hook that fired last must still read the newest bytes.
func cmdImport(o opts) error {
	if err := o.needArchive(); err != nil {
		return err
	}
	run := o.importFn(o.trigger)
	return askedImport(o.dbPath, time.Minute, o.trigger, func(db *sql.DB) error {
		err := run(db)
		until := time.Now().Add(mendFor(o.trigger))
		stop := func() bool { return time.Now().After(until) }
		return errors.Join(err, mendEvents(db, 2000, stop), buildPieces(db, 2000, stop)) // tasks 207, 246
	})
}

// cmdRestore reads the raw copies back into the store: for a lost or broken trace.db, or a transcript the host
// deleted. The archive is the source here, so nothing is archived again; events already stored are skipped (uuid).
func cmdRestore(o opts) error {
	if err := o.needArchive(); err != nil {
		return err
	}
	if o.given["from"] {
		return restoreFrom(o) // SPEC R2
	}
	if st, err := os.Stat(o.archive); err != nil || !st.IsDir() {
		return fmt.Errorf("restore needs the raw copies folder; %s is not one (set -archive)", o.archive)
	}
	// one folder for both the transcripts and the prompt log, as the kernel names it: joined by name before runImport
	// resolves the root, the prompt log could come from another archive (review 322d34eb8b10ba64, task 263)
	archive, err := kernelRoot(cleanPath(o.archive))
	if err != nil || archive == "" {
		return fmt.Errorf("restore needs the raw copies folder; %s is not one (set -archive): %v", o.archive, err)
	}
	return askedImport(o.dbPath, time.Minute, "restore", func(db *sql.DB) error {
		// the prompt log's copy is where the archive puts ~/.claude/history.jsonl; those of logs by other names,
		// beside it in prompt-logs/, are found from it (importClaude, task 264)
		return runImport(db, archive, filepath.Join(archive, ".claude", "history.jsonl.gz"), "", "", o.scope, "restore")
	})
}

// cmdSearch reads what is new first, so the live session is searchable without a per-turn hook (cass).
func cmdSearch(o opts) error {
	if err := importNow(o.dbPath, o.importFn("search")); err != nil {
		fmt.Fprintln(os.Stderr, "trace: import before search failed, searching what is stored:", shown(err))
	}
	db, err := o.open(openReadOnly)
	if err != nil {
		return err
	}
	defer db.Close()
	since, until, err := searchWindow(o, time.Now())
	if err != nil {
		return err
	}
	return search(db, strings.Join(o.args, " "), o.n, o.who, since, until, o.all, o.oneline)
}

// cmdShow opens a search hit with what was said around it (SPEC Q3), after reading what is new.
func cmdShow(o opts) error {
	if err := importNow(o.dbPath, o.importFn("show")); err != nil {
		fmt.Fprintln(os.Stderr, "trace: import before show failed, showing what is stored:", shown(err))
	}
	db, err := o.open(openReadOnly)
	if err != nil {
		return err
	}
	defer db.Close()
	n := 3
	if o.given["n"] {
		n = o.n
	}
	return show(db, strings.Join(o.args, ""), n, o.all)
}

func cmdStats(o opts) error {
	db, err := openReadOnly(o.dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	fmt.Print(backupStatus()) // SPEC V4
	healthStats(o.home, os.Stdout, time.Now())
	return stats(db, o.home)
}

// cmdRules prints the rule card a Claude Code session in this folder gets, and why it holds what it holds. The files
// are the ones the newest Claude Code session in this folder recorded as loaded (SPEC G8).
func cmdRules(o opts) error {
	cwd, _ := os.Getwd()
	db, _ := openReadOnly(o.dbPath)
	transcript := folderTranscript(db, cwd)
	text, note := sessionCard(db, cwd, transcript, roleFor(cwd, projectRole(cwd)), "claude-code", reinjectBudget()) // a Codex card needs a session's rollout
	for _, s := range claudeSources(nil, transcript) {
		fmt.Fprintf(os.Stderr, "%7d  %s\n", len(s.text), s.label)
	}
	if db != nil {
		db.Close()
	}
	if transcript == "" {
		fmt.Fprintln(os.Stderr, "note: no Claude Code session in this folder is in the store yet, so the card has no files")
	}
	if note != "" {
		fmt.Fprintln(os.Stderr, "note:", note)
	}
	if cfg.Reinject == nil {
		fmt.Fprintln(os.Stderr, `re-injection is off; "reinject": {} in config.json turns it on (then run trace install -host claude-code)`)
	}
	fmt.Fprintf(os.Stderr, "card: %d characters, about %d tokens; it comes back every %.0f tokens of new context\n\n",
		len(text), len(text)/4, reinjectFactor()*float64(len(text))/4)
	fmt.Print(text)
	return nil
}

// folderTranscript is the transcript of the newest Claude Code session that ran in exactly this folder ("" if none).
func folderTranscript(db *sql.DB, cwd string) string {
	if db == nil {
		return ""
	}
	rows, err := db.Query(`select coalesce(s.cwd, ''), (select f.path from event e join source_file f on f.id = e.file_id
		where e.session_id = s.id and `+transcriptEvent+` and f.path not like '%tool-results%' limit 1)
		from session s where s.host = 'claude-code' and s.parent_id is null order by s.ended_at desc`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		var p sql.NullString
		rows.Scan(&c, &p)
		if p.Valid && inFolder(cwd, c) && inFolder(c, cwd) {
			return p.String
		}
	}
	return ""
}

// importOnce runs one import at a time per database (deja-vu and memsearch #788 for the lock kind). While
// another holds the lock it retries for up to wait, then exits quietly; the next import reads everything new.
func importOnce(dbPath string, wait time.Duration, run func(*sql.DB) error) error {
	return quietSkip(importLocked(dbPath, waitFor(wait), run))
}

// importNow is importOnce for search, which does not wait: one try at the lock, and the stored rows when it is held.
func importNow(dbPath string, run func(*sql.DB) error) error {
	return quietSkip(importLocked(dbPath, tryLock, run))
}

// askedImport is importOnce for the imports that report (SPEC E4): when trigger is one the user asked for, a skip is
// said on stderr, so `trace import` never seems to have read nothing new.
func askedImport(dbPath string, wait time.Duration, trigger string, run func(*sql.DB) error) error {
	err := importLocked(dbPath, waitFor(wait), run)
	if errors.Is(err, errSkipped) && reportedImport[trigger] {
		fmt.Fprintln(os.Stderr, errSkipped)
	}
	return quietSkip(err)
}

// quietSkip is err, except that a skipped import is none: the next import reads everything new.
func quietSkip(err error) error {
	if errors.Is(err, errSkipped) {
		return nil
	}
	return err
}

func waitFor(wait time.Duration) func(string) (*os.File, error) {
	return func(path string) (*os.File, error) { return waitLock(path, wait) }
}

// lockHeld runs each time waitLock finds the lock held; a test replaces it to know a wait has begun.
var lockHeld = func() {}

// waitLock tries the lock every half second until wait has passed; nil when another still holds it.
func waitLock(path string, wait time.Duration) (*os.File, error) {
	deadline := time.Now().Add(wait)
	for {
		lock, err := tryLock(path)
		if err != nil || lock != nil {
			return lock, err
		}
		lockHeld()
		if time.Now().After(deadline) {
			return nil, nil
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func importLocked(dbPath string, lockFn func(string) (*os.File, error), run func(*sql.DB) error) error {
	if run == nil { // another store with no -archive: nothing to import, nothing opened (SPEC I8b)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return err
	}
	lock, err := lockFn(dbPath + ".lock")
	if err != nil {
		return err
	}
	if lock == nil { // said only by askedImport: a side import's skip would hide the command's answer (SPEC E4)
		return errSkipped // so a skip is never taken for an import that ran (SPEC Y1)
	}
	defer lock.Close()
	db, err := openDB(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := run(db); err != nil {
		return err
	}
	// keep the WAL small between imports without waiting for readers: a truncating checkpoint holds the write lock
	// while it waits, and every other process's write waits with it (SPEC E4, task 266)
	_, err = db.Exec("pragma wal_checkpoint(PASSIVE)")
	return err
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "trace:", shown(err))
	var own exitCodeError
	if errors.As(err, &own) {
		os.Exit(own.code)
	}
	os.Exit(1)
}

// reportedImport are the imports the user asked for, the only ones that print their counts (SPEC E4): a command's own
// first read stays quiet, and so does a hook's, whose stderr ends up in the host's transcript.
var reportedImport = map[string]bool{"manual": true, "restore": true, "install": true}

func runImport(db *sql.DB, projects, history, codex, archive, scope, trigger string) error {
	projects, history, codex, archive = cleanPath(projects), cleanPath(history), cleanPath(codex), cleanPath(archive)
	restore := trigger == "restore" && archive == "" // restore copies nothing; -trigger restore on an import that copies is no restore (advise trace-258-f)
	rootErrs := nameSources(db, archive, restore, &projects, &codex, &history)
	start := time.Now().UTC().Format(time.RFC3339)
	res, err := db.Exec("insert into ingest_run(started_at, trigger) values (?, ?)", start, trigger)
	if err != nil {
		return err
	}
	runID, _ := res.LastInsertId()
	im := &importer{db: db, archiveDir: archive, scope: scope, restore: restore, touched: map[string]struct{}{}, unmapped: map[string]int{},
		beats: newStamper(activeHome, time.Now()), projects: projects, defaultLog: cleanPath(under(claudeDir(), "history.jsonl"))}
	defer im.closeRaw()
	rollouts := im.listRollouts(codex)
	files, errs := im.importClaude(projects, history, archive, scope)
	errs = append(errs, rootErrs...)
	if codex != "" {
		cf, cerrs := im.importAllCodex(codex, append(rollouts, im.late...))
		files, errs = append(files, cf...), append(errs, cerrs...)
	}
	for sig, n := range im.unmapped {
		db.Exec("insert into unmapped(signature, count, last_seen) values (?, ?, ?) on conflict(signature) do update set count = count + excluded.count, last_seen = excluded.last_seen", sig, n, start)
	}
	if err := activeTime(db, im.touched); err != nil {
		errs = append(errs, shown(err))
	}
	if err := errors.Join(markNotTypedByUser(db), markExcluded(db)); err != nil {
		errs = append(errs, shown(err))
	}
	msg := strings.Join(errs, "\n")
	db.Exec("update ingest_run set ended_at = ?, files_seen = ?, events_added = ?, error = nullif(?, '') where id = ?",
		time.Now().UTC().Format(time.RFC3339), len(files), im.added, msg, runID)
	if reportedImport[trigger] { // stderr: a SessionStart hook's stdout is the text injected into the session
		fmt.Fprintf(os.Stderr, "files %d, events added %d, sessions touched %d\n", len(files), im.added, len(im.touched))
	}
	if msg != "" {
		return fmt.Errorf("%d file(s) failed:\n%s", len(errs), msg)
	}
	return nil
}

// cleanPath is a source path as imports use and store it, so one file is one source_file row: C:/x/./h.jsonl is the
// C:\x\h.jsonl the walks write (task 258, SPEC I7b). "" stays none. A \\?\ path skips Win32 normalization, and off
// Windows the kernel resolves ".." after following links, so those stay as given (advise trace-258-d). On Windows a
// path from a single / (the current drive's root) stays too: the mend cannot tell it from a Unix store's path, so
// both keep their spelling (review 7a427e67e28d9b57).
func cleanPath(p string) string {
	if p == "" || strings.HasPrefix(p, `\\?\`) || dotDotKept(p) ||
		runtime.GOOS == "windows" && strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") {
		return p
	}
	return filepath.Clean(p)
}

// under is name in dir. A dir with a ".." only the kernel resolves is not cleaned by the join: the path keeps it, for
// kernelRoot or the kernel to resolve (CLAUDE_CONFIG_DIR=/tmp/link/../claude, review a317a94e2ff02532).
func under(dir, name string) string {
	if dotDotKept(dir) {
		return strings.TrimSuffix(dir, "/") + "/" + name
	}
	return filepath.Join(dir, name)
}

// nameSources gives the roots and the prompt log the names the system gives them, and the rows a store from before
// holds under other spellings too, before the walk, so none gets a second row (task 262): one file, one row, however
// it is spelled. It returns one error per path that could not be resolved, and the pass's.
func nameSources(db *sql.DB, archive string, restore bool, projects, codex, history *string) []string {
	var errs []string
	if err := nameStoredSpellings(db, archive); err != nil {
		errs = append(errs, shown(err))
	}
	for _, r := range []*string{projects, codex, history} {
		resolve := sourcePath
		if r == history && restore {
			// restore reads the raw folder as given: its .claude is checked for a link on the way, as before task 262,
			// whatever order the checks come in (reviews 71ce10a0a7ba0a77, 3d8f7977918edee0)
			continue
		} else if r == history {
			resolve = sourceFile
		}
		k, err := resolve(*r)
		if err != nil {
			errs = append(errs, shown(err))
		}
		*r = k
	}
	return errs
}

// sourcePath is a root or prompt log an import reads, as the system names it: absolute, every link, junction, 8.3
// name and drive letter's case resolved, so every spelling of one file is one source_file row and one raw copy, the
// walks' paths below a root included (task 262, advise trace-262b). The spelling is resolved first, then made
// absolute: a clean first could name another file off Windows (link/..). One not there now is read under its own
// spelling, as before; off Windows one with ".." is kernelRoot's.
func sourcePath(p string) (string, error) {
	p = fromKernelFolder(p)
	if dotDotKept(p) {
		k, err := kernelRoot(p)
		if k == "" || err != nil {
			return k, err
		}
		return filepath.Abs(k)
	}
	if p == "" {
		return "", nil
	}
	// the kernel first, as kernelRoot does: EvalSymlinks follows more links in a row than the kernel opens through
	// (review 0ef6956664705194); one not there is read under its spelling, as before; one refused keeps its spelling
	// too, with the error, so what reads it fails closed: a prompt log of unknown identity reads no transcript
	// (review 5bfa3116bdd68537)
	if _, err := os.Stat(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return p, fmt.Errorf("%s: %w", p, err)
	}
	r, err := finalPath(p)
	if err != nil {
		return p, nil
	}
	if filepath.IsAbs(r) { // as resolved: Abs on Windows drops a trailing dot an extended path keeps (review trace-d4bd9fcb4c10-8ab5ce9c3880)
		return r, nil
	}
	return filepath.Abs(r)
}

// fromKernelFolder is, off Windows, a relative path started from the folder the kernel is in, not the one $PWD names
// through a link: a ".." there is the kernel's parent (review b3961f346937d160); joined without a clean, so the ".."
// stays. Any other path, or one whose folder cannot be named, as given.
func fromKernelFolder(p string) string {
	if p == "" || filepath.IsAbs(p) || runtime.GOOS == "windows" {
		return p
	}
	wd, err := os.Getwd()
	if err != nil {
		return p
	}
	if real, err := filepath.EvalSymlinks(wd); err == nil {
		return real + "/" + p
	}
	return p
}

// sourceFile is a file an import reads, the prompt log: its folder as sourcePath names it, its own name kept, as a
// transcript's (I7c). A log that is a link keeps its name, so the copies beside it are looked for beside it, never
// beside the file it leads to (review 96ee679feeac7d64). One whose folder cannot be reached keeps its spelling.
func sourceFile(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	if filepath.VolumeName(p) != "" && !filepath.IsAbs(p) { // D:history.jsonl: that drive's current folder (review a82325cf9710283c)
		if a, err := filepath.Abs(p); err == nil {
			p = a
		}
	}
	folder, name, ok := splitName(p)
	if !ok {
		folder, name = ".", p
	}
	dir, err := sourcePath(folder)
	if dir == "" || err != nil { // not reached: the spelling kept, as before task 262, so the log's identity check
		return p, err // fails closed (reviews 5bfa3116bdd68537, 05fceeaad038313f)
	}
	if name == "" || name == "." || name == ".." { // the path names a folder, not a file in it: kept as given, so its
		return p, nil // read fails (review eae9af627f016b78)
	}
	if strings.HasPrefix(p, `\\?\`) { // given extended: joined so, spelled plain only where that opens the same file, so
		ext := walkForm(dir) // history.jsonl. beside history.jsonl stays itself (publish review trace-d4bd9fcb4c10-5becaf8ba12c)
		return plainWhereSame(filepath.Join(ext, ownName(ext, name))), nil
	}
	// given plain: the name as Windows reads it (history.jsonl. is history.jsonl, review ca3cbfdee4e797ac)
	if runtime.GOOS == "windows" {
		full := win32Form(filepath.Join(dir, name))
		if filepath.Clean(full) == dir || filepath.Dir(full) != dir { // the name read away (... is the folder itself): kept as given, so its read fails
			return p, nil // (review 5943548db39c1fea)
		}
		name = filepath.Base(full)
	}
	return filepath.Join(dir, ownName(dir, name)), nil
}

// ownName is the name folder lists for the file given as name: its case and its long name where the system folds
// case or keeps 8.3 names (HISTORY.JSONL, HISTOR~1.JSO), found by identity, a link not followed, so a link keeps its
// own name (advise trace-262g). A file not there, or not listed, keeps name.
func ownName(folder, name string) string {
	st, err := os.Lstat(filepath.Join(folder, name))
	if err != nil {
		return name
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return name
	}
	return entryFor(entries, st, filepath.Base(longName(filepath.Join(folder, name)))) // an 8.3 name in its long form
}

// entryFor is the entry of a folder's listing that names the file st under name: name itself, else the entry equal
// in any case, else the one entry with its identity; name when none is.
func entryFor(entries []os.DirEntry, st os.FileInfo, name string) string {
	for _, e := range entries {
		if e.Name() == name {
			return name
		}
	}
	// the entry in another case, then by identity alone only when one entry has it: a hard link beside it under
	// another name never names it (reviews 4e987f793ddd53ba, e1ea1864a7e0418c; advise trace-262q)
	var same []string
	for _, e := range entries {
		if info, err := e.Info(); err == nil && os.SameFile(info, st) {
			if strings.EqualFold(e.Name(), name) {
				return e.Name()
			}
			same = append(same, e.Name())
		}
	}
	if len(same) == 1 {
		return same[0]
	}
	return name
}

// kernelRoot is a folder an import walks, as the kernel names it. Off Windows a root with ".." is resolved link by
// link (EvalSymlinks applies each ".." after following the links before it, as the kernel does), so the lexical joins
// of the walks below it stay in that folder, never in the one a lexical clean names (task 263, advise trace-263). A
// root that does not exist, a dangling link on the way included, is "": no source, nothing read, not even a decoy at
// the lexical place; any other failure is an error and the root is "" too.
func kernelRoot(p string) (string, error) {
	if !dotDotKept(p) {
		return p, nil
	}
	// the kernel first: EvalSymlinks can drop a ".." after a folder it may list but not pass through (review
	// 322d34eb8b10ba64); a root the kernel cannot reach is not read
	if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("%s: %w", p, err)
	}
	r, err := filepath.EvalSymlinks(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", p, err)
	}
	return r, nil
}

// profileDir is a profile folder (CLAUDE_CONFIG_DIR, CODEX_HOME) as the kernel names it, for the joins outside the
// import: off Windows its part up to the last ".." is resolved link by link, the rest, plain names, joined to it, so
// it may not exist yet (install creates it). A part the kernel cannot reach stays as given, for the kernel to fail on
// alike: callers join names to it with under, never a lexical clean (task 292, review 5a814b9b46c72f4e).
func profileDir(p string) string {
	if !dotDotKept(p) {
		return p
	}
	// the whole path first: a failure other than a missing folder (too many links) stays the kernel's, unresolved
	// (publish review trace-95120eae8984-4f96ed85f98b)
	if _, err := os.Stat(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return p
	}
	parts := strings.Split(p, "/")
	k := len(parts) - 1 // the last whole ".." component, not a name starting with ".." (dotDotKept: there is one)
	for parts[k] != ".." {
		k--
	}
	head, rest := strings.Join(parts[:k+1], "/"), strings.Join(parts[k+1:], "/")
	if !filepath.IsAbs(head) { // from the working folder, joined as it is: EvalSymlinks leaves a relative ".." as given (review e047f748edf55c49)
		wd, err := os.Getwd()
		if err != nil {
			return p
		}
		head = strings.TrimSuffix(wd, "/") + "/" + head
	}
	if _, err := os.Stat(head); err != nil {
		return p
	}
	r, err := filepath.EvalSymlinks(head)
	if err != nil {
		return p
	}
	return filepath.Join(r, rest)
}

// reachable refuses a file to write whose path still holds a ".." profileDir could not resolve: its folder, made by a
// lexical clean, would be another one (review 845f5031698a7a3b).
func reachable(path string) error {
	if dotDotKept(path) {
		return fmt.Errorf("%s: its folder goes through a \"..\" after a folder that cannot be reached; nothing written", path)
	}
	return nil
}

// dotDotKept says p has a ".." that only the kernel can resolve: off Windows, after following links.
func dotDotKept(p string) bool {
	return runtime.GOOS != "windows" && slices.Contains(strings.Split(p, "/"), "..")
}

// importClaude reads Claude Code's transcripts in scope, keeps their full tool results, then the prompt log: after
// the transcripts, so prompts whose session survives are not imported twice. It returns the files seen and the
// errors, one per failed file.
func (im *importer) importClaude(projects, history, archive, scope string) ([]string, []string) {
	files, results, err := transcriptFiles(projects, scope)
	if err != nil && !errors.Is(err, errUnlisted) { // a folder it could not read: the rest is read, as before (task 294)
		return files, []string{shown(err)}
	}
	if im.restore && projects != "" { // a project folder named .claude has its copies under raw/.claude/projects (rawPlace, task 289); no raw folder, no walk (review ae224377902884ce)
		// its folders plain, as prompt-logs': a link there would lead outside raw/ (review d640cc9ac69df823)
		dotted, err := plainFolders(filepath.Dir(projectsUnderRaw(projects)), projectsUnderRaw(projects))
		if err == nil && dotted {
			var more []string
			if more, _, err = transcriptFiles(projectsUnderRaw(projects), scope); err == nil || errors.Is(err, errUnlisted) {
				err = nil
				for _, f := range more { // only the project folder rawPlace moves there (review 50aea4e3766088aa)
					rel, _ := filepath.Rel(projectsUnderRaw(projects), f)
					st, lerr := os.Lstat(f) // a plain file: a link would lead outside raw/ (review ae224377902884ce; the main walk is task 293)
					if project, _, _ := strings.Cut(filepath.ToSlash(rel), "/"); strings.EqualFold(project, ".claude") && lerr == nil && st.Mode().IsRegular() {
						files = append(files, f)
					}
				}
			}
		}
		if err != nil {
			return files, []string{shown(err)}
		}
	}
	var errs []string
	todo, err := im.unkept(archive, results)
	if err != nil {
		errs = append(errs, shown(err))
	}
	kept, err := keepResults(projects, archive, todo)
	if rerr := im.rememberKept(archive, kept); rerr != nil {
		errs = append(errs, shown(rerr))
	}
	if err != nil {
		if joined, ok := err.(interface{ Unwrap() []error }); ok { // errors.Join: one failure per file
			for _, e := range joined.Unwrap() {
				errs = append(errs, shown(e))
			}
		} else { // a folder that could not be opened: one error, not a crash (review a6380951)
			errs = append(errs, shown(err))
		}
	}
	logs := []string{history} // a live log is read alone: nothing beside it is copied unfiltered (review 9ba4e894c58f6d4d)
	if history == "" {
		logs = nil
	} else if im.restore {
		var err error
		if logs, err = promptLogs(history); err != nil {
			errs = append(errs, shown(err))
		}
		others, err := otherPromptLogs(filepath.Join(filepath.Dir(history), promptLogsDir))
		if err != nil {
			errs = append(errs, shown(err))
		}
		logs = append(others, logs...) // the log last: importTranscripts finds its set-aside copies beside it
	}
	errs = append(errs, im.importTranscripts(files, logs)...)
	for _, l := range logs {
		errs = append(errs, im.importHistory(l)...)
	}
	return files, errs
}

// promptLogs is the copies of the prompt log set aside beside it when it was read again from its start
// (history.jsonl.replaced-<time>.gz), oldest first, then the log: restore reads them all as prompt logs, so a prompt
// the log dropped since comes back, in the order it was said (task 258). Only plain files with exactly that name: a
// FIFO would block the restore, and history.jsonl.replaced-x.jsonl.gz is no copy (review 9ba4e894c58f6d4d).
func promptLogs(history string) ([]string, error) {
	dir, base := filepath.Split(history) // the folder as spelled: Dir would clean a ".." cleanPath kept
	list := dir
	if list == "" {
		list = "."
	}
	aside := strings.TrimSuffix(base, ".gz") + ".replaced-"
	entries, err := os.ReadDir(list)
	if err != nil && !os.IsNotExist(err) {
		return []string{history}, err
	}
	var logs []string
	for _, e := range entries {
		if isAside(e.Name(), aside) && e.Type().IsRegular() {
			logs = append(logs, dir+e.Name())
		}
	}
	slices.SortFunc(logs, func(a, b string) int {
		ta, na := asideKey(a)
		tb, nb := asideKey(b)
		return cmp.Or(strings.Compare(ta, tb), cmp.Compare(na, nb))
	})
	return append(logs, history), nil
}

var (
	asideName = regexp.MustCompile(`(?i:\.replaced-)(\d{8}T\d{6})(?:-(\d+))?\.gz$`)
	asideTail = regexp.MustCompile(`^\d{8}T\d{6}(?:-\d+)?\.gz$`) // what follows ".replaced-" in a copy set aside
)

// isAside tells a copy of a prompt log set aside by its name: "<log>.replaced-<time>[-n].gz", the "<log>.replaced-"
// in any letter case, as Windows and macOS find the log however it is spelled; the rest exact, as TRACE writes it
// (review bb706bc2299fa1cf). Restore reads such copies and the walk leaves them out alike (review 3f7cb5a0a2da7dca).
func isAside(name, aside string) bool {
	return len(name) > len(aside) && strings.EqualFold(name[:len(aside)], aside) && asideTail.MatchString(name[len(aside):])
}

// asideKey is when a copy was set aside, and its place among those set aside in the same second: none is the first,
// then -2, -3 ... -10 (review 31607c9d6c36bf34).
func asideKey(name string) (string, int) {
	m := asideName.FindStringSubmatch(name)
	if m == nil {
		return "", 0
	}
	n := 1
	if m[2] != "" {
		n, _ = strconv.Atoi(m[2])
	}
	return m[1], n
}

// absOrClean is a path made absolute, or cleaned when it cannot be: a relative -history beside an absolute -projects
// (review eccf7d9a053f998f).
func absOrClean(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}

// logIdentities records this import's prompt logs' identities (im.logs) and returns their names. A log by its own
// spelling is skipped by name, unopened; under another one (a link, a hard link, a ".." the kernel resolves)
// importFile tells it by the open handle's identity (errPromptLog; advise trace-258-g). One whose identity is unknown
// is an error: the walk could copy it unfiltered under another name, so no transcript is read (review
// trace-189c48083f8f-d84c75ffaf0a, advise trace-258-j).
func (im *importer) logIdentities(logs []string) (map[string]bool, error) {
	isLog := map[string]bool{}
	im.logs = nil
	for _, l := range logs {
		if !dotDotKept(l) {
			isLog[absOrClean(l)] = true
		}
		st, err := os.Stat(l)
		if err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("prompt log %s: %w; no transcript read", l, err)
		}
		if err == nil && st.Mode().IsRegular() {
			if !os.SameFile(st, st) { // Windows reads the file id only now; failed, the identity is unknown (review 9aa01549e95d03b8)
				return nil, fmt.Errorf("prompt log %s: its file identity cannot be read; no transcript read", l)
			}
			im.logs = append(im.logs, st)
		}
	}
	return isLog, nil
}

// besideLogs says a file is one of the prompt log's set-aside copies, in the log's folder: elsewhere that name is a
// transcript's copy. In any import: only restore reads them, none reads them as transcripts (review b3d260e994789d62).
func besideLogs(logs []string) func(string) bool {
	if len(logs) == 0 {
		return func(string) bool { return false }
	}
	dir, base := filepath.Split(logs[len(logs)-1]) // the log, last; its folder as spelled
	logDir, _ := os.Stat(dir + ".")
	aside := strings.TrimSuffix(base, ".gz") + ".replaced-" // their name before the time (review 9297eead7914ac79)
	return func(f string) bool {
		if logDir == nil || !isAside(filepath.Base(f), aside) { // review trace-189c48083f8f-ffc35a5c412b
			return false
		}
		st, err := os.Stat(filepath.Dir(f))
		return err == nil && os.SameFile(st, logDir) // advise trace-258-f
	}
}

// leftToCodex says the walk leaves f to the Codex reader: a rollout of this import's Codex folder (one row, one
// reader; advise trace-262o); one made after the Codex walk listed its folder is added to what that reader reads
// (review 472663374c52c81e).
func (im *importer) leftToCodex(f string) bool {
	spelled, own := im.ownRollout(f)
	if !own {
		return false
	}
	if !im.listed(f, spelled) { // late: as the next Codex walk lists it (review a9ada66fa70b1c68), or as found
		im.late = append(im.late, cmp.Or(spelled, f))
	}
	return true
}

// importTranscripts reads each Claude Code transcript but the prompt logs, and returns one error per failed file.
func (im *importer) importTranscripts(files, logs []string) []string {
	var errs []string
	isLog, err := im.logIdentities(logs)
	if err != nil {
		return []string{shown(err)}
	}
	besideLog := besideLogs(logs)
	for _, f := range files {
		// whatever it is: a FIFO with such a name would block (review eb4dfb77173e3059)
		if isLog[absOrClean(f)] || besideLog(f) || im.leftToCodex(f) { // restore walks raw/, where the prompt log's copies sit (SPEC R1)
			continue
		}
		err := im.importFile(f, "claude-code")
		if errors.Is(err, errPromptLog) {
			continue
		}
		if err != nil {
			errs = append(errs, shown(err))
			im.db.Exec("update source_file set last_error = ? where path = ?", shown(err), f)
		}
		im.beats.stamp(im.db, f, err) // SPEC Y1
	}
	return errs
}

// importHistory reads Claude Code's prompt log, if there is one, and returns its error.
func (im *importer) importHistory(history string) []string {
	st, err := os.Stat(history)
	if err != nil {
		return nil
	}
	if st.IsDir() { // a wrong -history says so (SPEC E1)
		return []string{history + " is a folder, not Claude Code's prompt log"}
	}
	if !st.Mode().IsRegular() { // a FIFO would block the import on open (review b3d260e994789d62)
		return []string{history + " is not a plain file, not Claude Code's prompt log"}
	}
	if err := im.importFile(history, "prompt-log"); err != nil {
		return []string{shown(err)}
	}
	return nil
}

// listRollouts lists the rollouts of this import's Codex folder once, for both walks: the transcript walk leaves
// them to the Codex reader (advise trace-262o). A folder it could not read: the rest is read, as before (task 294).
func (im *importer) listRollouts(codex string) []string {
	if codex == "" {
		return nil
	}
	rollouts, _ := codexFiles(codex)
	im.codexHome, im.rollouts = codex, map[string]bool{}
	for _, f := range rollouts {
		im.rollouts[f] = true
	}
	return rollouts
}

// importAllCodex reads every Codex rollout listed, then copies the thread names. It returns the rollouts seen and the errors.
func (im *importer) importAllCodex(codex string, files []string) ([]string, []string) {
	var errs []string
	for _, f := range files {
		if err := im.importCodex(f); err != nil {
			errs = append(errs, shown(err))
			im.db.Exec("update source_file set last_error = ? where path = ?", shown(err), f)
		}
	}
	if err := codexNames(im.db, codex); err != nil {
		errs = append(errs, shown(err))
	}
	return files, errs
}

var defaultKinds = "'prompt','steering','answer','refusal','reply','handback','relay','tool_call'"

// ftsQuery quotes each word so FTS5 syntax in typed words cannot break the query.
func ftsQuery(q, op string) string {
	var parts []string
	for _, w := range strings.Fields(q) {
		w = strings.Trim(w, `.,;:!?¿¡()[]{}"'`)
		if w != "" {
			parts = append(parts, `"`+strings.ReplaceAll(w, `"`, `""`)+`"`)
		}
	}
	return strings.Join(parts, " "+op+" ")
}

func search(db *sql.DB, q string, n int, who, since, until string, all, oneline bool) error {
	filter, extra := searchFilter(who, since, until, all)
	if ftsQuery(q, "AND") == "" { // empty, or punctuation alone (SPEC E2)
		if since == "" && until == "" {
			return fmt.Errorf("search needs words")
		}
		return windowList(db, n, filter, extra, oneline) // SPEC Q2
	}
	// An event not yet redacted with the current patterns is left out, so a search for a secret it holds finds nothing
	// (task 207). shortcut: bm25 still counts its words in the index's totals; upgrade if that is ever shown to leak.
	mended, mendArgs, left := searchMended(db)
	if left > 0 {
		fmt.Printf("(%d older events are being checked again for secrets by trace import and are left out until then)\n", left)
	}
	filter, extra = filter+mended, append(extra, mendArgs...)
	for i, t := range searchTries(q) {
		hits, err := searchTry(db, t, i, filter, append(append([]any{t.match}, extra...), n), oneline)
		if err != nil || hits > 0 {
			return err
		}
	}
	scope := "this memory"
	if !all {
		scope += " (default kinds; -all widens it)"
	}
	fmt.Printf("not found in %s as of %s; try other words, synonyms or another language\n", scope, time.Now().Format("2006-01-02 15:04"))
	return nil
}

// searchFilter is the where clause that narrows a search, and its arguments in order: by default only the kinds
// worth reading and no excluded session; who, a speaker; since and until, UTC bounds (searchWindow).
func searchFilter(who, since, until string, all bool) (string, []any) {
	filter := ""
	var args []any
	if !all {
		filter += " and e.kind in (" + defaultKinds + ") and s.excluded is null"
	}
	if who != "" {
		filter += " and e.speaker = ?"
		args = append(args, who)
	}
	if since != "" {
		filter += " and e.ts >= ?"
		args = append(args, since)
	}
	if until != "" {
		filter += " and e.ts < ?"
		args = append(args, until)
	}
	return filter, args
}

// ageWeight divides a hit's match score by 1 + its age in days / 90 (SPEC Q4); the measurement of task 238 compares
// search without it.
var ageWeight = ` / (1 + max(0, julianday('now') - julianday(e.ts)) / 90.0)`

// searchPieces lets search read the pieces' index once it is built (SPEC Q8); the measurement compares it off.
var searchPieces = true

type searchTryKind struct{ table, match, q string }

// searchTries are the searches tried in turn until one finds something: every word, any word, then the words as
// one exact substring (three characters or more).
func searchTries(q string) []searchTryKind {
	tries := []searchTryKind{{"event_fts", ftsQuery(q, "AND"), q}, {"event_fts", ftsQuery(q, "OR"), q}}
	if len([]rune(strings.TrimSpace(q))) >= 3 {
		tries = append(tries, searchTryKind{"event_tri", `"` + strings.ReplaceAll(strings.TrimSpace(q), `"`, `""`) + `"`, q})
	}
	return tries
}

// searchKept, when set (tests), is told how many bytes of text a search's hits keep once read (task 248).
var searchKept func(bytes int)

// searchTry runs one search and prints its hits, each with its exchange or, with oneline, on one line, saying first
// when it is not the every-word one; it returns how many it printed.
func searchTry(db *sql.DB, t searchTryKind, i int, filter string, args []any, oneline bool) (hits int, err error) {
	mended := rolesMended(db) // before the rows: a mend that commits in between is then never taken as done for them
	query := `select e.ts, s.role, e.speaker, e.kind, e.session_id, e.seq, coalesce(e.text, '')
		from ` + t.table + ` f join event e on e.id = f.rowid join session s on s.id = e.session_id
		where ` + t.table + ` match ?` + filter + ` order by bm25(` + t.table + `)` + ageWeight + ` limit ?`
	if t.table == "event_fts" && searchPieces && piecesReady(db) { // each event by its best piece (SPEC Q8)
		query = pieceFrom + filter + ` order by f.missing, f.r` + ageWeight + ` limit ?`
	}
	rows, err := db.Query(query, args...) // bm25 is negative: older moves toward 0 (SPEC Q4)
	if err != nil {
		return hits, err // none: search reads the error, not the count
	}
	type hit struct {
		ts, role, speaker, kind, sid, snip string
		seq                                int
		scanned                            bool
	}
	var found []hit
	kept := 0
	for rows.Next() {
		var h hit
		h.scanned = rows.Scan(&h.ts, &h.role, &h.speaker, &h.kind, &h.sid, &h.seq, &h.snip) == nil
		if h.scanned { // only the fragment is kept, not the event's whole text: -n -1 can read every event (task 248)
			if oneline {
				h.snip = snippetIn(h.snip, t.q, t.table == "event_tri", 120)
			} else {
				h.snip = snippet(h.snip, t.q, t.table == "event_tri")
			}
			h.snip = strings.Clone(h.snip) // a fragment sliced from the text would keep the whole text alive
		}
		kept += len(h.snip)
		found = append(found, h)
	}
	if searchKept != nil {
		searchKept(kept)
	}
	if err := rows.Err(); err != nil { // a read that failed midway is no answer, never "not found" (review 7f26b562)
		rows.Close()
		return 0, err
	}
	rows.Close() // before each hit's exchange is read
	for _, h := range found {
		if hits == 0 && i > 0 {
			fmt.Printf("(no hit with every word; showing the %s)\n", map[int]string{1: "best partial matches", 2: "exact substring matches"}[i])
		}
		hits++
		switch {
		case !h.scanned:
			fmt.Println(unreadEvent)
		case oneline:
			hitOneLine(h.ts, h.speaker, h.kind, h.sid, h.seq, h.snip)
		default:
			hitLine(h.ts, shownRole(h.role, mended), h.speaker, h.kind, h.sid, h.seq, h.snip)
			hitExchange(db, h.sid, h.seq)
		}
	}
	if hits > 0 {
		fmt.Println(showHint + "; none fits? search again with the hits' own words or in another language") // SPEC Q5
	}
	return hits, nil
}

func short(s string) string {
	return s[:min(len(s), 8)]
}

func stats(db *sql.DB, home string) error {
	mended := rolesMended(db)
	q := func(title, sql string) {
		rows, err := db.Query(sql)
		if err != nil {
			fmt.Println(title, "error:", shown(err))
			return
		}
		defer rows.Close()
		fmt.Println("--", title)
		cols, _ := rows.Columns()
		fmt.Println(strings.Join(cols, "  ")) // each table names its columns (SPEC E4)
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			rows.Scan(ptrs...)
			var parts []string
			for i, v := range vals {
				if v == nil {
					v = "-" // an empty max() or a null column, not Go's <nil> (SPEC E4)
				}
				s := fmt.Sprint(v)
				switch cols[i] {
				case "role":
					s = shownRole(s, mended)
				case "session": // whole first: 8 characters of a token no longer read as one (Codex)
					s = known(short(s), storedID(s))
				}
				parts = append(parts, redactedFolded(s)) // a role or folder can spell a token (task 207)
			}
			fmt.Println(strings.Join(parts, "  "))
		}
	}
	q("sessions by host and role", "select host, role, count(*) sessions, sum(excluded is not null) excluded, min(started_at) first, max(ended_at) last from session group by 1, 2 order by 3 desc")
	q("events by speaker and kind", "select speaker, kind, count(*) events, sum(length(text)) characters from event group by 1, 2 order by 3 desc")
	q("anchors by type", "select type, count(*) anchors, count(distinct value) distinct_values from anchor group by 1 order by 2 desc")
	q("redacted events", "select redacted, count(*) events from event where redacted is not null group by 1")
	q("rows no rule stores (a new format shows up here)", "select signature, count, last_seen from unmapped order by count desc limit 15")
	q("files skipped", "select host, skipped, count(*) files from source_file where skipped is not null group by 1, 2")
	q("last runs", "select started_at started, ended_at ended, trigger, files_seen files, events_added events, error is not null error from ingest_run order by id desc limit 15")
	// Claude Code swaps hook output over 10,000 characters for a 2 KB preview, and the agent never sees the rest.
	q("hook output that never reached the session", "select count(*) count, max(ts) last from event where kind = 'injected' and ltrim(text) like '<persisted-output>%'")
	q("checks, last 14 days: runs, failures, last failure", "select name, count(*) runs, sum(ok = 0) failures, max(case when ok = 0 then ts end) last_failure from check_run where ts >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-14 days') group by 1 order by 1")
	q("rule card, last 14 days: reason, times, sessions, characters injected", "select reason, count(*) times, count(distinct session_id) sessions, sum(chars) characters from injection where ts >= strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-14 days') group by 1 order by 1")
	// What TRACE itself put in the agent's context (SPEC K2): since the last compaction is what is still there.
	const lastFive = `(select session_id from hook_out group by 1 order by max(ts) desc limit 5)`
	q("context TRACE wrote, last 5 sessions, by event (about 4 characters a token)", "select session_id session, event, count(*) calls, sum(chars) characters from hook_out where session_id in "+lastFive+" group by session_id, event order by max(ts) desc, 4 desc")
	q("context TRACE wrote, last 5 sessions", `select h.session_id session, count(*) calls, sum(h.chars) characters,
		sum(case when h.ts >= coalesce((select max(c.ts) from hook_out c where c.session_id = h.session_id and c.event = 'SessionStart:compact'), '') then h.chars else 0 end) since_last_compaction
		from hook_out h where h.session_id in `+lastFive+` group by h.session_id order by max(h.ts) desc`)
	// A failure a deliverer gave starts with its name (SPEC A2), so an update that breaks one shows up here (A7).
	q("alarm, each deliverer's last failure", "select substr(fire_reason, 1, instr(fire_reason, ':') - 1) deliverer, max(announced_at) last, fire_reason reason from task where fire_state = 'failed' and instr(fire_reason, ':') > 0 group by 1 order by 1")
	foldersWithoutHooks(db, home, os.Stdout)
	q("files with errors", "select path, last_error from source_file where last_error is not null")
	return nil
}
