//go:build windows

package main

import "syscall"

// detachConsole closes the console window Task Scheduler opens for the agent. The
// window may flash briefly at login before this runs; that flash is accepted for v1 (the
// alternative is a separate GUI-subsystem build). No cgo: kernel32 is loaded lazily.
func detachConsole() {
	_, _, _ = syscall.NewLazyDLL("kernel32.dll").NewProc("FreeConsole").Call()
}
