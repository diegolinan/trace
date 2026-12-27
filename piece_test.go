package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// pieceStore is a store with one session whose agent replies are texts, in order.
func pieceStore(t *testing.T, texts ...string) string {
	t.Helper()
	root := t.TempDir()
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	const ts = "2026-11-10T10:30:00.000Z"
	mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values ('pppppppp-1', 'claude-code', 'project:w', 'C:\w', ?, ?)`, ts, ts)
	for i, text := range texts {
		mustExec(t, db, `insert into event(session_id, seq, ts, speaker, kind, text) values ('pppppppp-1', ?, ?, 'assistant', 'reply', ?)`, i+1, ts, text)
	}
	return root
}

// lorem is n characters of words that match nothing searched here.
func lorem(n int) string { return strings.Repeat("lorem ipsum ", n/12+1)[:n] }

// SPEC Q8 (task 246): an event is indexed in pieces of 1,200 characters, 150 shared with the next, which follow it
// when it is written, changed or deleted; a word cut at a piece's end is whole in the next; an event shows once.
func TestPiecesFollowTheEvent(t *testing.T) {
	long := lorem(1190) + " boundaryword " + lorem(900) + " kumquat " + lorem(400) + " kumquat " + lorem(480)
	root := pieceStore(t, long, "a short kumquat reply")
	path := filepath.Join(root, "trace", "trace.db")
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := mutStr(t, db, `select count(*) from event_piece`); n != "4" { // about 3,000 characters: at 0, 1,050 and 2,100; and the short one
		t.Errorf("pieces: %s, want 4", n)
	}
	db.Close()
	out, _ := traceOut(t, root, 0, "search", "boundaryword")
	if !strings.Contains(out, "[pppppppp #1]") {
		t.Errorf("a word across a piece's end:\n%s", out)
	}
	out, _ = traceOut(t, root, 0, "search", "-oneline", "kumquat")
	if strings.Count(out, "[pppppppp #1]") != 1 || strings.Count(out, "[pppppppp #2]") != 1 {
		t.Errorf("each event once:\n%s", out)
	}
	db, _ = openDB(path)
	mustExec(t, db, `update event set text = 'now a persimmon' where seq = 1`)
	mustExec(t, db, `delete from event where seq = 2`)
	if n := mutStr(t, db, `select count(*) from event_piece`); n != "1" {
		t.Errorf("pieces after a change and a delete: %s, want 1", n)
	}
	db.Close()
	if out, _ = traceOut(t, root, 0, "search", "kumquat"); !strings.Contains(out, "not found") {
		t.Errorf("an old word stays searchable:\n%s", out)
	}
	if out, _ = traceOut(t, root, 0, "search", "persimmon"); !strings.Contains(out, "[pppppppp #1]") {
		t.Errorf("the new text:\n%s", out)
	}
}

// SPEC Q8 (review 04bf09a5): the pieces rank, the whole event decides what is found: words far apart in one event
// still find it, after an event with them close; a word cut at a piece's end finds nothing by its first part.
func TestPiecesRankButTheEventMatches(t *testing.T) {
	root := pieceStore(t, "alphaword "+lorem(2000)+" omegaword", "alphaword and omegaword close", lorem(1194)+" kumquatberry "+lorem(300),
		"kumqu as a word") // a word hit, so search stops before its exact-substring try, which finds #3 by design
	out, _ := traceOut(t, root, 0, "search", "-oneline", "alphaword", "omegaword")
	if i, j := strings.Index(out, "[pppppppp #2]"), strings.Index(out, "[pppppppp #1]"); i < 0 || j < 0 || i > j {
		t.Errorf("both events, the close one first:\n%s", out)
	}
	if out, _ = traceOut(t, root, 0, "search", "-oneline", "kumqu"); strings.Contains(out, "[pppppppp #3]") {
		t.Errorf("found by a cut word's first part:\n%s", out)
	}
}

// SPEC Q8 (review 04bf09a5): with no event holding every word, the any-word search still finds each event with one,
// a word cut at a piece's end ("zingo" of "zingoberry") adding none; and the date and speaker filters apply to the
// pieces' search as to the whole events': an every-word hit outside them gives way to the any-word ones inside.
func TestPiecesAnyWordAndFilters(t *testing.T) {
	root := pieceStore(t, lorem(1194)+" zingoberry zebra "+lorem(300), "a zebra here", "pear and plum", "pear alone", "plum alone")
	out, _ := traceOut(t, root, 0, "search", "-oneline", "zingo", "zebra")
	if !strings.Contains(out, "best partial") || !strings.Contains(out, "[pppppppp #1]") || !strings.Contains(out, "[pppppppp #2]") {
		t.Errorf("any word:\n%s", out)
	}
	db, _ := openDB(filepath.Join(root, "trace", "trace.db"))
	mustExec(t, db, `update event set ts = '2026-11-01T10:00:00.000Z' where seq = 3`)            // every word, too early
	mustExec(t, db, `update event set speaker = 'user', kind = 'prompt' where seq = 5`)           // another speaker
	db.Close()
	out, _ = traceOut(t, root, 0, "search", "-oneline", "-since", "2026-11-05", "-until", "2026-11-20", "-who", "assistant", "pear", "plum")
	if !strings.Contains(out, "best partial") || !strings.Contains(out, "[pppppppp #4]") || strings.Contains(out, "[pppppppp #3]") ||
		strings.Contains(out, "[pppppppp #5]") {
		t.Errorf("filters:\n%s", out)
	}
}

// SPEC Q8: a store from before has no pieces: search reads the whole-event index until the pieces of every older
// event are built, a batch at a time, and then the pieces.
func TestPiecesBuiltForAnOldStore(t *testing.T) {
	root := pieceStore(t, lorem(3000)+" kumquat", "another kumquat")
	path := filepath.Join(root, "trace", "trace.db")
	db, _ := openDB(path)
	mustExec(t, db, `delete from event_piece`) // as a store written before them
	mustExec(t, db, `update mend_state set cursor = 0, top = (select max(id) from event) where scope = 'piece'`)
	if piecesReady(db) {
		t.Fatal("ready with no pieces")
	}
	db.Close()
	if out, _ := traceOut(t, root, 0, "search", "-oneline", "kumquat"); strings.Count(out, "[pppppppp #") != 2 {
		t.Fatalf("before the pieces, the whole-event index:\n%s", out)
	}
	db, _ = openDB(path)
	defer db.Close()
	if err := buildPieces(db, 1, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if !piecesReady(db) || mutStr(t, db, `select count(*) from event_piece`) != "4" {
		t.Errorf("after building: ready %v, %s pieces", piecesReady(db), mutStr(t, db, `select count(*) from event_piece`))
	}
	if err := buildPieces(db, 1, func() bool { return false }); err != nil || mutStr(t, db, `select count(*) from event_piece`) != "4" {
		t.Errorf("built twice: %v, %s pieces", err, mutStr(t, db, `select count(*) from event_piece`))
	}
}

// SPEC Q2, Q6 (review 7f26b562): a search by time alone keeps -oneline: each event on one line.
func TestTimeOnlySearchOneline(t *testing.T) {
	root := pieceStore(t, "first reply\nwith a second line", "second reply")
	out, _ := traceOut(t, root, 0, "search", "-oneline", "-since", "2026-11-01", "-until", "2026-11-20")
	lines := 0
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.Contains(l, "[pppppppp #") {
			lines++
			if !strings.Contains(l, "reply") {
				t.Errorf("a hit's text not on its line: %q", l)
			}
		}
	}
	if lines != 2 {
		t.Errorf("%d hit lines, want 2:\n%s", lines, out)
	}
}

// SPEC Q6 (review 75c2826d): -oneline's 120 bytes keep the matched word, not only the words before it.
func TestOnelineKeepsTheMatch(t *testing.T) {
	root := pieceStore(t, strings.Repeat("abcdefghij ", 15)+"kumquat and more")
	out, _ := traceOut(t, root, 0, "search", "-oneline", "kumquat")
	if !strings.Contains(out, "»kumquat«") {
		t.Errorf("the match left out:\n%s", out)
	}
}
