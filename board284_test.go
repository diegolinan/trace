package main

import (
	"strings"
	"testing"
)

// Task 284 (SPEC T3, T15a): every start block tells the agent it runs the board itself, and a task added with no
// level and no parent on a board with epics is told to go under one and, if a story, to get points.
func TestAgentRunsTheBoardUnasked(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "Board", "-level", "epic")
	// a loose task on a board with epics is refused already (T11)
	if _, errOut, code := rdRun(t, root, "task", "add", "-text", "fix the header"); code == 0 || !strings.Contains(errOut, "has epics") {
		t.Errorf("a loose task: exit %d %q", code, errOut)
	}
	// under an epic with no -level it is a story (levels.go's below), asked for its criteria and points (T15a)
	out := tkTrace(t, root, "task", "add", "-text", "fix the header", "-under", "1")
	for _, want := range []string{"refine task 2 now:", "not refined", "task then 2", "task points 2"} {
		if !strings.Contains(out, want) {
			t.Errorf("a task under an epic with no level lacks %q:\n%s", want, out)
		}
	}
	if show := tkTrace(t, root, "task", "show", "2"); !strings.Contains(show, "level story") {
		t.Errorf("a task under an epic with no level is not a story:\n%s", show)
	}
	var block strings.Builder
	if err := taskSection(tkStore(t, root), &block, "Ana"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(block.String(), "You run this board yourself") {
		t.Errorf("the start block does not hand the board to the agent:\n%s", block.String())
	}
}
