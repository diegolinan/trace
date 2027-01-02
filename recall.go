package main

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// decidedBefore is, at a prompt the user typed, up to 3 records in force and in scope that share at least 2 words with
// it, those sharing most first, each once between compactions (SPEC D6a).
func decidedBefore(in hookInput, role, host string, store *lazyStore) string {
	said := promptWords(in, host)
	if said == nil {
		return ""
	}
	db := store.open()
	if db == nil {
		return ""
	}
	recs, err := ruleRecords(db, role, in.Cwd)
	if err != nil {
		return ""
	}
	seen := firstShowUntil(store.cutCtx(), db, in)
	var lines []string
	for _, r := range recallHits(readRecords(recs), said) {
		if len(lines) < 3 && seen("rule", r.id) {
			lines = append(lines, ruleLine(db, r))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return fmt.Sprintf("What %s set before about this (recorded; check it before you answer):\n%s", userName(), strings.Join(lines, "\n"))
}

// promptWords are the words of a prompt the user typed, nil when it has fewer than 3 to match on: a short answer
// ("mandalo") brings records about other things (task 326).
func promptWords(in hookInput, host string) map[string]bool {
	if !typedPrompt(in, host) {
		return nil
	}
	if said := recallWords(in.Prompt); len(said) >= 3 {
		return said
	}
	return nil
}

// recallHits are the records whose quote and reading share at least 2 words with said, those sharing most first.
func recallHits(recs []ruleRecord, said map[string]bool) []ruleRecord {
	shared := map[int64]int{}
	var hits []ruleRecord
	for _, r := range recs {
		for w := range recallWords(r.quote + " " + r.reading) {
			if said[w] {
				shared[r.id]++
			}
		}
		if shared[r.id] >= 2 {
			hits = append(hits, r)
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return shared[hits[i].id] > shared[hits[j].id] })
	return hits
}

// recallWords are the words of text that can tie a message to a record: distinct runs of 4 letters or digits or more
// (a year counts, task 327), lowercased, accents
// folded, not a common word.
func recallWords(text string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(foldAccents(strings.ToLower(text)), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(w)) >= 4 && !commonWords[w] {
			out[w] = true
		}
	}
	return out
}

var accentFold = strings.NewReplacer("á", "a", "é", "e", "í", "i", "ó", "o", "ú", "u", "ü", "u", "ñ", "n")

func foldAccents(s string) string { return accentFold.Replace(s) }

// commonWords say nothing of a topic; a match on them alone would bring unrelated records.
var commonWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`para pero como esto esta este estos estas eso esos porque cuando donde desde hasta
		todo toda todos todas algo nada mucho poco otro otra otros otras solo sino entre sobre tambien ahora antes despues
		bien dale hace hacer hacelo tiene tienen tenemos hay haber puede podes podemos quiero queria creo vamos sigo seguir
		cosa cosas tema vez veces aca alla mismo misma ellos ellas nosotros vos usted sus mas menos muy aun ya siempre nunca
		that this with from have what when where which there their they them then than will would should could about
		just like only also into over some more most very your yours does done make made want need`) {
		m[w] = true
	}
	return m
}()
