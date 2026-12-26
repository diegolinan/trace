//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// openCopy opens a raw copy to write, made if missing, never through a link at path itself (task 173).
func openCopy(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o644)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%s: %w", path, errLink)
	}
	if err != nil {
		return nil, err
	}
	// a hard link, or links not countable: cutting it could cut another file (review 8aa57f6e)
	if st, err := f.Stat(); err != nil {
		f.Close()
		return nil, err
	} else if s, ok := st.Sys().(*syscall.Stat_t); !ok || s.Nlink > 1 {
		f.Close()
		return nil, fmt.Errorf("%s: a hard link: %w", path, errLink)
	}
	return f, nil
}
