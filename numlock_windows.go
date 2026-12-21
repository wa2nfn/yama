//go:build windows

package main

import (
	"syscall"
	"time"
)

var (
	user32NumLock        = syscall.NewLazyDLL("user32.dll")
	procGetKeyState      = user32NumLock.NewProc("GetKeyState")
	procGetAsyncKeyState = user32NumLock.NewProc("GetAsyncKeyState")
)

const vkNumLock = 0x90

func isNumLockOn() bool {
	ret, _, _ := procGetKeyState.Call(uintptr(vkNumLock))
	return (ret & 1) != 0
}

func startNumLockWatcher() {
	go func() {
		// Clear any prior press bit
		procGetAsyncKeyState.Call(uintptr(vkNumLock))
		last := isNumLockOn()
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()

		for range ticker.C {
			asyncRet, _, _ := procGetAsyncKeyState.Call(uintptr(vkNumLock))
			cur := isNumLockOn()
			// Bit 0 (0x0001) = key was pressed since last poll
			if (asyncRet&0x0001) != 0 || cur != last {
				last = cur
				app.QueueUpdateDraw(func() {
					updateBlueLine()
				})
			}
		}
	}()
}
