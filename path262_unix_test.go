//go:build !windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// short262: no 8.3 names off Windows.
func short262(string) string { return "" }

// Review 4e987f793ddd53ba: a FIFO named like a rollout in this import's Codex folder is never opened to see whether it
// is one, by the walk's check or by the Codex reader: no import blocks on it.
func TestFifoNamedLikeARolloutNeverBlocks(t *testing.T) {
	_, db, _ := setup(t)
	home := filepath.Join(t.TempDir(), "home")
	os.MkdirAll(filepath.Join(home, "sessions"), 0o755)
	fifo := filepath.Join(home, "sessions", "rollout-fifo.jsonl")
	if err := unix.Mkfifo(fifo, 0o644); err != nil {
		t.Skip(err)
	}
	done := make(chan bool, 2)
	im := &importer{db: db, codexHome: home}
	go func() { _, own := im.ownRollout(fifo); done <- own }()
	go func() { im.importCodex(fifo); done <- false }()
	for range 2 {
		select {
		case own := <-done:
			if own {
				t.Error("a FIFO was taken as a rollout")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("opening a FIFO named like a rollout blocked")
		}
	}
}

// Review 7869fa094faa9343: the open itself never waits on a FIFO, so one swapped in after a file was looked at does
// not block the import either: it is refused.
func TestOpenRolloutNeverWaitsOnAFifo(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "rollout-swapped.jsonl")
	if err := unix.Mkfifo(fifo, 0o644); err != nil {
		t.Skip(err)
	}
	done := make(chan error, 1)
	go func() {
		rc, err := openRollout(fifo)
		if err == nil {
			rc.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO was opened as a rollout")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("opening a FIFO as a rollout blocked")
	}
}

// Review 5142a2ae5da1e882: a rollout folder linked to the volume root is kept: it is not inside itself.
func TestRolloutFolderAtTheVolumeRootIsKept(t *testing.T) {
	home := t.TempDir()
	if err := os.Symlink("/", filepath.Join(home, "sessions")); err != nil {
		t.Fatal(err)
	}
	if roots, _ := rolloutRoots(home); len(roots) == 0 || roots[0] != "/" {
		t.Errorf("rolloutRoots = %v, want / first", roots)
	}
}

// Review 5142a2ae5da1e882: archived_sessions linked inside a sessions folder that cannot be listed (search but no read
// permission) is walked on its own: its rollouts are listed, once.
func TestNestedRolloutFolderInsideAnUnlistableOne(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root lists any folder")
	}
	home := filepath.Join(t.TempDir(), "home")
	inner := filepath.Join(home, "sessions", "archive")
	os.MkdirAll(inner, 0o755)
	os.WriteFile(filepath.Join(inner, "rollout-1.jsonl"), []byte(rolloutText("r262q", home, "NONCE_UNLISTED", 1)), 0o644)
	if err := os.Symlink(inner, filepath.Join(home, "archived_sessions")); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(home, "sessions"), 0o311)
	t.Cleanup(func() { os.Chmod(filepath.Join(home, "sessions"), 0o755) })
	got, err := codexFiles(home)
	if len(got) != 1 {
		t.Errorf("listed %v, want the archived rollout once", got)
	}
	if !errors.Is(err, errUnlisted) { // the folder it could not list is said (task 294)
		t.Errorf("codexFiles error %v, want errUnlisted", err)
	}
}

// Publish review trace-d4bd9fcb4c10-5becaf8ba12c: a rollout folder that is a link loop cannot be resolved: said as a
// folder not listed, the other one still walked.
func TestRolloutFolderLinkLoopIsSaid(t *testing.T) {
	home := t.TempDir()
	os.Symlink(filepath.Join(home, "sessions"), filepath.Join(home, "sessions"))
	os.MkdirAll(filepath.Join(home, "archived_sessions"), 0o755)
	os.WriteFile(filepath.Join(home, "archived_sessions", "rollout-1.jsonl"), []byte(rolloutText("r262lp", home, "NONCE_LOOP", 1)), 0o644)
	got, err := codexFiles(home)
	if !errors.Is(err, errUnlisted) {
		t.Errorf("codexFiles error %v, want errUnlisted", err)
	}
	if len(got) != 1 {
		t.Errorf("listed %v, want the archived rollout", got)
	}
}
