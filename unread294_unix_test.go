//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Review 4d346b54500725be: a FIFO where an agent's declaration goes is refused at once, not waited on: every session
// start reads the declarations.
func TestPruneDeclarationFIFONotWaitedOn(t *testing.T) {
	prune294(t)
	agents := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "agents")
	os.MkdirAll(agents, 0o755)
	if err := unix.Mkfifo(filepath.Join(agents, "a.md"), 0o644); err != nil {
		t.Skip("no FIFOs here:", err)
	}
	done := make(chan error, 1)
	go func() { _, err := protectedTools(); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a FIFO declaration read as no declaration")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waited on a FIFO declaration")
	}
}
