package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// SPEC E7: help, -h, -help and --help print the command list a bare trace prints, to stdout with exit 0, even with a
// broken config.json; the list names task help.
func TestHelpCommand(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "trace"), 0o755)
	os.WriteFile(filepath.Join(root, "trace", "config.json"), []byte("{not json"), 0o644)
	for _, arg := range []string{"help", "-h", "-help", "--help"} {
		out, errOut, code := runTrace(t, root, "", nil, arg)
		if code != 0 || errOut != "" || !strings.Contains(out, "task help") || !strings.Contains(out, "search <words>") {
			t.Errorf("trace %s: exit %d, stdout %q, stderr %q; want exit 0 and the command list, naming task help, on stdout", arg, code, out, errOut)
		}
	}
}
