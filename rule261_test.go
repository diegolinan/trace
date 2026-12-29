package main

import (
	"strings"
	"testing"
	"time"
)

// Task 261 (a case of 2026-12-29): a word with signs glued to it, an ª or º among them, is the same word as without
// them: ª and º count as letters, so the trim of a word's ends stopped there and "TENEMOS!ª!!!" never matched.
func TestQuoteMatchesAWordWithOrdinalSignsGlued(t *testing.T) {
	msg := "hagamoslo en youtube entonces como el otro dia. REUTILICEMOS LO QUE YA TENEMOS!ª!!!!!!!!!!"
	for _, quote := range []string{
		"hagamoslo en youtube entonces como el otro dia. REUTILICEMOS LO QUE YA TENEMOS!",
		"REUTILICEMOS LO QUE YA TENEMOS",
		"lo que ya tenemos!ª!!!!!!!!!!",
	} {
		if got := quoteIn(msg, ruleWords(quote)); got == "" {
			t.Errorf("%q not found in %q", quote, msg)
		}
	}
	if got := quoteIn("ya lo tenemos!!ª!º!", ruleWords("lo tenemos")); got != "lo tenemos!!ª!º!" {
		t.Errorf("signs mixed with º: %q", got)
	}
}

// Task 261: an ordinal quoted as the message spells it still matches.
func TestQuoteMatchesOrdinals(t *testing.T) {
	msg := "la 1ª versión y el 2º intento quedaron bien"
	for _, quote := range []string{"la 1ª versión", "el 2º intento quedaron"} {
		if got := quoteIn(msg, ruleWords(quote)); got == "" {
			t.Errorf("%q not found in %q", quote, msg)
		}
	}
}

// Codex review 41af47dcf4cde3e9: an ordinal is not its number: with both in the message, the quote finds its own.
func TestQuoteTellsAnOrdinalFromItsNumber(t *testing.T) {
	msg := "usar la 1 versión, usar la 1ª versión!!"
	if got := quoteIn(msg, ruleWords("usar la 1ª versión")); got != "usar la 1ª versión!!" {
		t.Errorf("quote of the ordinal matched %q", got)
	}
	if got := quoteIn(msg, ruleWords("usar la 1 versión")); got != "usar la 1 versión," {
		t.Errorf("quote of the number matched %q", got)
	}
}

// Codex review 1e69ae0a9af50134: the dotted ordinals of Spanish spelling (1.ª, 2.º) are not their numbers either.
func TestQuoteTellsADottedOrdinalFromItsNumber(t *testing.T) {
	msg := "usar la 1 versión, usar la 1.ª versión y el 2.º intento"
	if got := quoteIn(msg, ruleWords("usar la 1.ª versión")); got != "usar la 1.ª versión" {
		t.Errorf("quote of the dotted ordinal matched %q", got)
	}
	if got := quoteIn(msg, ruleWords("el 2.º intento")); got != "el 2.º intento" {
		t.Errorf("quote of 2.º matched %q", got)
	}
}

// Codex review bd31eebce37f3e0f: an abbreviation with an ordinal sign (N.º) is not its letter: an ending ª or º is
// trimmed only after a sign, as in "TENEMOS!ª!!!".
func TestQuoteTellsAnAbbreviationFromItsLetter(t *testing.T) {
	msg := "usar el N 5, usar el N.º 5"
	if got := quoteIn(msg, ruleWords("usar el N.º 5")); got != "usar el N.º 5" {
		t.Errorf("quote of N.º matched %q", got)
	}
}

// Codex review 492d191c5a2989b4: a leading ª or º stays as before task 261: ºC is not C.
func TestQuoteTellsADegreeUnitFromItsLetter(t *testing.T) {
	msg := "medir en C, medir en ºC"
	if got := quoteIn(msg, ruleWords("medir en ºC")); got != "medir en ºC" {
		t.Errorf("quote of ºC matched %q", got)
	}
}

// Codex review 2c42b1f7b6adb1fa: a lone ª or º is a word, as before task 261.
func TestQuoteKeepsALoneOrdinalSign(t *testing.T) {
	msg := "usar el símbolo aquí, usar el símbolo º aquí"
	if got := quoteIn(msg, ruleWords("usar el símbolo º aquí")); got != "usar el símbolo º aquí" {
		t.Errorf("quote with a lone º matched %q", got)
	}
}

// Codex review 235b49460abf03d1: only the Shift slip (! or ? then ª/º) goes; "1º/ª" is not "1º".
func TestQuoteKeepsAnOrdinalPair(t *testing.T) {
	msg := "usar 1º después, usar 1º/ª después" // same words around both: a wrong fold picks the first (review d5f844d5dd690dff)
	if got := quoteIn(msg, ruleWords("usar 1º/ª después")); got != "usar 1º/ª después" {
		t.Errorf("quote of 1º/ª matched %q", got)
	}
}

// Review d5f844d5dd690dff: a long run of "!ª" folds in linear time.
func TestFoldOfALongSlipRunIsQuick(t *testing.T) {
	w := "a" + strings.Repeat("!ª", 100000)
	start := time.Now()
	if got := ruleFold(w); got != "a" {
		t.Errorf("fold = %q", got)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("fold took %v", d)
	}
}
