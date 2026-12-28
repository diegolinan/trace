//go:build !windows

package main

import (
	"os"
	"syscall"
)

// tryLock takes an exclusive OS lock on path without waiting; the kernel frees it when the process dies.
// Returns the file to keep open, or nil when another process holds it.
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
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if err == syscall.EWOULDBLOCK {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// removeFolderOnly removes p only if it is an empty folder: a file put at its path stays (task 253).
func removeFolderOnly(p string) error { return syscall.Rmdir(p) }
