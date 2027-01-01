package main

import (
	"strings"
	"testing"
)

// Task 269: rule list -text keeps the records holding every word, in the quote, the agent's reading or the about,
// case and accents aside; -all adds those out of force; none matching says so.
func TestRuleListText(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "la publicación va por la rosa"), "la Publicación va por la rosa", false, "2026-11-10T08:02:00Z", "")
	ruleRow(t, db, ruleEvent(t, db, "old", 2, "2026-11-10T08:03:00Z", "si, dale"), "si, dale", true, "2026-11-10T08:04:00Z", "")
	rzExec(t, db, `update rule set reading = 'Publicar con la revisión de Codex' where id = 2`)
	ruleRow(t, db, ruleEvent(t, db, "old", 3, "2026-11-10T08:05:00Z", "publicacion vieja"), "publicacion vieja", false, "2026-11-10T08:06:00Z", "2026-11-11T08:00:00Z")
	ruleRow(t, db, ruleEvent(t, db, "old", 4, "2026-11-10T08:07:00Z", "otra cosa"), "otra cosa", false, "2026-11-10T08:08:00Z", "")
	rzExec(t, db, `update rule set about = 'publish\.sh' where id = 4`)
	list := func(text string, all bool) string {
		var w strings.Builder
		if err := ruleList(db, opts{text: text, all: all}, &w); err != nil {
			t.Fatal(err)
		}
		return w.String()
	}
	has := func(out string, ids ...string) bool {
		n := 0
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if line != "" {
				n++
			}
		}
		for _, id := range ids {
			if !strings.Contains(out, id+" ") {
				return false
			}
		}
		return n == len(ids)
	}
	for _, c := range []struct {
		text string
		all  bool
		want []string
	}{
		{"PUBLICACION", false, []string{"#1"}},      // case and accents aside
		{"publicación rosa", false, []string{"#1"}}, // every word
		{"publicación codex", false, nil},           // no record holds both
		{"revision CODEX", false, []string{"#2"}},   // in the agent's reading
		{"publish", false, []string{"#4"}},          // in the about
		{"publicacion", true, []string{"#1", "#3"}}, // -all adds the one out of force
		{"publica", false, []string{"#1", "#2"}},    // a term is part of a word (Publicación, Publicar), as task list -text (advise trace-269b)
		{"icaci", false, []string{"#1"}},            // inside a word too
	} {
		got := list(c.text, c.all)
		if c.want == nil {
			if strings.TrimSpace(got) != "No rules or decisions match." {
				t.Errorf("%q: %q, want the no-match line", c.text, got)
			}
			continue
		}
		if !has(got, c.want...) {
			t.Errorf("%q (all %v):\n%s\nwant %v", c.text, c.all, got, c.want)
		}
	}
	if got := list("", false); !has(got, "#1", "#2", "#4") {
		t.Errorf("no -text lists every record in force:\n%s", got)
	}
}

// Review 872ec524c0a6cc4a: -text looks at the about as shown, so a secret hidden there is not found by its pieces.
func TestRuleListTextSeesNoSecret(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "push con token"), "push con token", false, "2026-11-10T08:02:00Z", "")
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	rzExec(t, db, `update rule set about = 'push '||? where id = 1`, secret)
	var w strings.Builder
	if err := ruleList(db, opts{text: secret[:12]}, &w); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(w.String()) != "No rules or decisions match." {
		t.Errorf("a piece of a hidden secret matched: %q", w.String())
	}
}

// Review da1c758f7c1b70e9: an accent written as a mark after its letter is aside too, in the record and in the words.
func TestRuleListTextDecomposedAccents(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "publicacio\u0301n"), "la publicacio\u0301n", false, "2026-11-10T08:02:00Z", "")
	for _, text := range []string{"publicacion", "publicación", "PUBLICACIO\u0301N"} {
		var w strings.Builder
		if err := ruleList(db, opts{text: text}, &w); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.String(), "#1 ") {
			t.Errorf("%q: %q", text, w.String())
		}
	}
}

// Review 68b44428615b0f40: accents beyond Spanish are aside too, precomposed and decomposed alike.
func TestRuleListTextLatinAccents(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "révision française"), "révision française", false, "2026-11-10T08:02:00Z", "")
	ruleRow(t, db, ruleEvent(t, db, "old", 2, "2026-11-10T08:03:00Z", "garc\u0327on"), "garc\u0327on Łódź", false, "2026-11-10T08:04:00Z", "")
	for text, id := range map[string]string{"revision francaise": "#1 ", "FRANÇAISE": "#1 ", "garcon łodz": "#2 ", "garçon": "#2 "} { // ł has no decomposition: it stays, as in search
		var w strings.Builder
		if err := ruleList(db, opts{text: text}, &w); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.String(), id) {
			t.Errorf("%q: %q, want %s", text, w.String(), id)
		}
	}
}

// Review db6e703d84c0589f: a letter with several marks outside Latin Extended-A (ệ) is aside too, as the index does.
func TestRuleListTextVietnamese(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "Việt Nam"), "Việt Nam", false, "2026-11-10T08:02:00Z", "")
	ruleRow(t, db, ruleEvent(t, db, "old", 2, "2026-11-10T08:03:00Z", "Vie\u0323\u0302t"), "Vie\u0323\u0302t", false, "2026-11-10T08:04:00Z", "")
	var w strings.Builder
	if err := ruleList(db, opts{text: "viet"}, &w); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.String(), "#1 ") || !strings.Contains(w.String(), "#2 ") {
		t.Errorf("viet: %q, want both spellings", w.String())
	}
}

// Review 07392f3daea86070: beyond Latin too, a precomposed accent and its decomposed spelling match alike.
func TestRuleListTextGreek(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "κάθε"), "κάθε", false, "2026-11-10T08:02:00Z", "")
	ruleRow(t, db, ruleEvent(t, db, "old", 2, "2026-11-10T08:03:00Z", "κα\u0301θε"), "κα\u0301θε", false, "2026-11-10T08:04:00Z", "")
	for _, text := range []string{"καθε", "κάθε"} {
		var w strings.Builder
		if err := ruleList(db, opts{text: text}, &w); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.String(), "#1 ") || !strings.Contains(w.String(), "#2 ") {
			t.Errorf("%q: %q, want both spellings", text, w.String())
		}
	}
}

// Review a0184818fead1866: case is aside by full folding, a final sigma and ß included.
func TestRuleListTextCaseFolding(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "κόσμος"), "κόσμος", false, "2026-11-10T08:02:00Z", "")
	ruleRow(t, db, ruleEvent(t, db, "old", 2, "2026-11-10T08:03:00Z", "Straße"), "die Straße", false, "2026-11-10T08:04:00Z", "")
	for text, id := range map[string]string{"ΚΟΣΜΟΣ": "#1 ", "STRASSE": "#2 ", "straße": "#2 "} {
		var w strings.Builder
		if err := ruleList(db, opts{text: text}, &w); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.String(), id) {
			t.Errorf("%q: %q, want %s", text, w.String(), id)
		}
	}
}

// Review 6fa6ead78515948f: a syllable is not split into letters, so 가 does not find 각.
func TestRuleListTextHangul(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "각"), "각", false, "2026-11-10T08:02:00Z", "")
	var w strings.Builder
	if err := ruleList(db, opts{text: "가"}, &w); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(w.String()) != "No rules or decisions match." {
		t.Errorf("가 found 각: %q", w.String())
	}
	w.Reset()
	if err := ruleList(db, opts{text: "각"}, &w); err != nil || !strings.Contains(w.String(), "#1 ") {
		t.Errorf("각: %q %v", w.String(), err)
	}
}

// Review 2fe56bc791638b49: a script's vowel sign is no accent, so कल does not find कुल.
func TestRuleListTextVowelSigns(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "कुल"), "कुल", false, "2026-11-10T08:02:00Z", "")
	var w strings.Builder
	if err := ruleList(db, opts{text: "कल"}, &w); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(w.String()) != "No rules or decisions match." {
		t.Errorf("कल found कुल: %q", w.String())
	}
}

// Review dc8fe7c552b1b618: a mark on a symbol is no accent (≠ is not =), and terms that fold to nothing match nothing.
func TestRuleListTextSymbolsAndEmptyTerms(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "x=y"), "x=y", false, "2026-11-10T08:02:00Z", "")
	ruleRow(t, db, ruleEvent(t, db, "old", 2, "2026-11-10T08:03:00Z", "x≠y"), "x≠y", false, "2026-11-10T08:04:00Z", "")
	for text, want := range map[string]string{"x≠y": "#2 ", "x=y": "#1 "} {
		var w strings.Builder
		if err := ruleList(db, opts{text: text}, &w); err != nil {
			t.Fatal(err)
		}
		if got := w.String(); !strings.Contains(got, want) || strings.Count(got, "\n") != 1 {
			t.Errorf("%q: %q, want only %s", text, got, want)
		}
	}
	var w strings.Builder
	if err := ruleList(db, opts{text: "\u0301"}, &w); err != nil || strings.TrimSpace(w.String()) != "No rules or decisions match." {
		t.Errorf("a lone mark: %q %v", w.String(), err)
	}
}

// Review d5f83f9e8e9ab613: a vector's arrow is meaning, not an accent; search's folding keeps ǽ apart from æ.
func TestRuleListTextVectorAndPlain(t *testing.T) {
	rzNoRoles(t)
	db := ruleBlockStore(t, t.TempDir(), 0, 0, 0)
	ruleRow(t, db, ruleEvent(t, db, "old", 1, "2026-11-10T08:01:00Z", "x\u20d7=y"), "x\u20d7=y", false, "2026-11-10T08:02:00Z", "")
	var w strings.Builder
	if err := ruleList(db, opts{text: "x=y"}, &w); err != nil || strings.TrimSpace(w.String()) != "No rules or decisions match." {
		t.Errorf("x=y found a vector: %q %v", w.String(), err)
	}
	if plain("ǽ") == plain("æ") || plain("Việt") != "viet" || plain("čas") != "cas" {
		t.Errorf("plain: ǽ %q æ %q Việt %q čas %q", plain("ǽ"), plain("æ"), plain("Việt"), plain("čas"))
	}
}

// Publish review trace-c39c36ac46c4-a7f89669771f: canonically equivalent spellings match, whatever order their marks
// are written in.
func TestRuleListTextMarkOrder(t *testing.T) {
	if textFold("α\u0345\u20d7") != textFold("α\u20d7\u0345") {
		t.Errorf("%q and %q fold apart", textFold("α\u0345\u20d7"), textFold("α\u20d7\u0345"))
	}
}
