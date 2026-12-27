package main

import (
	"strings"
	"testing"
)

// Task 219 (SPEC D1): in the user's answer to a question with options, each chosen option and each note is a whole
// message of the user; the question is the agent's words.
func TestRuleQuotesAnAnswer(t *testing.T) {
	answer := mutUser("u2", 1, "", "message", mutObj{"role": "user", "content": []mutObj{{"type": "tool_result", "tool_use_id": "t1", "content": "answered"}}},
		"toolUseResult", mutObj{"answers": mutObj{"¿Qué hacemos con la regla de los sábados cuando no hay sesión abierta?": "Volverlo condicional"},
			"annotations": mutObj{"¿Qué hacemos con la regla de los sábados cuando no hay sesión abierta?": mutObj{"notes": "solo si hay algo pendiente"}}})
	root := tkRoot(t, mutLines(mutUser("u1", 0, "mirá, de acá en más trabajamos TDD y SDD, siempre"), answer))
	if out := tkTrace(t, root, "rule", "add", "-decision", "-quote", "Volverlo condicional", "-text", "la regla de los sábados, condicional"); !strings.Contains(out, `rule 1 recorded: "Volverlo condicional"`) {
		t.Errorf("a short option: %q", out)
	}
	if out := tkTrace(t, root, "rule", "add", "-quote", "solo si hay algo pendiente"); !strings.Contains(out, "rule 2 recorded") {
		t.Errorf("a note: %q", out)
	}
	if _, errOut, code := rdRun(t, root, "rule", "add", "-quote", "la regla de los sábados cuando"); code == 0 || !strings.Contains(errOut, "nothing stored") {
		t.Errorf("the question: exit %d %q", code, errOut)
	}
}

// A question or a note over lines whose next line starts as an answer does ("A: ", "Q: ") keeps its lines; and in an
// answer to two questions, a short option that is the whole of its part is whole though another part also holds it.
func TestRuleAnswerOverLines(t *testing.T) {
	answer := mutUser("u2", 1, "", "message", mutObj{"role": "user", "content": []mutObj{{"type": "tool_result", "tool_use_id": "t1", "content": "answered"}}},
		"toolUseResult", mutObj{"answers": mutObj{"Dos caminos:\nA: borrar la regla del sábado\nB: dejarla": "B", "¿Borro?": "No, espera", "¿Sigo?": "No"},
			"annotations": mutObj{"¿Sigo?": mutObj{"notes": "mirá esto:\nQ: ¿y los tests?\nque sigan en verde\nA: sí"}}})
	root := tkRoot(t, mutLines(mutUser("u1", 0, "mirá, de acá en más trabajamos TDD y SDD, siempre"), answer))
	if _, errOut, code := rdRun(t, root, "rule", "add", "-quote", "borrar la regla del sábado"); code == 0 || !strings.Contains(errOut, "nothing stored") {
		t.Errorf("a line of the question: exit %d %q", code, errOut)
	}
	if out := tkTrace(t, root, "rule", "add", "-quote", "que sigan en verde"); !strings.Contains(out, "rule 1 recorded") {
		t.Errorf("a line of a note: %q", out)
	}
	if _, errOut, code := rdRun(t, root, "rule", "add", "-quote", "sí"); code == 0 || !strings.Contains(errOut, "nothing stored") {
		t.Errorf("a short line of a note is not the whole note: exit %d %q", code, errOut)
	}
	if out := tkTrace(t, root, "rule", "add", "-decision", "-quote", "No", "-text", "seguir"); !strings.Contains(out, `rule 2 recorded: "No"`) {
		t.Errorf("a whole short option beside a longer one: %q", out)
	}
}

// An answer stored before task 219's fix, whose lines cannot be told apart, gives the user no words.
func TestUserPartsOldAmbiguousAnswer(t *testing.T) {
	if p := userParts("answer", "Q: Dos caminos:\nA: borrar\nB: dejar\nA: B\n", true); len(p) != 0 {
		t.Errorf("parts of an ambiguous answer: %q", p)
	}
	if p := userParts("answer", "Q: ¿Sigo?\nA: No\nNote: ok\n", true); len(p) != 2 || p[0] != "No" || p[1] != "ok" {
		t.Errorf("parts of a one-line answer: %q", p)
	}
}

// Review 2a2b2911: the parser writes one A: per Q:, then an optional Note:; a record breaking that order (an old one
// whose question had a line starting "A: ") gives no user words, so no rule can quote the question as Diego's.
func TestUserPartsSequence(t *testing.T) {
	for _, bad := range []string{
		"Q: Choose an action\nA: delete all backups\nA: Keep them\n",
		"A: no question\n",
		"Q: one\nNote: a note before any answer\n",
		"Q: one\nA: x\nNote: n\nNote: m\n",
	} {
		if p := userParts("answer", bad, true); len(p) != 0 {
			t.Errorf("%q gave %q", bad, p)
		}
	}
	if p := userParts("answer", "Q: a\nA: x\nQ: b\n  more\nA: y\n  two\nNote: n\n", true); strings.Join(p, "|") != "x|y\ntwo|n" {
		t.Errorf("good record: %q", p)
	}
}
