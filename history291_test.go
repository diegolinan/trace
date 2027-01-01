package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 291: a scoped raw copy reads a broken line as the store does (recordSpans), so every record the store keeps
// events from comes back with restore: a record without its session recovered inside a cut record's braces (advise
// trace-264l), two whole records after a cut when the first holds a nested "project" key (advise trace-264k). A valid
// JSON array holding a record (advise trace-264q) is one whole value now, read by neither (advise trace-291b).
func TestScopedCopyRestoresWhatTheStoreKeeps(t *testing.T) {
	rec := func(uuid, sid, text, extra string) string {
		s := `{"type":"user","uuid":"` + uuid + `","timestamp":"2026-11-10T10:00:0` + uuid[1:] + `.000Z",`
		if sid != "" {
			s += `"sessionId":"` + sid + `",`
		}
		return s + extra + `"message":{"role":"user","content":"` + text + `"}}`
	}
	lines := []string{
		rec("u1", "s9", "primero", ""),
		`{"type":"user","message":{"content":"ab` + rec("u2", "", "segundo", ""),
		`garbage` + rec("u3", "s9", "tercero", `"toolUseResult":{"project":"p"},`) + rec("u4", "s9", "cuarto", ""),
		`[` + rec("u5", "s9", "quinto", "") + `]`,
	}
	dir := t.TempDir()
	projects, raw := filepath.Join(dir, "projects"), filepath.Join(dir, "raw")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "s9.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	db := h264DB(t, filepath.Join(dir, "m.db"))
	if err := runImport(db, projects, filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	want := "cuarto | primero | segundo | tercero"
	if got := mutStr(t, db, `select coalesce(group_concat(text, ' | '), '') from (select text from event order by text)`); got != want {
		t.Fatalf("the store holds %q, want %q", got, want)
	}
	if got := h264Restore(t, raw, ""); got != want {
		t.Errorf("restored %q, want what the store holds: %q", got, want)
	}
	if copied := gunzipAll(t, filepath.Join(raw, "acme", "s9.jsonl.gz")); len(copied) != len(strings.Join(lines, "\n")+"\n") {
		t.Errorf("the copy is %d bytes, not the file's: offsets would move for mend", len(copied))
	}
}

// Task 291, criterion 1: on any line built from these pieces, every record the store keeps events from and keepRecord
// accepts is in the copy, at its place; the copy keeps the line's length and no prompt's key.
func TestScopedCopyKeepsEveryRecordTheStoreKeeps(t *testing.T) {
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	rec := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:00.000Z","message":{"role":"user","content":"segundo"}}`
	parts := []string{rec, `{"type":"user","broken":`, `garbage`, `X`, `{"type":"x","child":{"type":"y"}}`, `"str{\"type\":1}"`, `]`, `[`,
		`{"type":"a","b":[{"type":"c"},`, `}`, `{"parentUuid":null,"x":`, `{"display":"d","project":"other",`, `{"content":"ab`}
	for i := range 6000 {
		var b strings.Builder
		for n := i; ; n /= len(parts) {
			b.WriteString(parts[n%len(parts)])
			if n < len(parts) {
				break
			}
		}
		line := []byte(b.String() + "\n")
		out := keep(line)
		if len(out) != len(line) {
			t.Fatalf("%s: copy of %d bytes, line of %d", line, len(out), len(line))
		}
		if bytes.Contains(out, []byte(`"project"`)) || bytes.Contains(out, []byte(`"display"`)) {
			t.Fatalf("%s: the copy kept a prompt's key: %s", line, out)
		}
		rows, spans, _ := recordSpans(line)
		for _, s := range spans {
			r := line[s.at : s.at+s.n]
			if s.row >= 0 && rows[s.row].UUID != "" && rows[s.row].Timestamp != "" && !bytes.Equal(out[s.at:s.at+s.n], r) {
				t.Fatalf("%s: the store keeps %s, the copy left it out: %s", line, r, out)
			}
		}
	}
}

// Review ab26519dc3e75574: past a cut, a record of the session the store reads for more than events (a compaction
// boundary with no time, a title) goes into the copy too; a block nested in a cut record does not.
func TestScopedCopyKeepsSessionRecordsPastACut(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	for _, rec := range []string{
		`{"type":"system","subtype":"compact_boundary","uuid":"u","sessionId":"s"}`,
		`{"type":"custom-title","customTitle":"t","sessionId":"s"}`,
		`{"type":"queue-operation","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9"}`, // review 9f9ebe719def1fbf P2
	} {
		if out := string(keep([]byte(`garbage` + rec + "\n"))); strings.TrimSpace(out) != rec {
			t.Errorf("copy %q, want %s", out, rec)
		}
	}
	// advise trace-291d: no key tells a block nested in a cut record from a spliced record, so a session record and a
	// nested block with the same identifying fields are both read, by the store and the copy alike: the accepted
	// contract (a nested block may read as a record)
	queue := `{"type":"queue-operation","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9"}`
	nested := `{"type":"user","blocks":[{"type":"text","uuid":"u","timestamp":"2026-11-10T10:00:01.000Z","sessionId":"s9","content":"x"}`
	for _, line := range []string{`garbage` + queue, nested} {
		_, spans, _ := recordSpans([]byte(line + "\n"))
		if out := strings.TrimSpace(string(keep([]byte(line + "\n")))); len(spans) != 1 || out != line[spans[0].at:spans[0].at+spans[0].n] {
			t.Errorf("%s: store reads %d values, copy %q", line, len(spans), out)
		}
	}
}

// Review c5c24c5ba78fa22c, advise trace-291b: a whole value whose fields do not fit a record (a prompt with a numeric
// time) is read past whole, never a cut: what follows it is no recovery; what it nests is its content.
func TestMistypedWholeValues(t *testing.T) {
	keep := h264Keep(t, (&importer{scope: "acme"}).keepLine("claude-code"))
	rec := `{"type":"user","uuid":"u","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s","message":{"role":"user","content":"segundo"}}`
	inScope := `{"display":"keep me","project":"D:\\Work\\acme","sessionId":"s","timestamp":123}`
	foreign := `{"display":"x","project":"other","timestamp":123,"pastedContents":{"1":` + rec + `}}`
	boundary := `{"type":"system","subtype":"compact_boundary"}`
	late := `{"type":"user","isMeta":"yes","timestamp":"2026-11-10T10:00:00.000Z","uuid":"u"}` // its ids after the mistyped field
	for name, c := range map[string]struct {
		line, copy string
		rows       int
	}{
		// advise trace-291j: on a broken line the copy keeps only what the store reads a row of (or nothing from), so a
		// mistyped value, which the store reads no row of, is left out there; a line that is one text is kept whole
		"in-scope prompt, then a record":    {inScope + rec, rec, 1},
		"foreign prompt nesting a record":   {foreign, "", 0},
		"mistyped prompt, then a boundary":  {inScope + boundary, boundary, 1},
		"ids after the mistyped field, cut": {`garbage` + late, "", 0},
		"in-scope prompt alone":             {inScope, inScope, 0},
		// after a cut the walk cannot tell a prompt's start ({"display"), falls inside it, and its keys around what it
		// reads keep everything after the cut out: the guard, failing closed
		"foreign prompt nesting, after a cut": {`garbage` + foreign + rec, "", 0},
		// review fb7436dcd9952e16: a lone string is a key before its colon, not a whole value
		"key as a string, then a nested uuid": {`"pastedContents":[{"type":"text","uuid":"u","content":"secret"}]`, "", 0},
	} {
		line := []byte(c.line + "\n")
		// exact, the padding outside the kept values trimmed (review fecfd963f7a37247 P2)
		if got := strings.TrimSpace(string(keep(line))); got != c.copy {
			t.Errorf("%s: copy %q, want %q", name, got, c.copy)
		}
		if rows, _ := records(line); len(rows) != c.rows {
			t.Errorf("%s: the store reads %d rows, want %d", name, len(rows), c.rows)
		}
	}
}

// Review c5c24c5ba78fa22c P2: a compaction boundary read past a cut with neither uuid nor sessionId counts alike for the
// store and the copy (it counts, advise trace-291d), so the events after it carry the same compaction number in the
// store and after restore.
func TestRecoveredBareBoundaryCountsAlike(t *testing.T) {
	rec := func(uuid, text string) string {
		return `{"type":"user","uuid":"` + uuid + `","timestamp":"2026-11-10T10:00:0` + uuid[1:] + `.000Z","sessionId":"s9","message":{"role":"user","content":"` + text + `"}}`
	}
	lines := rec("u1", "antes") + "\n" + `garbage{"type":"system","subtype":"compact_boundary"}` + "\n" + rec("u2", "despues") + "\n"
	dir := t.TempDir()
	projects, raw := filepath.Join(dir, "projects"), filepath.Join(dir, "raw")
	os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
	os.WriteFile(filepath.Join(projects, "acme", "s9.jsonl"), []byte(lines), 0o644)
	db := h264DB(t, filepath.Join(dir, "m.db"))
	if err := runImport(db, projects, filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
		t.Fatal(err)
	}
	q := `select group_concat(text || ':' || compaction_no, ' ') from (select text, compaction_no from event order by seq)`
	stored := mutStr(t, db, q)
	restored := h264DB(t, filepath.Join(t.TempDir(), "restored.db"))
	if err := runImport(restored, raw, filepath.Join(raw, ".claude", "history.jsonl.gz"), "", "", "", "restore"); err != nil {
		t.Fatal(err)
	}
	if got := mutStr(t, restored, q); got != stored || stored != "antes:0 despues:1" {
		t.Errorf("store %q, restored %q, want both %q", stored, got, "antes:0 despues:1")
	}
}

// Advise trace-291c (reviews f0f1a937717d5238, fecfd963f7a37247, 37d7506cdb1c0b54, b07f7ea66a4b2016): the scope filters
// the copy only. A prompt-shaped record whose project is out of scope, in a scoped transcript, whole or read after a
// cut, is imported like any record (the store is the owner's whole memory) and left out of the copy, so restore from
// that copy lacks it by design.
func TestOutOfScopePromptIsStoredNotCopied(t *testing.T) {
	foreign := `{"type":"user","uuid":"u2","timestamp":"2026-11-10T10:00:01.000Z","sessionId":"s9","project":"other","message":{"role":"user","content":"ajeno"}}`
	own := `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"propio"}}`
	for name, line := range map[string]string{"whole": foreign, "after a cut": `garbage` + foreign} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			projects, raw := filepath.Join(dir, "projects"), filepath.Join(dir, "raw")
			os.MkdirAll(filepath.Join(projects, "acme"), 0o755)
			os.WriteFile(filepath.Join(projects, "acme", "s9.jsonl"), []byte(own+"\n"+line+"\n"), 0o644)
			db := h264DB(t, filepath.Join(dir, "m.db"))
			if err := runImport(db, projects, filepath.Join(dir, "none", "history.jsonl"), "", raw, "acme", "import"); err != nil {
				t.Fatal(err)
			}
			if got := mutStr(t, db, `select group_concat(text, ' | ') from (select text from event order by text)`); got != "ajeno | propio" {
				t.Errorf("the store holds %q, want both", got)
			}
			if got := h264Restore(t, raw, ""); got != "propio" {
				t.Errorf("restored %q, want the in-scope record alone", got)
			}
		})
	}
}

// Review c0bafc21e1661dec P2: an event an earlier version read from inside a whole mistyped value (a record in an
// array) is still found by mend, which falls back to the earlier walk when the line's own walk lacks the stored uuid.
func TestMendFindsEventsTheEarlierWalkRead(t *testing.T) {
	rec := `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"dentro"}}`
	r := &mendRow{path: filepath.Join("projects", "acme", "s9.jsonl")}
	for _, line := range []string{`[` + rec + `]`, `{"display":"x","project":"other",` + rec} { // mistyped; guarded
		if evs := claudeLineEvents([]byte(line+"\n"), r, "u1", 0); len(evs) == 0 {
			t.Errorf("mend lost the event an earlier version read from %s", line)
		}
	}
}

// Review 8b56cc4af3fbb589 P2: when the new walk finds the uuid in another record than the one stored (two records with
// one uuid, the stored one inside an array), mend still takes the record whose event is the stored one.
func TestMendTakesTheStoredRecordOfTwo(t *testing.T) {
	rec := func(text string) string {
		return `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"` + text + `"}}`
	}
	var a row
	json.Unmarshal([]byte(rec("viejo")), &a)
	stored := parseRow(&a, false).events[0]
	r := &mendRow{path: filepath.Join("projects", "acme", "s9.jsonl"), uuid: "u1:0", kind: stored.kind, text: stored.text}
	got, ok := lineEvent([]byte(`[`+rec("viejo")+`]`+rec("nuevo")+"\n"), r, 0)
	if !ok || got.text != stored.text {
		t.Errorf("mend took %q (%v), want the stored %q", got.text, ok, stored.text)
	}
}

// Review 5a158efde932ae57 P1: two records with the stored uuid whose events both match the stored one up to its first
// marker, and differ: mend cannot tell which was stored, so it leaves the event as it is.
func TestMendLeavesAnAmbiguousEvent(t *testing.T) {
	rec := func(text string) string {
		return `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"` + text + `"}}`
	}
	var a row
	json.Unmarshal([]byte(rec("token=abc old")), &a)
	stored := parseRow(&a, false).events[0]
	r := &mendRow{path: filepath.Join("projects", "acme", "s9.jsonl"), uuid: "u1:0", kind: stored.kind,
		text: strings.Replace(stored.text, "abc", "[REDACTED:secret]", 1)}
	if got, ok := lineEvent([]byte(`[`+rec("token=abc old")+`]`+rec("token=public new")+"\n"), r, 0); ok {
		t.Errorf("mend took %q from two records it cannot tell apart", got.text)
	}
	// one candidate, found by both walks, is no ambiguity
	if _, ok := lineEvent([]byte(`garbage`+rec("token=abc old")+"\n"), r, 0); !ok {
		t.Error("mend lost the one record both walks read")
	}
}

// Reviews 37d7506cdb1c0b54, 52cc544f0342d3a3 P2: a line of millions of arrays keeps no span for them (none makes a
// row or goes into a copy), so reading it holds memory in proportion to its records, not its arrays.
func TestManyArraysHoldNoSpans(t *testing.T) {
	line := []byte(strings.Repeat("[]", 1<<20) + "\n")
	if _, spans, _ := recordSpans(line); len(spans) != 0 {
		t.Errorf("%d spans held for arrays", len(spans))
	}
}

// Review 21bf6584a9258cb4 P2: a whole array before the line's first cut is a complete value, not the cut fragment: a
// prompt key inside it does not drop what follows the cut.
func TestWholeArrayBeforeTheCutIsNoFragment(t *testing.T) {
	rec := `{"type":"user","uuid":"u","timestamp":"2026-11-10T10:00:00.000Z","message":{"role":"user","content":"hola"}}`
	if rows, _ := records([]byte(`[{"project":"other"}]garbage` + rec + "\n")); len(rows) != 1 {
		t.Errorf("the store reads %d rows, want the record after the cut", len(rows))
	}
	// after the cut an array is still part of what the key check reads, failing closed
	if rows, _ := records([]byte(`garbage[{"project":"other"}]` + rec + "\n")); len(rows) != 0 {
		t.Errorf("the store reads %d rows past a key in an array after the cut, want none", len(rows))
	}
}

// Review 6cbcfa86bc5e8de3 P2: a whole scalar is read past whole too, so what the array after it nests is its content;
// a string followed by a colon is a key, a cut the key check reads.
func TestWholeScalarsAreNoCut(t *testing.T) {
	rec := `{"type":"user","uuid":"u","timestamp":"2026-11-10T10:00:00.000Z","message":{"role":"user","content":"hola"}}`
	for line, want := range map[string]int{
		`true[` + rec + `]`:  0,
		`12[` + rec + `]`:    0,
		`"s"[` + rec + `]`:   0,
		`"k":[` + rec + `]`:  1, // a key: a cut, recovery goes on inside, no prompt key around
		`"k" :[` + rec + `]`: 1,
	} {
		if rows, _ := records([]byte(line + "\n")); len(rows) != want {
			t.Errorf("%s: the store reads %d rows, want %d", line, len(rows), want)
		}
	}
}

// Review f1600f64c7b41b82 P2: past a whole scalar, a run of millions of nulls makes no row and keeps no span (a null is
// never a record), as the walk before 291 held nothing for them, stopping at the scalar.
func TestManyNullsHoldNoRows(t *testing.T) {
	line := []byte("true" + strings.Repeat(" null", 1<<20) + "\n")
	if rows, spans, _ := recordSpans(line); len(rows) != 0 || len(spans) != 0 {
		t.Errorf("%d rows and %d spans held for nulls", len(rows), len(spans))
	}
}

// Advise trace-291f: a scoped copy left out the stored record (out of scope) and kept two in-scope ones with its uuid,
// the first unrelated, the later matching only up to a marker: mend takes no later record, so it leaves the event.
func TestMendTakesNoLaterRecord(t *testing.T) {
	rec := func(text string) string {
		return `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"` + text + `"}}`
	}
	var a row
	json.Unmarshal([]byte(rec("token=abc old")), &a)
	stored := parseRow(&a, false).events[0]
	r := &mendRow{path: filepath.Join("projects", "acme", "s9.jsonl"), uuid: "u1:0", kind: stored.kind,
		text: strings.Replace(stored.text, "abc", "[REDACTED:secret]", 1)}
	copied := strings.Repeat(" ", len(rec("token=abc old"))) + rec("unrelated") + rec("token=public new")
	for _, line := range []string{copied, "garbage" + copied} {
		if got, ok := lineEvent([]byte(line+"\n"), r, 0); ok && r.sameAs(got) {
			t.Errorf("mend took %q, a later record", got.text)
		}
	}
}

// Publish review trace-cbe86841b13e-e398fe4df963 P2: past a whole value that fails on its type, the walk reads on
// only at a record's start, as the walk before 291 did past any bad piece: a run of values that start no record
// (empty objects, objects with no known field) makes no row and keeps no span.
func TestValuesPastAMistypedOneStartNoRecord(t *testing.T) {
	for _, v := range []string{"{}", `{"a":1}`} {
		line := []byte("true" + strings.Repeat(v, 1<<18) + "\n")
		if rows, spans, _ := recordSpans(line); len(rows) != 0 || len(spans) != 0 {
			t.Errorf("%s: %d rows and %d spans held", v, len(rows), len(spans))
		}
	}
	rec := `{"type":"user","uuid":"u","timestamp":"2026-11-10T10:00:00.000Z","message":{"role":"user","content":"hola"}}`
	// a record at a record start after them is read; one in another key order is not, as before 291 (advise
	// trace-291j, reverting review 0bca466757bc142b's admission)
	uuidFirst := `{"uuid":"u2","type":"user","timestamp":"2026-11-10T10:00:01.000Z","message":{"role":"user","content":"chau"}}`
	if rows, _ := records([]byte(`true{}` + rec + `true` + uuidFirst + "\n")); len(rows) != 1 {
		t.Errorf("the records after them: %d rows, want 1", len(rows))
	}
}

// Review 7a6afdd789721c73: past a mistyped value, a whole prompt object is no record yet a value: the copy judges it
// (kept when its project is in scope) and the key check reads past it, so a record read after a cut stays.
func TestPromptPastAMistypedValueIsAValue(t *testing.T) {
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	prompt := `{"display":"hola","project":"/work/acme"}`
	if out := strings.TrimSpace(string(keep([]byte(`true` + prompt + "\n")))); out != prompt {
		t.Errorf("copy %q, want the in-scope prompt", out)
	}
	rec := `{"type":"user","uuid":"u","timestamp":"2026-11-10T10:00:00.000Z","message":{"role":"user","content":"hola"}}`
	if rows, _ := records([]byte(`broken` + rec + `true{"display":"other"}` + "\n")); len(rows) != 1 {
		t.Errorf("the store reads %d rows, want the record before the prompt", len(rows))
	}
}

// Review 9a4dc19a1bfe44d0, advise trace-291j: past a mistyped value an object at a record start, its type even null,
// is a record, as before 291: the store reads it and the copy keeps it; one whose type comes later is neither.
func TestTypedObjectPastAMistypedValueIsARecord(t *testing.T) {
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	for v, want := range map[string]int{`{"type":null,"content":"keep me"}`: 1, `{"content":"keep me","type":""}`: 0} {
		kept := v
		if want == 0 {
			kept = ""
		}
		if out := strings.TrimSpace(string(keep([]byte(`true` + v + "\n")))); out != kept {
			t.Errorf("copy %q, want %q", out, kept)
		}
		if rows, _ := records([]byte(`true` + v + "\n")); len(rows) != want {
			t.Errorf("%s: the store reads %d rows, want %d", v, len(rows), want)
		}
	}
}

// Review 174371b003a0f198: past a mistyped value an object naming a parent is a record (recordStart's other key), so
// its session metadata still reaches the store.
func TestParentObjectPastAMistypedValueIsARecord(t *testing.T) {
	v := `{"parentUuid":"p","timestamp":"2026-11-10T12:00:00.000Z","gitBranch":"feature"}`
	if rows, _ := records([]byte(`true` + v + "\n")); len(rows) != 1 || rows[0].GitBranch != "feature" {
		t.Errorf("the store reads %d rows, want the parent's", len(rows))
	}
}

// Publish review trace-cbe86841b13e-b907376ce57f: a prompt key whose opening quote closes the string read whole before
// the cut still counts; a line that is only a null makes no row; mend takes only a record the import stores (one with
// a timestamp).
func TestPublishReview291(t *testing.T) {
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	line := `"abc"project":"other","blocks":[{"type":"text","content":"secret"}]`
	if out := strings.TrimSpace(string(keep([]byte(line + "\n")))); strings.Contains(out, "secret") {
		t.Errorf("copy %q kept a foreign prompt's block", out)
	}
	if rows, _ := records([]byte("null\n")); len(rows) != 0 {
		t.Errorf("a null line makes %d rows", len(rows))
	}
	if _, bad := records([]byte("\vnull\n")); bad == 0 { // a blank JSON does not allow (review 882d1270931f0988)
		t.Error("a vertical tab before a null read as a clean line")
	}
	rec := func(ts, text string) string {
		return `{"type":"user","uuid":"u1","timestamp":"` + ts + `","sessionId":"s9","message":{"role":"user","content":"` + text + `"}}`
	}
	var a row
	json.Unmarshal([]byte(rec("2026-11-10T10:00:00.000Z", "token=abc kept")), &a)
	stored := parseRow(&a, false).events[0]
	r := &mendRow{path: filepath.Join("projects", "acme", "s9.jsonl"), uuid: "u1:0", kind: stored.kind,
		text: strings.Replace(stored.text, "abc", "[REDACTED:secret]", 1)}
	got, ok := lineEvent([]byte(rec("", "token=other")+rec("2026-11-10T10:00:00.000Z", "token=abc kept")+"\n"), r, 0)
	if !ok || got.text != stored.text {
		t.Errorf("mend took %q (%v), want the stored record's %q", got.text, ok, stored.text)
	}
}

// Review 94848307992eb159: mend skips a record with the uuid that makes no event at that place (a title), as the
// import stored the event from the record after it.
func TestMendSkipsARecordWithNoSuchEvent(t *testing.T) {
	user := `{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","message":{"role":"user","content":"hola"}}`
	var a row
	json.Unmarshal([]byte(user), &a)
	stored := parseRow(&a, false).events[0]
	r := &mendRow{path: filepath.Join("projects", "acme", "s9.jsonl"), uuid: "u1:0", kind: stored.kind, text: stored.text}
	title := `{"type":"ai-title","uuid":"u1","timestamp":"2026-11-10T10:00:00.000Z","sessionId":"s9","aiTitle":"t"}`
	if got, ok := lineEvent([]byte(title+user+"\n"), r, 0); !ok || got.text != stored.text {
		t.Errorf("mend took %q (%v), want %q", got.text, ok, stored.text)
	}
}

// Publish reviews trace-cbe86841b13e-0e9929ac0233, -8557b6a602ce P2, advise trace-291j: past a mistyped value no
// value off a record start makes a row, a record with a uuid alone included, so none opens a run of values.
func TestPastAMistypedValueToTheLineEnd(t *testing.T) {
	for _, line := range []string{`true{"uuid":"u"}` + strings.Repeat("{}", 1<<18), `true` + strings.Repeat(`{"uuid":"u"}`, 1<<17)} {
		if rows, spans, _ := recordSpans([]byte(line + "\n")); len(rows) != 0 || len(spans) != 0 {
			t.Errorf("%.20s: %d rows and %d spans", line, len(rows), len(spans))
		}
	}
}

// Publish review trace-cbe86841b13e-a52f2c527715: a value that decodes to an empty row (no field the store reads, no
// type or parent key) makes no row and keeps no span anywhere on a line, the store reading nothing from it; session
// metadata after a record read past a mistyped value is read, as before 291.
func TestInertValuesHoldNothing(t *testing.T) {
	for _, line := range []string{`garbage{"type":"x"}` + strings.Repeat("{}", 1<<18), `{"type":"x"}garbage{"type":"x"}` + strings.Repeat(`{"a":1}`, 1<<17)} {
		if rows, spans, _ := recordSpans([]byte(line + "\n")); len(rows) > 2 || len(spans) > 2 {
			t.Errorf("%.30s: %d rows and %d spans", line, len(rows), len(spans))
		}
	}
	rows, _ := records([]byte(`true{"type":"user","uuid":"u","timestamp":"2026-11-10T10:00:00Z"}{"gitBranch":"feature"}` + "\n"))
	if len(rows) != 2 || rows[1].GitBranch != "feature" {
		t.Errorf("%d rows, want the record and the branch after it", len(rows))
	}
}

// Review 2fa3fd19759de0cd, advises trace-291i, 291j: past a mistyped value a record off a record start (a uuid alone,
// or its type after another key) is not read, as the walk before 291 never reached it, and opens nothing after it.
func TestOnlyATypedRecordOpensTheRest(t *testing.T) {
	line := []byte(`true{"uuid":"u"}` + strings.Repeat(`{"isMeta":true}`, 1<<17) + "\n")
	if rows, spans, _ := recordSpans(line); len(rows) != 0 || len(spans) != 0 {
		t.Errorf("%d rows and %d spans", len(rows), len(spans))
	}
}

func TestReorderedRecordOpensNothing(t *testing.T) {
	line := []byte(`true{"uuid":"u","type":"x"}` + strings.Repeat(`{"isMeta":true}`, 1<<17) + "\n")
	if rows, spans, _ := recordSpans(line); len(rows) != 0 || len(spans) != 0 {
		t.Errorf("%d rows and %d spans", len(rows), len(spans))
	}
}

// Publish review trace-cbe86841b13e-16e7917e4691 P2: a prompt past a mistyped value that the store skips a row of
// (it carries a branch) is left out of the copy, so restore does not read what the import did not.
func TestSkippedPromptRowIsNotCopied(t *testing.T) {
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	line := `true{"display":"hola","project":"/work/acme","gitBranch":"wrong"}`
	if rows, _ := records([]byte(line + "\n")); len(rows) != 0 {
		t.Errorf("the store reads %d rows", len(rows))
	}
	if out := strings.TrimSpace(string(keep([]byte(line + "\n")))); out != "" {
		t.Errorf("copy %q, want nothing the store did not read", out)
	}
}

// Publish review trace-cbe86841b13e-8557b6a602ce P2, advise trace-291j: the copy keeps no mistyped value, so restore,
// reading the copy, never walks past one and reads the branch the import read.
func TestRestoreReadsTheBranchTheImportRead(t *testing.T) {
	keep := (&importer{scope: "acme"}).keepLine("claude-code")
	line := []byte(`{"type":1}{"parentUuid":"p"}{"display":"hello","project":"/work/acme","gitBranch":"feature"}` + "\n")
	branch := func(rows []row) string {
		for _, r := range rows {
			if r.GitBranch != "" {
				return r.GitBranch
			}
		}
		return ""
	}
	// review 99244ab71b131dbd: the branch on the parent itself, which the copy keeps as the store reads it
	for _, line := range [][]byte{line, []byte(`{"type":1}{"parentUuid":"p","gitBranch":"feature"}` + "\n")} {
		stored, _ := records(line)
		restored, _ := records(keep(line))
		if branch(stored) != "feature" || branch(restored) != branch(stored) {
			t.Errorf("%s: import read %q, restore %q", line, branch(stored), branch(restored))
		}
	}
}
