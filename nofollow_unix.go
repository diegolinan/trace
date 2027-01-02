//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// listedUnfit says a listing must not vouch for a plain file openLeaf would refuse or could not read: on Unix the
// listing is an lstat, so a hard link (more than one link) and a file its owner cannot read are seen without opening
// it (publish review trace-34dff85ff619-25e4434f1aa6, advise trace-260-approach).
func listedUnfit(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return !ok || uint64(st.Nlink) != 1 || fi.Mode().Perm()&0o400 == 0 || int(st.Uid) != os.Geteuid() // another owner's: its read bit is not ours (review 715c9e58bb78e295)
}

// openLeaf opens rel under root with flag (os.O_RDONLY, os.O_WRONLY, os.O_WRONLY|os.O_CREATE), never through a link at rel itself and never
// waiting (task 237): the folder through the root, then the name from that folder's handle with O_NOFOLLOW and
// O_NONBLOCK, so a link swapped in between is refused and a FIFO opens at once or not at all (task 234). The handle
// must be a regular file with one link: cutting a hard link would cut another file (review 8aa57f6e). os.Root's own
// OpenFile follows a link at the leaf that stays inside, even with O_NOFOLLOW (spike, 2026-12-27).
func openLeaf(root *os.Root, rel string, flag int) (*os.File, error) {
	// the folder as a folder, never waiting: one swapped for a FIFO would block a plain open (review 165f8474)
	d, err := root.OpenFile(filepath.Dir(rel), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	write := flag&os.O_WRONLY != 0
	fd, err := unix.Openat(int(d.Fd()), filepath.Base(rel), flag|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600) // private: transcripts (review a6380951)
	switch {
	case errors.Is(err, unix.ELOOP):
		return nil, fmt.Errorf("%s: %w", rel, errLink)
	case errors.Is(err, unix.ENXIO): // a FIFO with no reader
		return nil, fmt.Errorf("%s is not a regular file", rel)
	case err != nil:
		return nil, &os.PathError{Op: "openat", Path: rel, Err: err}
	}
	if err := plainFile(fd, rel); err != nil {
		unix.Close(fd)
		return nil, err
	}
	if write { // a copy made 0644 before is made private before anything is added to it (review a4ea0c18)
		if err := unix.Fchmod(fd, 0o600); err != nil {
			unix.Close(fd)
			return nil, &os.PathError{Op: "fchmod", Path: rel, Err: err}
		}
	}
	return os.NewFile(uintptr(fd), filepath.Join(root.Name(), rel)), nil
}

// plainFile says why fd, opened for rel, is not a regular file with one link, or nil when it is, after making it
// blocking again, as os expects of a regular file.
func plainFile(fd int, rel string) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return fmt.Errorf("%s is not a regular file", rel)
	case st.Nlink > 1:
		return fmt.Errorf("%s: a hard link: %w", rel, errLink)
	}
	return unix.SetNonblock(fd, false)
}

// openNoWait makes an open of a FIFO return at once instead of waiting for a writer; it changes nothing for a
// regular file (codex-review after e64c1cfe5).
const openNoWait = unix.O_NONBLOCK

// openNoLink opens path to read, never through a link at its last name and never waiting on a FIFO: a transcript
// swapped for a link after it was looked at is refused, not read under the link's name (task 293, advise trace-293a).
// A hard link stays readable: the prompt log linked as a transcript is told apart by its handle (task 258).
func openNoLink(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ELOOP):
		return nil, fmt.Errorf("%s: %w; not read", path, errLink)
	case err != nil:
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
		unix.Close(fd)
		return nil, fmt.Errorf("%s is not a plain file; not read", path)
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}

// finalPath is the folder p as the kernel reaches it, every link resolved.
func finalPath(p string) (string, error) { return filepath.EvalSymlinks(p) }

// walkForm, plainWhereSame and win32Form change nothing here: no path has a form only a prefix can spell.
func walkForm(p string) string       { return p }
func plainWhereSame(p string) string { return p }
func win32Form(p string) string      { return p }
