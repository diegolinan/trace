//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// openNoLink opens path to read, never through a reparse point at its last name (a symlink, a junction): the point
// itself opens and is refused, so a transcript swapped for a link after it was looked at is not read under the link's
// name (task 293, advise trace-293a). A hard link stays readable: the prompt log linked as a transcript is told apart
// by its handle (task 258).
func openNoLink(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info); err != nil {
		f.Close()
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		f.Close()
		return nil, fmt.Errorf("%s: %w; not read", path, errLink)
	}
	return f, nil
}

// finalPath is the folder p as the system reaches it, every symlink and junction resolved: filepath.EvalSymlinks
// leaves a junction as it is since Go 1.23, which reads one as irregular, not as a link (task 293).
func finalPath(p string) (string, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: p, Err: err}
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0) // VOLUME_NAME_DOS | FILE_NAME_NORMALIZED
	if err != nil || int(n) > len(buf) {
		return "", &os.PathError{Op: "resolve", Path: p, Err: err}
	}
	return plainWhereSame(windows.UTF16ToString(buf[:n])), nil
}

// plainWhereSame is p without the extended prefix, one spelling however the path was given; extended only where Win32
// would read another name without the prefix (a trailing dot or space, a device name), whatever led there (reviews
// trace-d4bd9fcb4c10-8ab5ce9c3880, 2a3a8e39f18a2129).
func plainWhereSame(p string) string {
	plain := strings.TrimPrefix(p, `\\?\`)
	if strings.HasPrefix(p, `\\?\UNC\`) {
		plain = `\\` + p[len(`\\?\UNC\`):]
	}
	if full, err := syscall.FullPath(plain); err != nil || full != plain {
		return p
	}
	return plain
}

// win32Form is a plain path as Win32 reads it: a trailing dot or space dropped (GetFullPathName); p if it cannot say.
func win32Form(p string) string {
	if full, err := syscall.FullPath(p); err == nil {
		return full
	}
	return p
}

// walkForm is the form a folder is walked in: extended, so a name below it only the prefix can spell (project. beside
// project) is reached as itself (advise trace-262aa). A relative or already extended path is left as it is.
func walkForm(p string) string {
	switch {
	case strings.HasPrefix(p, `\\?\`) || !filepath.IsAbs(p):
		return p
	case strings.HasPrefix(p, `\\`):
		return `\\?\UNC\` + p[2:]
	}
	return `\\?\` + p
}
