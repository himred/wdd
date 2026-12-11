//go:build !linux

package main

// mounted: no archive outside Linux.
func mounted(dir, top string) bool { return false }
