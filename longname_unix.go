//go:build !windows

package main

// longName: no 8.3 names off Windows.
func longName(p string) string { return p }
