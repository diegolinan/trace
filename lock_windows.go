package main

import (
	"math"
	"os"

	"golang.org/x/sys/windows"
)

// tryLock takes an exclusive OS lock on path without waiting; the kernel frees it when the process dies,
// unlike a PID file (memsearch #788). Returns the file to keep open, or nil when another process holds it.
func tryLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if ok, err := lockHandle(f); !ok {
		f.Close()
		return nil, err
	}
	return f, nil
}

// lockHandle takes an exclusive OS lock on the open file f without waiting: false with no error when another process
// holds it. It never creates a file: a missing one stays missing (task 253).
func lockHandle(f *os.File) (bool, error) {
	// The whole range, as Go's own cmd/go lockedfile does: no length word a mutation could change unseen.
	ol := new(windows.Overlapped)
	if err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, math.MaxUint32, math.MaxUint32, ol); err != nil {
		if err == windows.ERROR_LOCK_VIOLATION {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// removeFolderOnly removes p only if it is an empty folder: a file put at its path stays (task 253).
func removeFolderOnly(p string) error {
	u, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return err
	}
	return windows.RemoveDirectory(u)
}
