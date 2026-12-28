//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// SPEC I8a (task 237, criterion 2; task 234): a FIFO where a copy goes, or as a tool result, is refused at once,
// with or without a reader: an import never waits on it.
func TestFIFONeverWaitedOn(t *testing.T) {
	for _, reader := range []bool{false, true} {
		dir := t.TempDir()
		fifo := filepath.Join(dir, "s1.jsonl.gz")
		if err := unix.Mkfifo(fifo, 0o644); err != nil {
			t.Skip("no FIFOs here:", err)
		}
		if reader {
			fd, err := unix.Open(fifo, unix.O_RDONLY|unix.O_NONBLOCK, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(fd)
		}
		raw, rel := rawAt(t, fifo)
		for name, open := range map[string]func() error{
			"copy":   func() error { f, err := openLeaf(raw, rel, os.O_WRONLY|os.O_CREATE); closeIf(f); return err },
			"source": func() error { f, err := openLeaf(raw, rel, os.O_RDONLY); closeIf(f); return err },
		} {
			done := make(chan error, 1)
			go func() { done <- open() }()
			select {
			case err := <-done:
				if err == nil {
					t.Errorf("reader %v, %s: a FIFO was opened as a file", reader, name)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("reader %v, %s: waited on a FIFO", reader, name)
			}
		}
	}
}

func closeIf(f *os.File) {
	if f != nil {
		f.Close()
	}
}

// Review 165f8474: a folder swapped for a FIFO where a copy goes is refused at once, not waited on.
func TestFIFOFolderNeverWaitedOn(t *testing.T) {
	dir := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(dir, "p"), 0o644); err != nil {
		t.Skip("no FIFOs here:", err)
	}
	raw, _ := rawAt(t, filepath.Join(dir, "x"))
	done := make(chan error, 1)
	go func() { f, err := openLeaf(raw, filepath.Join("p", "a.txt"), os.O_RDONLY); closeIf(f); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO opened as a folder")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waited on a FIFO folder")
	}
}
