package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// rwRoot is a session s1 in lsDir, read in once, then given a message and a tool result the store has not read yet,
// with the import lock held by this process as another TRACE import would hold it; the func releases the lock.
func rwRoot(t *testing.T) (string, func()) {
	t.Helper()
	lines := []mutObj{
		mutWith(mutUser("u1", 0, "mirá, de acá en más trabajamos TDD y SDD, siempre"), "cwd", lsDir),
		mutWith(mutUser("u2", 1, "TRACE no depende de git, sacalo"), "cwd", lsDir),
	}
	root := tkRoot(t, mutLines(lines...))
	tkTrace(t, root, "rule", "list")
	tkWrite(t, root, "s1.jsonl", mutLines(append(lines,
		mutWith(mutUser("u3", 2, "los avisos van siempre en castellano"), "cwd", lsDir),
		mutWith(mutToolResult("r1", 3, "x1", "ok all tests passed with the flag", false), "cwd", lsDir),
	)...))
	lock, err := tryLock(filepath.Join(root, "trace", "trace.db.lock"))
	if err != nil || lock == nil {
		t.Fatalf("lock: %v %v", lock, err)
	}
	return root, func() { lock.Close() }
}

var rwAdds = [][]string{
	{"rule", "add", "-quote", "los avisos van siempre", "-text", "avisos en castellano"},
	{"lesson", "add", "-text", "the build needs the flag", "-evidence", "all tests passed with"},
}

// SPEC D1: rule add and lesson add wait for an import another process is running, then read what is new, so the
// message the user just sent, or the tool result just returned, is found.
func TestRecordAddWaitsForARunningImport(t *testing.T) {
	for _, args := range rwAdds {
		root, release := rwRoot(t)
		held, done := filepath.Join(t.TempDir(), "held"), make(chan struct{})
		var once sync.Once
		go func() { // released only once the child has found the lock held, so it did wait (Codex review of 523007651)
			for _, err := os.Stat(held); err != nil; _, err = os.Stat(held) {
				select {
				case <-done:
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
			once.Do(release)
		}()
		out, errOut, code := runTrace(t, root, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1", "TRACE_TEST_RECORD_WAIT": "20s", "TRACE_TEST_LOCK_HELD": held}, args...)
		close(done)
		once.Do(release) // the child exited without waiting: free the lock all the same (Codex review of 85cfde541)
		if _, err := os.Stat(held); err != nil || code != 0 || !strings.Contains(out, " 1 recorded") {
			t.Errorf("%v: exit %d, waited: %v\n%s\n%s", args, code, err == nil, out, errOut)
		}
	}
}

// SPEC D1: when the import is still running after the wait and nothing matches, rule add and lesson add say so.
func TestRecordAddSaysAnImportIsRunning(t *testing.T) {
	root, release := rwRoot(t)
	defer release()
	for _, args := range rwAdds {
		out, errOut, code := runTrace(t, root, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1", "TRACE_TEST_RECORD_WAIT": "1s"}, args...)
		if code == 0 || !strings.Contains(out+errOut, "another TRACE import was still running after a minute") || !strings.Contains(out+errOut, "retry in a minute") {
			t.Errorf("%v: exit %d\n%s\n%s", args, code, out, errOut)
		}
	}
	// a session the store has not read yet: the import that could not run may be why (Codex review of 85cfde541)
	out, errOut, code := runTrace(t, root, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s9", "TRACE_TEST_RECORD_WAIT": "1s"}, rwAdds[1]...)
	if code == 0 || !strings.Contains(out+errOut, "is unknown") || !strings.Contains(out+errOut, "retry in a minute") {
		t.Errorf("unknown session: exit %d\n%s\n%s", code, out, errOut)
	}
	if got := mutStr(t, tkStore(t, root), `select (select count(*) from rule) + (select count(*) from lesson)`); got != "0" {
		t.Errorf("%s records", got)
	}
}

// SPEC D1: the other commands that import first do not wait for the lock, nor does a refusal that is not about a
// missing message say an import is running.
func TestOtherCommandsDoNotWaitForAnImport(t *testing.T) {
	root, release := rwRoot(t)
	defer release()
	for _, args := range [][]string{{"rule", "list"}, {"task", "list"}, {"search", "castellano"}} {
		start := time.Now()
		_, errOut, code := runTrace(t, root, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1", "TRACE_TEST_RECORD_WAIT": "30s"}, args...)
		if took := time.Since(start); took > 10*time.Second || code != 0 {
			t.Errorf("%v: exit %d after %s\n%s", args, code, took, errOut)
		}
	}
	out, errOut, _ := runTrace(t, root, "", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1", "TRACE_TEST_RECORD_WAIT": "1s"}, "rule", "add", "-quote", "TDD SDD")
	if strings.Contains(out+errOut, "still running") {
		t.Errorf("a short quote's refusal says an import runs: %s%s", out, errOut)
	}
}

// SPEC D1: the overlap with a record in force is looked for in the user's words only, as the quote is: a question's
// words that come first never hide it (publish review 52e6f8a4ad70).
func TestOverlapInTheAnswerNotTheQuestion(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "", "message", mutObj{"role": "user", "content": []mutObj{{"type": "tool_result", "tool_use_id": "t1", "content": "answered"}}},
		"toolUseResult", mutObj{"answers": mutObj{"Should we always run tests?": "always run tests before publishing"}})))
	if out := tkTrace(t, root, "rule", "add", "-quote", "always run tests", "-text", "tests first"); !strings.Contains(out, "rule 1 recorded") {
		t.Fatalf("first: %q", out)
	}
	out, errOut, code := rdRun(t, root, "rule", "add", "-quote", "run tests before publishing", "-text", "tests first")
	if code == 0 || !strings.Contains(out+errOut, "already recorded in force as #1") {
		t.Errorf("overlap missed: exit %d\n%s\n%s", code, out, errOut)
	}
}

// SPEC D1, D1b: an answer's option and its note are two of the user's messages: a quote from one never overlaps a
// record from the other (publish review 430a431c04ce).
func TestOverlapStaysInItsField(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "", "message", mutObj{"role": "user", "content": []mutObj{{"type": "tool_result", "tool_use_id": "t1", "content": "answered"}}},
		"toolUseResult", mutObj{"answers": mutObj{"Which first?": "Run tests"}, "annotations": mutObj{"Which first?": mutObj{"notes": "Run tests before publishing"}}})))
	if out := tkTrace(t, root, "rule", "add", "-quote", "Run tests", "-text", "tests first"); !strings.Contains(out, "rule 1 recorded") {
		t.Fatalf("first: %q", out)
	}
	if out, errOut, code := rdRun(t, root, "rule", "add", "-quote", "Run tests before publishing", "-text", "tests before publishing"); code != 0 || !strings.Contains(out, "rule 2 recorded") {
		t.Errorf("the note refused: exit %d\n%s\n%s", code, out, errOut)
	}
}
