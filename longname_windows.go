package main

import "golang.org/x/sys/windows"

// longName is a path with its 8.3 components in their long form, links not followed (GetLongPathNameW); the path as
// given when Windows cannot expand it (review e1ea1864a7e0418c).
func longName(p string) string {
	u, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return p
	}
	buf := make([]uint16, 32768)
	n, err := windows.GetLongPathName(u, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || n >= uint32(len(buf)) {
		return p
	}
	return windows.UTF16ToString(buf[:n])
}
