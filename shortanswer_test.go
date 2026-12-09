package main

import (
	"strings"
	"testing"
)

// SPEC D1b: a quote of 1 or 2 words is taken only as the user's whole message and with the agent's -text, which is
// shown apart from the quote and named as the agent's.
func TestShortAnswerRecordedWithTheAgentsReading(t *testing.T) {
	root := tkRoot(t, mutLines(
		mutUser("u1", 0, "mirá, sí, eso lo vemos después"),
		mutUser("u2", 1, "Sí"),
		mutUser("u3", 2, "sí, pero otro día"),
	))
	refused := func(why string, args ...string) {
		t.Helper()
		if out, errOut, code := rdRun(t, root, append([]string{"rule", "add"}, args...)...); code == 0 {
			t.Errorf("%s: accepted: %s", why, out)
		} else if !strings.Contains(errOut, "nothing stored") {
			t.Errorf("%s: %q", why, errOut)
		}
	}
	refused("short quote without -text", "-quote", "sí")
	refused("short quote inside a longer message", "-quote", "eso lo", "-text", "verlo después")
	refused("-text over 200 characters", "-quote", "sí", "-text", strings.Repeat("x", 201))
	reading := "Arreglar ahora el mínimo de 3 palabras de rule add"
	if out := tkTrace(t, root, "rule", "add", "-decision", "-quote", "sí", "-text", reading); !strings.Contains(out, `rule 1 recorded: "Sí"`) {
		t.Fatalf("short answer: %q", out)
	}
	db := tkStore(t, root)
	if got := mutStr(t, db, `select e.text from rule r join event e on e.id = r.event_id where r.id = 1`); got != "Sí" {
		t.Errorf("tied to %q, want the whole message Sí", got)
	}
	shown := `"Sí" (the agent's reading: "` + reading + `")`
	if out := tkTrace(t, root, "rule", "list"); !strings.Contains(out, shown) {
		t.Errorf("rule list: %q", out)
	}
	var b strings.Builder
	if _, _, err := ruleSection(db, &b, "Diego", mutStr(t, db, `select coalesce(role, '') from session limit 1`), ""); err != nil || !strings.Contains(b.String(), shown) {
		t.Errorf("start block (%v): %q", err, b.String())
	}
	if out := tkTrace(t, root, "rule", "add", "-quote", "pero otro día", "-text", "otro día"); !strings.Contains(out, "rule 2 recorded") {
		t.Errorf("-text with a quote of 3 words: %q", out)
	}
	if !strings.Contains(ruleInstruction, "-text") {
		t.Error("the agent is not told how to record a short answer (D9)")
	}
}

// SPEC D1b: a -text over 200 characters is refused with its length and how much to cut, counted in characters, not
// bytes, so the agent shortens it once.
func TestTextTooLongSaysByHowMuch(t *testing.T) {
	root := tkRoot(t, mutLines(mutUser("u1", 0, "el número final siempre lo voy a poner yo")))
	text := strings.Repeat("ó", 214)
	_, errOut, code := rdRun(t, root, "rule", "add", "-quote", "el número final", "-text", text)
	if code == 0 {
		t.Fatal("a -text of 214 characters was accepted")
	}
	if want := "rule add -text is 214 characters, at most 200: cut 14 or more; nothing stored"; !strings.Contains(errOut, want) {
		t.Errorf("refusal %q, want %q", errOut, want)
	}
	if out := tkTrace(t, root, "rule", "add", "-quote", "el número final", "-text", strings.Repeat("ó", 200)); !strings.Contains(out, "rule 1 recorded") {
		t.Errorf("200 characters with accents: %q", out)
	}
}

// SPEC D1, I12: a quote that only an accepted suggestion holds is refused by saying so, with no older messages to pick
// from instead, so the agent does not tie the decision to a message that does not hold it.
func TestQuoteFromAnAcceptedSuggestionSaysSo(t *testing.T) {
	root := tkRoot(t, mutLines(
		mutUser("u1", 0, "hagamoslo de 10 con los dos que nos interesan"),
		mutUser("u2", 1, "dale, proponele 3 y 3", "promptSource", "suggestion_accepted"),
	))
	_, errOut, code := rdRun(t, root, "rule", "add", "-decision", "-quote", "dale, proponele 3 y 3", "-text", "proponer 3 y 3")
	if code == 0 {
		t.Fatal("a quote from an accepted suggestion was recorded")
	}
	if want := "those words are from a suggestion the model wrote and the user accepted, not from a message the user typed; a suggestion is never recorded as the user's rule, and no other message stands in for it; nothing stored"; !strings.Contains(errOut, want) {
		t.Errorf("refusal %q, want %q", errOut, want)
	}
	if strings.Contains(errOut, "hagamoslo") {
		t.Errorf("the refusal offers an older message in its place: %q", errOut)
	}
	_, errOut, _ = rdRun(t, root, "rule", "add", "-quote", "nada de esto dijo", "-text", "x")
	if !strings.Contains(errOut, "no message of the user in this session holds those words") || !strings.Contains(errOut, "hagamoslo") {
		t.Errorf("a quote nobody wrote: %q", errOut)
	}
}

// SPEC D1: a quote matches the message's words, and a word that is only punctuation ("¡", "¿.", "—") counts on
// neither side; the recorded quote keeps the message's own spelling, signs included.
func TestQuoteSkipsPunctuationOnlyWords(t *testing.T) {
	msg := "Regla: EN CASTELLANO y en los mensajes a gente, en Argentina ya no usamos ni ¡ ni ¿. Hasta en los mails profesionales"
	root := tkRoot(t, mutLines(mutUser("u1", 0, msg)))
	out := tkTrace(t, root, "rule", "add", "-quote", msg)
	if !strings.Contains(out, "rule 1 recorded") || !strings.Contains(out, "ni ¡ ni ¿. Hasta") {
		t.Errorf("the whole message as the quote: %q", out)
	}
}
