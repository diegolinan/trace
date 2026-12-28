package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Every write under the raw folder goes through one os.Root opened at it (SPEC I8a, task 237): a folder below it
// swapped for a link to somewhere else, even between a check and a write, cannot take a copy, a temporary file, a
// folder or a rename outside it. The raw folder itself may be a link, on purpose: the root is opened through it. Inside
// the folder a link to another of its folders is still followed (os.Root keeps writes in, not in place): an accepted
// residual (SPEC I8a). The leaf is never followed (openLeaf).

// openRaw opens the raw folder dir as a root, making it first when it is missing (a first import).
func openRaw(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// rawRel is path relative to the raw folder dir, refused when it is not below it.
func rawRel(dir, path string) (string, error) {
	rel, err := filepath.Rel(dir, path)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is not under the raw folder %s", path, dir)
	}
	return rel, nil
}

// beforeRawWrite runs after a copy's folders are checked and before it is written: tests swap a folder there.
var beforeRawWrite = func(rel string) {}

// writeWholeIn writes r to rel under root through a temporary file of a new short name made exclusively (a link
// already there is not written through), renamed over rel at the end, so rel is never left half-written and a link at
// rel is replaced, not its target. A failure leaves no temporary file.
func writeWholeIn(root *os.Root, rel string, r io.Reader) error {
	dir := filepath.Dir(rel)
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	beforeRawWrite(rel)
	b := make([]byte, 8)
	rand.Read(b)
	tmp := filepath.Join(dir, ".trace-"+hex.EncodeToString(b)+".tmp") // 64 random bits: a name taken fails O_EXCL, never written through
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // private, as os.CreateTemp made it (review 165f8474)
	if err != nil {
		return err
	}
	defer root.Remove(tmp) // gone after the rename; left only by a failure
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, rel)
}

// countReader counts the bytes read through it.
type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// sameCopy says whether rel under root is already a plain single-link file of size: a read through openLeaf, so a
// link or a hard link of that size is never taken for the copy (Codex review of task 227).
func sameCopy(root *os.Root, rel string, size int64) bool {
	f, err := openLeaf(root, rel, os.O_RDONLY)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	return err == nil && st.Size() == size
}
