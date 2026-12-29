//go:build windows

package main

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

// listedUnfit says a listing must not vouch for a plain file openLeaf would refuse: on Windows a reparse point of any
// kind, which Go may report as a regular file (a deduplicated or cloud file; Codex review 0f1abcff9f39cb07). A
// Windows listing has no link count: a hard link is the limit SPEC I8a names (#186).
func listedUnfit(fi os.FileInfo) bool {
	a, ok := fi.Sys().(*syscall.Win32FileAttributeData)
	return !ok || a.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// openLeaf opens rel under root with flag (os.O_RDONLY, os.O_WRONLY, os.O_WRONLY|os.O_CREATE), never through a reparse
// point at rel itself (a symlink, a junction): os.Root passes FILE_FLAG_OPEN_REPARSE_POINT on, so the point itself opens
// and is refused (spike, 2026-12-27; task 237). The handle must be a regular file with one link: cutting a hard link
// would cut another file (review 8aa57f6e). Windows has no FIFO in a folder.
func openLeaf(root *os.Root, rel string, flag int) (*os.File, error) {
	f, err := root.OpenFile(rel, flag|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0o600)
	if err != nil {
		// a junction at rel opens as a folder and fails so: say it is a link (Go reads a junction as irregular)
		if st, lerr := root.Lstat(rel); lerr == nil && st.Mode().Type() != 0 && !st.IsDir() {
			return nil, fmt.Errorf("%s: %w", rel, errLink)
		}
		return nil, err
	}
	if err := plainFile(f, rel); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// plainFile says why the handle f opened for rel is not a plain file with one link, or nil when it is.
func plainFile(f *os.File, rel string) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		return &os.PathError{Op: "open", Path: rel, Err: err}
	}
	switch {
	case info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0:
		return fmt.Errorf("%s: %w", rel, errLink)
	case info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0:
		return fmt.Errorf("%s is a folder, not a raw copy", rel)
	case info.NumberOfLinks > 1:
		return fmt.Errorf("%s: a hard link: %w", rel, errLink)
	}
	return nil
}

// openNoWait is nothing here: Windows has no FIFO a plain open would wait on.
const openNoWait = 0
