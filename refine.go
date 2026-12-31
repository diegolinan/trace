package main

import (
	"database/sql"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode"
)

// Refinement (SPEC T15a, Diego, 2026-12-19, #134 "cada vez que se agrega una tarea se genere un refinement", #135 a
// story is not started until refined): task add answers with what refining the new task needs, and a story lacking
// a criterion of done or its points is held at task start.

// unrefined is what a story lacks before work on it starts: a criterion of done and, for a story, bug or chore, points
// (a spike or an impediment has none, T15). "" for any other level, a reminder (it has a time) or a refined story.
func unrefined(db *sql.DB, id int64) (string, error) {
	var story, needsPoints bool
	var criteria int
	if err := db.QueryRow(`select level = 'story' and due is null, coalesce(kind, 'story') in ('story', 'bug', 'chore') and `+noPointsSQL("points")+`,
		(select count(*) from task_condition c where c.task_id = task.id and c.done_when is not null) from task where id = ?`, id).Scan(&story, &needsPoints, &criteria); err != nil {
		return "", err
	}
	if !story {
		return "", nil
	}
	var lacks []string
	if criteria == 0 {
		lacks = append(lacks, fmt.Sprintf(`no criterion of done (task then %d "<Given / When / Then>", agreed with the user)`, id))
	}
	if needsPoints && story {
		lacks = append(lacks, fmt.Sprintf("no points (task points %d <n>, compared with trace task sizes)", id))
	}
	if len(lacks) == 0 {
		return "", nil
	}
	return "not refined: " + strings.Join(lacks, "; "), nil
}

// noPointsSQL says column holds no size: null, or what a hand-edited store left that is none (text, a blob, 4), which
// the board already shows as "points cannot be read" (task 195).
func noPointsSQL(column string) string {
	return `not coalesce(` + column + ` in (1, 2, 3, 5, 8, 13), 0)`
}

// unrefinedSQL is unrefined as a condition on task t, for task list -ready.
var unrefinedSQL = `(t.level = 'story' and t.due is null and (not exists (select 1 from task_condition r where r.task_id = t.id and r.done_when is not null)
	or (coalesce(t.kind, 'story') in ('story', 'bug', 'chore') and ` + noPointsSQL("t.points") + `)))`

// refine prints the new task's refinement: the open tasks most like it, what a story still lacks, and splitting at 13.
func refine(db *sql.DB, id int64, text string, points int, w io.Writer) error {
	like, err := likeOpen(db, id, text)
	if err != nil {
		return err
	}
	lacks, err := unrefined(db, id)
	if err != nil {
		return err
	}
	if len(like) == 0 && lacks == "" && points < 13 {
		return nil
	}
	fmt.Fprintf(w, "refine task %d now:\n", id)
	if len(like) > 0 {
		fmt.Fprintf(w, "- open tasks like it; the same thing: task link %[1]d <id> duplicates; related: task link %[1]d <id>; needed first: task link <id> %[1]d blocks:\n  %[2]s\n", id, strings.Join(like, "\n  "))
	}
	if lacks != "" {
		fmt.Fprintf(w, "- %s; task start refuses it until then\n", lacks)
	}
	if points >= 13 {
		fmt.Fprintf(w, "- 13 points: split it into smaller stories under the same epic\n")
	}
	return nil
}

// likeOpen is up to three open tasks sharing at least two words of five letters or more with text, most shared first;
// a word held by more than 10% of the other open tasks (and by more than one) does not count.
// shortcut: plain shared words, no stemming or synonyms; use the search index if agents still add duplicates.
func likeOpen(db *sql.DB, id int64, text string) ([]string, error) {
	mine := words(text)
	if len(mine) < 2 {
		return nil, nil
	}
	rows, err := db.Query(`select t.id, cast(t.text as text), `+tagSQL+` from task t left join task p on p.id = t.parent_id where t.closed_at is null and t.id != ?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type hit struct {
		n    int
		line string
	}
	type open struct {
		line  string
		words map[string]bool
	}
	var all []open
	df := map[string]int{} // how many of the other open tasks hold each word
	for rows.Next() {
		var other int64
		var words2 string
		var g taskTag
		if rows.Scan(append([]any{&other, &words2}, g.dest()...)...) != nil {
			continue // a task that cannot be read is no match; never its value
		}
		o := open{fmt.Sprintf("%s: %q", tagged(other, g.String()), clip(words2, 80)), words(words2)}
		for w := range o.words {
			df[w]++
		}
		all = append(all, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// a word in more than 10% of them says nothing (task 198); one only one other task holds always counts, so a
	// small board still matches
	most := max(1, len(all)/10)
	var hits []hit
	for _, o := range all {
		n := 0
		for w := range o.words {
			if mine[w] && df[w] <= most {
				n++
			}
		}
		if n >= 2 {
			hits = append(hits, hit{n, o.line})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].n > hits[j].n })
	var out []string
	for i := 0; i < len(hits) && i < 3; i++ {
		out = append(out, hits[i].line)
	}
	return out, nil
}

// words is the set of a text's words of five letters or more, lower-cased; digits split words, so numbers match nothing.
func words(text string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) }) {
		if len([]rune(w)) >= 5 {
			set[w] = true
		}
	}
	return set
}
