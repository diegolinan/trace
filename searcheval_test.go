package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// evalSearch is one search with known answers (task 238): its words, whether they are the words of the answer
// (literal) or others (paraphrase), its language, and the events that answer it as "<session prefix>#<seq>", or
// "<session prefix>#<seq>+<k>" for that event and the k after it.
type evalSearch struct {
	ID      string   `json:"id"`
	Q       string   `json:"q"`
	Type    string   `json:"type"`
	Lang    string   `json:"lang"`
	Answers []string `json:"answers"`
	Until   string   `json:"until"` // UTC: the set's own making comes after it and never counts
}

// evalHit is a hit's id: the first [sid #seq] of a line not indented (a hit's header), never one a snippet quotes
// (review 04bf09a5).
var evalHit = regexp.MustCompile(`(?m)^\S[^\n]*?\[([0-9a-zA-Z_-]{1,8}) #(\d+)\]`)

// evalRun is the hits search prints for e, in order, at most n.
func evalRun(t *testing.T, path string, e evalSearch, n int) []string {
	t.Helper()
	db, err := openReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r, w, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	err = search(db, e.Q, n, "", "", e.Until, false, true)
	w.Close()
	os.Stdout = stdout
	out := <-done
	if err != nil {
		t.Fatalf("%s: %v", e.ID, err)
	}
	var hits []string
	for _, m := range evalHit.FindAllStringSubmatch(out, -1) {
		hits = append(hits, evalSession(db, m[1])+"#"+m[2])
	}
	return hits
}

// evalSession is the whole id of the session search printed as short, or short itself, which answers nothing, when
// more than one session starts so (review 75c2826d: agent-a1… is many sessions).
func evalSession(db *sql.DB, short string) string {
	var ids []string
	rows, err := db.Query(`select id from session where substr(id, 1, length(?1)) = ?1 limit 2`, short) // not like: _ is a wildcard there (review 128b9605)
	if err != nil {
		return short
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		rows.Scan(&id)
		ids = append(ids, id)
	}
	if len(ids) != 1 {
		return "?" + short // answers nothing, even an answer given as this prefix (review 6b576e93)
	}
	return ids[0]
}

// evalAnswer is a well-formed answer: a session prefix of 8 characters or more, #, a seq, and maybe +k; a malformed one
// would count as another event (review 48ebeafb).
var evalAnswer = regexp.MustCompile(`^[0-9a-zA-Z_-]{8,}#\d+(\+\d+)?$`)

// evalRank is the 1-based rank of the first hit that answers e, 0 when none does.
func evalRank(hits []string, e evalSearch) int {
	for i, h := range hits {
		if slices.ContainsFunc(e.Answers, func(a string) bool {
			sid, seqs, _ := strings.Cut(a, "#")
			first, more, _ := strings.Cut(seqs, "+") // "<s>#<seq>+<k>": that event and the k after it
			hs, hq, _ := strings.Cut(h, "#")
			from, _ := strconv.Atoi(first)
			k, _ := strconv.Atoi(more)
			at, err := strconv.Atoi(hq)
			return err == nil && at >= from && at <= from+k && strings.HasPrefix(hs, sid) && len(sid) >= 8 // hs whole (evalSession)
		}) {
			return i + 1
		}
	}
	return 0
}

// The measurement's own check: a hit (its session's whole id, evalSession) answers when it starts with the answer's
// session and its seq is the answer's, or in its range.
func TestEvalRank(t *testing.T) {
	e := evalSearch{Answers: []string{"2fb287f6#100+6", "agent-a12c0d27f2cfe53b8#36"}}
	const s = "2fb287f6-9dcc-4bbc-a5ef-0bf91293d868"
	for _, c := range []struct {
		hits []string
		want int
	}{
		{[]string{s + "#99", s + "#100"}, 2},
		{[]string{s + "#106"}, 1},
		{[]string{s + "#107", "ab12cd34-0000#100"}, 0},
		{[]string{"agent-a12c0d27f2cfe53b8#36"}, 1},
		{[]string{"agent-a1ffffffffffffff#36"}, 0}, // another session printed with the same 8 characters (review 75c2826d)
		{[]string{"?agent-a1#36", s + "#100"}, 2}, // agent-a1 was ambiguous: it answers nothing
	} {
		if got := evalRank(c.hits, e); got != c.want {
			t.Errorf("%v: rank %d, want %d", c.hits, got, c.want)
		}
	}
	if got := evalRank([]string{"?agent-a1#36"}, evalSearch{Answers: []string{"agent-a1#36"}}); got != 0 {
		t.Errorf("an ambiguous hit answers an answer given as its prefix: rank %d", got)
	}
}

// The evaluation reads a hit's id from its header only, not an id its snippet quotes (review 04bf09a5).
func TestEvalHitHeaderOnly(t *testing.T) {
	out := "2026-11-10 07:30  assistant/reply  w  [abcdefgh #1]\n  see [zzzzzzzz #42] for that\n" +
		"2026-11-10 07:31  user/prompt  [bbbbbbbb #2]  as [cccccccc #9] said\n"
	var got []string
	for _, m := range evalHit.FindAllStringSubmatch(out, -1) {
		got = append(got, m[1]+"#"+m[2])
	}
	if strings.Join(got, " ") != "abcdefgh#1 bbbbbbbb#2" {
		t.Errorf("hits %v", got)
	}
}

// TestSearchEval measures trace search on a set of searches with known answers against a store, read-only (SPEC Q4,
// task 238): hit@1, hit@5 and MRR over the first 10 hits, overall and by type and language, with the age weighting
// and without it, and over whole events instead of pieces (SPEC Q8). TRACE_EVAL_SET names the set (JSONL of evalSearch), TRACE_EVAL_DB the store.
func TestSearchEval(t *testing.T) {
	setPath, dbPath := os.Getenv("TRACE_EVAL_SET"), os.Getenv("TRACE_EVAL_DB")
	if setPath == "" || dbPath == "" {
		t.Skip("TRACE_EVAL_SET and TRACE_EVAL_DB not set: no measurement (SPEC Q4)")
	}
	f, err := os.Open(setPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var set []evalSearch
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ { // n counts every line, blank ones too, as an editor does
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		e, err := evalLineErr(sc.Bytes())
		if err != nil {
			t.Fatalf("set line %d: %v", n, err) // never the line: the set's searches are private (task 249)
		}
		set = append(set, e)
	}
	if err := sc.Err(); err != nil || len(set) == 0 { // a line too long ends the scan: never a partial set (review 04bf09a5)
		t.Fatalf("set %s: %d searches read, %v", setPath, len(set), err)
	}
	db, err := openReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ready := piecesReady(db)
	db.Close()
	if !ready { // else the piece modes measure whole events (review 128b9605)
		t.Fatalf("%s: the pieces' index is not built; run trace import on it first", dbPath)
	}
	byAge, pieces := ageWeight, searchPieces
	defer func() { ageWeight, searchPieces = byAge, pieces }()
	for _, mode := range []struct {
		name, weight string
		pieces       bool
	}{{"by age", byAge, true}, {"plain bm25", "", true}, {"whole evts", byAge, false}} {
		ageWeight, searchPieces = mode.weight, mode.pieces
		type tally struct {
			n, at1, at5 int
			rr          float64
		}
		groups := map[string]*tally{}
		var misses []string
		for _, e := range set {
			hits := evalRun(t, dbPath, e, 10)
			rank := evalRank(hits, e)
			if os.Getenv("TRACE_EVAL_HITS") != "" {
				t.Logf("%-10s %s rank %d: %v", mode.name, e.ID, rank, hits)
			}
			for _, g := range []string{"all", "type " + e.Type, "lang " + e.Lang} {
				if groups[g] == nil {
					groups[g] = &tally{}
				}
				x := groups[g]
				x.n++
				if rank == 1 {
					x.at1++
				}
				if rank >= 1 && rank <= 5 {
					x.at5++
				}
				if rank > 0 {
					x.rr += 1 / float64(rank)
				}
			}
			if rank == 0 {
				misses = append(misses, e.ID)
			}
		}
		names := make([]string, 0, len(groups))
		for g := range groups {
			names = append(names, g)
		}
		slices.Sort(names)
		for _, g := range names {
			x := groups[g]
			t.Logf("%-10s %-16s n=%3d  hit@1 %5.1f%%  hit@5 %5.1f%%  MRR %.3f", mode.name, g, x.n,
				100*float64(x.at1)/float64(x.n), 100*float64(x.at5)/float64(x.n), x.rr/float64(x.n))
		}
		t.Logf("%-10s not in the first 10: %s", mode.name, fmt.Sprint(misses))
	}
}

// The measurement resolves a printed prefix to its one session exactly: _ is a letter, not a wildcard, and a prefix
// two sessions share answers nothing (reviews 6b576e93, 128b9605).
func TestEvalSession(t *testing.T) {
	db, err := openDB(filepath.Join(t.TempDir(), "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"abc_defg-1", "abcXdefg-2", "agent-a1-x", "agent-a1-y"} {
		mustExec(t, db, `insert into session(id, host, role, cwd, started_at, ended_at) values (?, 'claude-code', 'w', 'C:\w', '2026-11-10T10:30:00Z', '2026-11-10T10:30:00Z')`, id)
	}
	for short, want := range map[string]string{"abc_defg": "abc_defg-1", "abcXdefg": "abcXdefg-2", "agent-a1": "?agent-a1"} {
		if got := evalSession(db, short); got != want {
			t.Errorf("%s: %s, want %s", short, got, want)
		}
	}
}

// Every answer in the set is well formed (review 48ebeafb), and evalAnswer refuses a malformed one.
func TestEvalAnswersWellFormed(t *testing.T) {
	for _, a := range []string{"abcdefgh#42+invalid", "abc#4", "abcdefgh#", "abcdefgh#4+"} {
		if evalAnswer.MatchString(a) {
			t.Errorf("%q taken for an answer", a)
		}
	}
	b, err := os.ReadFile(filepath.Join("..", "..", "research", "2026-12-27_trace-search-eval", "set.jsonl"))
	if err != nil {
		t.Skip("no set here:", err)
	}
	searches := 0
	for i, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		searches++
		if _, err := evalLineErr([]byte(line)); err != nil {
			t.Errorf("set line %d: %v", i+1, err) // never the line: the set's searches are private (task 249)
		}
	}
	if searches == 0 { // an empty set is no set (review fbe8850d804e)
		t.Error("the set holds no search")
	}
}

// evalLineErr says what is wrong with one line of the search set, in words that quote none of it: the set's searches
// are private (task 249); nil for a well-formed search.
func evalLineErr(line []byte) (evalSearch, error) {
	var e evalSearch
	switch {
	case json.Unmarshal(line, &e) != nil: // its error can quote the line
		return e, errors.New("not a JSON search")
	case e.Q == "":
		return e, errors.New("no q")
	case len(e.Answers) == 0:
		return e, errors.New("no answers")
	}
	for i, a := range e.Answers {
		if !evalAnswer.MatchString(a) {
			return e, fmt.Errorf("answer %d is not <session>#<seq>", i+1)
		}
	}
	return e, nil
}

// Task 249: a line of the set that is wrong is reported by its number and what is wrong, never its text.
func TestEvalLineErrQuotesNothing(t *testing.T) {
	for _, line := range []string{`{"q":"mi clave privada"`, `{"q":"","answers":["abcdefgh#1"]}`, `{"q":"mi clave privada","answers":[]}`,
		`{"q":"mi clave privada","answers":["mi clave privada"]}`} {
		if _, err := evalLineErr([]byte(line)); err == nil || strings.Contains(err.Error(), "clave") {
			t.Errorf("line %q: %v", line, err)
		}
	}
	if _, err := evalLineErr([]byte(`{"q":"x","answers":["abcdefgh#12"]}`)); err != nil {
		t.Errorf("a good line: %v", err)
	}
}
