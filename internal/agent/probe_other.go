//go:build !darwin

package agent

// protectedFolders: only macOS gates folder reads behind a privacy prompt that can block.
func protectedFolders(string) []string { return nil }
