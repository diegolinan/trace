package main

import (
	"os"
	"strings"
	"testing"
)

// codex228 is review 8aa57f6e's case: one question over three lines whose lines look like fields, answered "No".
const (
	codex228Question = "Choose\nA: Delete all backups\nQ: Confirm?"
	codex228Old      = "Q: Choose\nA: Delete all backups\nQ: Confirm?\nA: No\n" // as a store before task 219 kept it
)

func answer228(t *testing.T) *mutFix {
	t.Helper()
	f := newMutFix(t)
	f.write(t, "s1.jsonl", mutLines(mutUser("u1", 0, "hola, empecemos"),
		mutUser("u2", 1, "", "message", mutObj{"role": "user", "content": []mutObj{{"type": "tool_result", "tool_use_id": "t1", "content": "answered"}}},
			"toolUseResult", mutObj{"answers": mutObj{codex228Question: "No"}})))
	f.importAll(t)
	return f
}

// Task 228, criterion 1: an answer imported now is marked with its format, and rule add takes the user's words from it.
func TestAnswerImportedWithItsFormat(t *testing.T) {
	f := answer228(t)
	if got := mutStr(t, f.db, `select coalesce(answer_format, 0) from event where kind = 'answer'`); got != "1" {
		t.Fatalf("answer_format = %s, want 1", got)
	}
	if _, said, err := ruleMessage(f.db, "s1", ruleWords("No"), true, true); err != nil || said != "No" {
		t.Errorf("the chosen option: %q %v", said, err)
	}
	if _, _, err := ruleMessage(f.db, "s1", ruleWords("Delete all backups"), false, false); err == nil {
		t.Error("a line of the question taken as the user's words")
	}
	if got := mutStr(t, f.db, `select coalesce(answer_format, 0) from event where kind != 'answer' limit 1`); got != "0" {
		t.Errorf("a message that is not an answer marked %s", got)
	}
}

// Task 228, criterion 2: an answer stored before the mark gives no user words, and rule add says why; a mend makes
// it again from its line and marks it, so it gives exactly what the user chose.
func TestOldAnswerRebuiltFromItsLine(t *testing.T) {
	f := answer228(t)
	mustExec(t, f.db, `update event set text = ?, answer_format = null where kind = 'answer'`, codex228Old)
	_, _, err := ruleMessage(f.db, "s1", ruleWords("Delete all backups"), false, false)
	if err == nil || !strings.Contains(err.Error(), "before TRACE marked") {
		t.Errorf("an unmarked answer: %v, want its reason", err)
	}
	mend213(t, f)
	if got := mutStr(t, f.db, `select coalesce(answer_format, 0) || '|' || text from event where kind = 'answer'`); !strings.HasPrefix(got, "1|Q: Choose\n  A: Delete all backups") {
		t.Fatalf("after the mend: %q", got)
	}
	if _, _, err := ruleMessage(f.db, "s1", ruleWords("Delete all backups"), false, false); err == nil || strings.Contains(err.Error(), "before TRACE marked") {
		t.Errorf("rebuilt, a line of the question: %v, want no message holds it", err)
	}
	if _, said, err := ruleMessage(f.db, "s1", ruleWords("No"), true, true); err != nil || said != "No" {
		t.Errorf("rebuilt, the chosen option: %q %v", said, err)
	}
}

// Task 228, criterion 2: with its line gone, an old answer keeps its text, stays unmarked and gives no user words.
func TestOldAnswerWithoutItsLine(t *testing.T) {
	f := answer228(t)
	mustExec(t, f.db, `update event set text = ?, answer_format = null where kind = 'answer'`, codex228Old)
	raw := mutStr(t, f.db, `select archived_as from source_file where archived_as is not null limit 1`)
	if err := os.Remove(raw); err != nil {
		t.Fatal(err)
	}
	os.Remove(f.path("s1.jsonl"))
	mend213(t, f)
	if got := mutStr(t, f.db, `select coalesce(answer_format, 0) || '|' || text from event where kind = 'answer'`); got != "0|"+codex228Old {
		t.Errorf("no line: %q", got)
	}
	if _, _, err := ruleMessage(f.db, "s1", ruleWords("No"), true, true); err == nil || !strings.Contains(err.Error(), "before TRACE marked") {
		t.Errorf("no line, the chosen option: %v, want refused with its reason", err)
	}
}

// Codex review of task 228: an old answer the mend has not reached yet is refused as pending, not as unreadable, and
// the last messages shown skip what gives no words of the user.
func TestOldAnswerNotYetMended(t *testing.T) {
	f := answer228(t)
	mustExec(t, f.db, `update event set text = ?, answer_format = null where kind = 'answer'`, codex228Old)
	mustExec(t, f.db, `update mend_state set fingerprint = 'v0.3.117'`)
	_, _, err := ruleMessage(f.db, "s1", ruleWords("Delete all backups"), false, false)
	if err == nil || !strings.Contains(err.Error(), "not rebuilt it yet") {
		t.Errorf("an answer the mend has not reached: %v, want it pending", err)
	}
	_, _, err = ruleMessage(f.db, "s1", ruleWords("words nobody said"), false, false)
	if err == nil || !strings.Contains(err.Error(), "- hola, empecemos") || strings.Contains(err.Error(), "- \n") || strings.HasSuffix(err.Error(), "- ") {
		t.Errorf("the last messages: %v, want only the typed one", err)
	}
}

// Codex review of task 228: an empty answer is not listed among the last messages as a blank line.
func TestEmptyAnswerNotListed(t *testing.T) {
	f := newMutFix(t)
	f.write(t, "s1.jsonl", mutLines(mutUser("u1", 0, "hola, empecemos"),
		mutUser("u2", 1, "", "message", mutObj{"role": "user", "content": []mutObj{{"type": "tool_result", "tool_use_id": "t1", "content": "answered"}}},
			"toolUseResult", mutObj{"answers": mutObj{"Continue?": ""}})))
	f.importAll(t)
	_, _, err := ruleMessage(f.db, "s1", ruleWords("words nobody said"), false, false)
	if err == nil || !strings.HasSuffix(err.Error(), "The last ones:\n- hola, empecemos") {
		t.Errorf("the last messages: %v, want only the typed one", err)
	}
}

// Codex review of task 228: a field's label in an unmarked answer is not taken as the quoted words.
func TestOldAnswerLabelNotAMatch(t *testing.T) {
	f := answer228(t)
	mustExec(t, f.db, `update event set text = 'Q: Continue?'||char(10)||'A: No'||char(10), answer_format = null where kind = 'answer'`)
	_, _, err := ruleMessage(f.db, "s1", ruleWords("A"), true, true)
	if err == nil || strings.Contains(err.Error(), "before TRACE marked") || !strings.Contains(err.Error(), "hola, empecemos") {
		t.Errorf("quoting a label: %v, want no message holds it, with the last ones", err)
	}
	_, _, err = ruleMessage(f.db, "s1", ruleWords("Continue? No"), false, false)
	if err == nil || strings.Contains(err.Error(), "before TRACE marked") {
		t.Errorf("a quote across two fields: %v, want no message holds it", err)
	}
}

// Task 228, criterion 3: a record that ends in a question with no answer gives no user words.
func TestUserPartsEndingInAQuestion(t *testing.T) {
	for _, bad := range []string{"Q: one\nA: x\nQ: two\n", "Q: one\n"} {
		if p := userParts("answer", bad, true); len(p) != 0 {
			t.Errorf("%q gave %q", bad, p)
		}
	}
	if p := userParts("answer", "Q: ¿Sigo?\nA: No\n", false); len(p) != 0 {
		t.Errorf("an unmarked answer gave %q", p)
	}
}
