package main

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Task 248 (SPEC Q1): search -n -1 keeps only each hit's fragment once read, not the event's whole text (neither as
// text nor as storage a fragment would alias), and prints every hit as before.
func TestSearchKeepsOnlyFragments(t *testing.T) {
	big := "zebra " + strings.Repeat("filler words go on ", 20000) // ~380 KB each
	events := [][3]string{}
	for range 10 {
		events = append(events, [3]string{"2026-11-10T10:00:00Z", "prompt", big})
	}
	root := searchStore(t, map[string][][3]string{"s1": events})
	db, err := openDB(filepath.Join(root, "trace", "trace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ms runtime.MemStats
	heap := func() uint64 { runtime.GC(); runtime.ReadMemStats(&ms); return ms.HeapAlloc }
	kept, before, during := -1, uint64(0), uint64(0)
	searchKept = func(n int) { kept, during = n, heap() }
	defer func() { searchKept = nil }()
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	before = heap()
	err = search(db, "zebra", -1, "", "", "", true, false)
	os.Stdout = old
	w.Close()
	out := <-done
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, "[s1 #") != 10 || strings.Count(out, "»zebra«") != 10 {
		t.Fatalf("the ten hits are not printed (%d bytes, %d zebra):\n%.2000s", len(out), strings.Count(out, "zebra"), out)
	}
	if kept < 0 || kept > 10*2000 {
		t.Errorf("10 hits of %d bytes keep %d bytes of text once read, want only their fragments", len(big), kept)
	}
	t.Logf("heap before %d, while the hits are held %d", before, during)
	if during > before+uint64(5*len(big)) {
		t.Errorf("the hits hold %d more bytes of heap than before the search: their fragments alias the whole texts", during-before)
	}
}
