//go:build !windows

package main

// detachConsole is Windows-only (see console_windows.go).
func detachConsole() {}
