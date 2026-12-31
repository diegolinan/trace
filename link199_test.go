package main

import (
	"strings"
	"testing"
)

// Task 199 (SPEC T33): a related link with an epic is stored, with a word that an epic holds
// its stories already, so the story the link is about is the one to link; a link between stories says nothing more.
func TestRelatedLinkToAnEpicSaysSo(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
	tkTrace(t, root, "task", "add", "-text", "Board", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "Search", "-level", "epic")
	tkTrace(t, root, "task", "add", "-text", "rewrite the header", "-level", "story", "-under", "1")
	tkTrace(t, root, "task", "add", "-text", "rank the results", "-level", "story", "-under", "2")
	out := tkTrace(t, root, "task", "link", "3", "2")
	if !strings.Contains(out, "task 2 and task 3: related") || !strings.Contains(out, "task 2 is an epic") {
		t.Errorf("a link with an epic: %q", out)
	}
	if show := tkTrace(t, root, "task", "show", "3"); !strings.Contains(show, "task 2") {
		t.Errorf("the link was not stored:\n%s", show)
	}
	if out := tkTrace(t, root, "task", "link", "3", "4"); strings.Contains(out, "epic") {
		t.Errorf("a link between stories warns: %q", out)
	}
}
