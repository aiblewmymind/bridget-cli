// Package paths names every file the program keeps outside the linked folder.
package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

// Root is ~/.amplifiers (Windows %USERPROFILE%\.amplifiers). BRIDGET_HOME overrides it for tests.
func Root() string {
	if h := os.Getenv("BRIDGET_HOME"); h != "" {
		return h
	}
	return filepath.Join(Home(), ".amplifiers")
}

// Home is the user's home directory (USERPROFILE on Windows).
func Home() string {
	if h := os.Getenv("BRIDGET_USER_HOME"); h != "" {
		return h
	}
	if runtime.GOOS == "windows" {
		if p := os.Getenv("USERPROFILE"); p != "" {
			return p
		}
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "."
	}
	return h
}

func Bin() string         { return filepath.Join(Root(), "bin") }
func Credentials() string { return filepath.Join(Root(), "credentials") }
func Config() string      { return filepath.Join(Root(), "config.json") }
func Lock() string        { return filepath.Join(Root(), "sync.lock") }

// FolderDir is ~/.amplifiers/folders/<id>.
func FolderDir(folderID string) string { return filepath.Join(Root(), "folders", folderID) }

// FolderState is ~/.amplifiers/folders/<id>/state.json.
func FolderState(folderID string) string { return filepath.Join(FolderDir(folderID), "state.json") }

// Trash is ~/.amplifiers/folders/<id>/trash.
func Trash(folderID string) string { return filepath.Join(FolderDir(folderID), "trash") }

// Exe returns name with ".exe" on Windows.
func Exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
