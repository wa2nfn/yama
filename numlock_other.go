//go:build !windows

package main

func isNumLockOn() bool {
	return false
}

func startNumLockWatcher() {}
