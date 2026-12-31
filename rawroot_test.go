package main

import (
	"os"
	"path/filepath"
	"testing"
)

// archive is archiveFrom with the transcript opened from path, as the tests name it.
func archive(raw *os.Root, dst, path string, s span, size int64, keep func([]byte) []byte) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return archiveFrom(raw, dst, f, s, size, keep)
}

// rawAt opens path's folder as the raw folder's root, as an import does, and returns it with path's name in it.
func rawAt(t *testing.T, path string) (*os.Root, string) {
	t.Helper()
	r, err := openRaw(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r, filepath.Base(path)
}
