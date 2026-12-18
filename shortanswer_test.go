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
		mutUser("u3", 1, "sí, pero otro día"),
		mutUser("u2", 2, "Sí"),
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

// SPEC D1b (Diego, #129: "que gane el más nuevo"): the newest message that holds a short quote decides; an older
// message that is the whole quote never stands in for a newer, longer one.
func TestShortQuoteTheNewestMessageDecides(t *testing.T) {
	root := tkRoot(t, mutLines(
		mutUser("u1", 0, "sí"),
		mutUser("u2", 1, "sí, pero el jueves"),
	))
	_, errOut, code := rdRun(t, root, "rule", "add", "-decision", "-quote", "sí", "-text", "x")
	if code == 0 || !strings.Contains(errOut, `the newest message that holds "sí," has 4 words: "sí, pero el jueves"`) {
		t.Errorf("an older whole message stood in for the newer one: %d %q", code, errOut)
	}
}

// SPEC D1b (a real case, with its words made up): a short quote inside a longer message is refused by saying so in the
// first line, with that message's length and start, not by "no message holds those words", which sent the agent into
// a loop waiting for an import.
func TestShortQuoteInsideALongerMessageSaysSo(t *testing.T) {
	msg := "¿Pasamos la reunión del martes al jueves a la tarde? seguramente"
	root := tkRoot(t, mutLines(
		mutUser("u1", 0, "eso lo vemos mañana"),
		mutUser("u2", 1, msg),
	))
	_, errOut, code := rdRun(t, root, "rule", "add", "-decision", "-quote", "seguramente", "-text", "la reunión pasa al jueves")
	if code == 0 {
		t.Fatal("a one-word quote inside a longer message was recorded")
	}
	first := strings.SplitN(strings.TrimPrefix(errOut, "trace: "), "\n", 2)[0]
	want := `a quote of 1 or 2 words is taken only as the user's whole message; the newest message that holds "seguramente" has 11 words: "` + msg + `"; quote 3 or more of its words, or all of it; nothing stored`
	if first != want {
		t.Errorf("first line %q, want %q", first, want)
	}
	if strings.Contains(errOut, "no message of the user") || strings.Contains(errOut, "eso lo vemos") {
		t.Errorf("the refusal says no message holds the words, or lists others: %q", errOut)
	}
	if out := tkTrace(t, root, "rule", "add", "-decision", "-quote", msg, "-text", "la reunión pasa al jueves"); !strings.Contains(out, "rule 1 recorded") {
		t.Errorf("the whole message, as the refusal says: %q", out)
	}
	_, errOut, _ = rdRun(t, root, "rule", "add", "-quote", "jamás", "-text", "x")
	if !strings.Contains(errOut, "no message of the user in this session holds those words") {
		t.Errorf("a short quote no message holds: %q", errOut)
	}
	// only an accepted suggestion holds it: quoting more would not help, so the suggestion refusal stands (I12)
	root = tkRoot(t, mutLines(mutUser("u1", 0, "dale, pasala al jueves", "promptSource", "suggestion_accepted")))
	if _, errOut, code := rdRun(t, root, "rule", "add", "-quote", "jueves", "-text", "x"); code == 0 || !strings.Contains(errOut, "those words are from a suggestion") {
		t.Errorf("a short quote only a suggestion holds: %d %q", code, errOut)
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
	_, errOut, code := rdRun(t, root, "rule", "add", "-quote", "dale, proponele 3 y 3", "-text", "proponer 3 y 3")
	if code == 0 {
		t.Fatal("a rule from an accepted suggestion was recorded")
	}
	if want := "those words are from a suggestion the model wrote and the user accepted, not from a message the user typed; a suggestion is never recorded as the user's rule (as a decision, with -decision, it is), and no other message stands in for it; nothing stored"; !strings.Contains(errOut, want) {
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

// SPEC D1, I12: when the newest message holding the quote is an accepted suggestion, an older typed message with the
// same words never stands in for it (relay-store, 2026-12-10: "si, dale" tied to a "Si, dale" of two days before).
func TestNewerSuggestionIsNotTiedToAnOlderTypedMessage(t *testing.T) {
	root := tkRoot(t, mutLines(
		mutUser("u1", 0, "Si, dale"),
		mutUser("u2", 1, "si, dale", "promptSource", "suggestion_accepted"),
	))
	if _, errOut, code := rdRun(t, root, "rule", "add", "-quote", "si, dale", "-text", "el Periodista lee Facebook"); code == 0 || !strings.Contains(errOut, "those words are from a suggestion the model wrote") {
		t.Errorf("a rule tied to the older typed message instead of refusing the newer suggestion: %d %q", code, errOut)
	}
}

// SPEC D1, I12 (Diego, 2026-12-10: "nono, hacelo asi", TRACE #95): a decision may come from a suggestion the user
// accepted, the newest that holds the words, and its record says so; a rule never does.
func TestDecisionFromAnAcceptedSuggestion(t *testing.T) {
	root := tkRoot(t, mutLines(
		mutUser("u1", 0, "Si, dale"),
		mutUser("u2", 1, "si, dale", "promptSource", "suggestion_accepted"),
	))
	if out := tkTrace(t, root, "rule", "add", "-decision", "-quote", "si, dale", "-text", "el Periodista lee Facebook"); !strings.Contains(out, "rule 1 recorded") {
		t.Fatalf("a decision from an accepted suggestion: %q", out)
	}
	db := tkStore(t, root)
	if got := mutStr(t, db, `select reading from rule`); got != "el Periodista lee Facebook (sent by accepting a suggestion)" {
		t.Errorf("the record does not say it came from a suggestion: %q", got)
	}
	if got := mutStr(t, db, `select e.kind || ':' || e.text from rule r join event e on e.id = r.event_id`); got != "suggestion:si, dale" {
		t.Errorf("tied to %q, not the newest message, the suggestion", got)
	}
	// relay-store, 2026-12-10: 10 of 11 such decisions were recorded but missing from rule list
	if list := tkTrace(t, root, "rule", "list", "-all"); !strings.Contains(list, "(sent by accepting a suggestion)") {
		t.Errorf("rule list leaves out a decision from a suggestion: %q", list)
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
