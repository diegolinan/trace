package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	tmp, err := stageIn(root, rel, r)
	if err != nil {
		return err
	}
	defer root.Remove(tmp) // gone after the rename; left only by a failure
	return root.Rename(tmp, rel)
}

// writeNewIn writes r to rel under root as writeWholeIn does, but never replaces what is at rel, even a file made
// there after any check: the whole temporary file is linked to rel, which fails if rel exists (task 252). A file there
// with the same bytes is kept as it is; one with other bytes, or a link, is an error naming name. A file system without
// hard links (FAT, exFAT) fails here: a fallback would leave a half-written rel (advise trace-252).
func writeNewIn(root *os.Root, rel, name string, r io.Reader) error {
	tmp, err := stageIn(root, rel, r)
	if err != nil {
		return err
	}
	defer root.Remove(tmp) // gone once linked or refused; left only by a failure
	if err = root.Link(tmp, rel); errors.Is(err, fs.ErrExist) {
		if err = sameBytes(root, tmp, rel); errors.Is(err, errLink) {
			// a second name may be a staging file a killed restore left, or the user's own hard link: nothing proves
			// which, so nothing is removed (Codex reviews 146b2ca9, 06ea799a)
			return fmt.Errorf("%s is already in the raw folder with a second name: %w; if a restore was cut short, remove the .trace-*.tmp file beside it that is the same file, then restore again", name, err)
		}
		if err != nil {
			return fmt.Errorf("%s is already in the raw folder and not replaced: %w", name, err)
		}
	} else if err != nil {
		return err
	}
	return root.Remove(tmp) // checked: left, it would give rel a second link, which TRACE refuses (sameCopy)
}

// sameBytes is nil when rel, opened as a plain file (openLeaf), holds what tmp holds: their SHA-256, streamed, so a
// large file is never held whole.
func sameBytes(root *os.Root, tmp, rel string) error {
	a, err := root.Open(tmp)
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := openLeaf(root, rel, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer b.Close()
	ha, hb := sha256.New(), sha256.New()
	_, erra := io.Copy(ha, a)
	_, errb := io.Copy(hb, b)
	if err := errors.Join(erra, errb); err != nil {
		return err
	}
	if !bytes.Equal(ha.Sum(nil), hb.Sum(nil)) {
		return errors.New("its content differs")
	}
	return nil
}

// stageIn writes r whole to a temporary file of a new short name made exclusively beside rel (a link already there is
// not written through) and returns its name, also on failure, for the caller to remove.
func stageIn(root *os.Root, rel string, r io.Reader) (string, error) {
	dir := filepath.Dir(rel)
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	beforeRawWrite(rel)
	tmp := filepath.Join(dir, ".trace-"+randomName()+".tmp") // 64 random bits: a name taken fails O_EXCL, never written through
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // private, as os.CreateTemp made it (review 165f8474)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, r)
	if err = cmp.Or(err, f.Close()); err != nil {
		root.Remove(tmp)
		return "", err
	}
	return tmp, nil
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
