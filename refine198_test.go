package main

import (
	"fmt"
	"strings"
	"testing"
)

// Task 198 (SPEC T15a): words in more than 10% of the open tasks do not make tasks alike; really alike tasks still do,
// and a small board still matches.
func TestCommonBoardWordsMakeNoTaskAlike(t *testing.T) {
	db := rzDB(t)
	for i := 0; i < 18; i++ {
		rzExec(t, db, `insert into task(text, created_at) values (?, '2026-12-01T00:00:00Z')`, fmt.Sprintf("retomar tarea pendiente número %d", i))
	}
	rzExec(t, db, `insert into task(text, created_at) values ('revisar backup montado en disco externo', '2026-12-01T00:00:00Z')`)
	rzExec(t, db, `insert into task(text, created_at) values ('arreglar backup montado que falla', '2026-12-01T00:00:00Z')`)
	rzExec(t, db, `insert into task(text, created_at) values ('retomar tarea pendiente del backup montado', '2026-12-01T00:00:00Z')`)
	like, err := likeOpen(db, 21, "retomar tarea pendiente del backup montado")
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(like, "\n")
	if strings.Contains(got, "número") {
		t.Errorf("tasks sharing only the board's common words are listed as alike:\n%s", got)
	}
	for _, want := range []string{"revisar backup montado", "arreglar backup montado"} {
		if !strings.Contains(got, want) {
			t.Errorf("a really alike task is missing (%q):\n%s", want, got)
		}
	}

	// the boundary (Codex, advise trace-198): with 19 other open tasks two holders are more than 10%, so neither counts
	edge := rzDB(t)
	for i := 0; i < 17; i++ {
		rzExec(t, edge, `insert into task(text, created_at) values (?, '2026-12-01T00:00:00Z')`, fmt.Sprintf("other thing %d", i))
	}
	rzExec(t, edge, `insert into task(text, created_at) values ('revisar backup montado en disco externo', '2026-12-01T00:00:00Z')`)
	rzExec(t, edge, `insert into task(text, created_at) values ('arreglar backup montado que falla', '2026-12-01T00:00:00Z')`)
	if like, err := likeOpen(edge, 20, "backup montado de nuevo"); err != nil || len(like) != 0 {
		t.Errorf("words in 2 of 19 open tasks (over 10%%) still count: %v %v", like, err)
	}

	small := rzDB(t)
	rzExec(t, small, `insert into task(text, created_at) values ('rewrite the board page cards', '2026-12-01T00:00:00Z')`)
	rzExec(t, small, `insert into task(text, created_at) values ('rewrite the board page header', '2026-12-01T00:00:00Z')`)
	if like, err := likeOpen(small, 2, "rewrite the board page header"); err != nil || len(like) != 1 {
		t.Errorf("on a two-task board the alike pair is lost: %v %v", like, err)
	}
}
