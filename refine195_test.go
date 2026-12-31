package main

import (
	"strings"
	"testing"
)

// Task 195 (SPEC T15a): points a hand-edited store holds that are no size (text, 4) are no points: task start refuses
// the story and task list -ready leaves it out.
func TestUnreadablePointsAreNoPoints(t *testing.T) {
	for _, bad := range []string{"'x'", "4", "x'03'"} {
		root := tkRoot(t, mutLines(mutUser("u1", 0, "anotá")))
		tkTrace(t, root, "task", "add", "-text", "Board", "-level", "epic")
		tkTrace(t, root, "task", "add", "-text", "rewrite the header", "-level", "story", "-under", "1", "-points", "3", "-then", "the header shows the sprint")
		db := tkStore(t, root)
		if _, err := db.Exec(`update task set points = ` + bad + ` where id = 2`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		if ready := tkTrace(t, root, "task", "list", "-ready"); strings.Contains(ready, "task 2 ") {
			t.Errorf("points %s: -ready lists the story:\n%s", bad, ready)
		}
		if out, _, code := rdRun(t, root, "task", "start", "2"); code != 3 || !strings.Contains(out, "not refined") {
			t.Errorf("points %s: start gave %d %q", bad, code, out)
		}
	}
}
