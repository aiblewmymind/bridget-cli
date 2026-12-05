package fsutil

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrExists: the target appeared before a no-replace placement.
var ErrExists = errors.New("target already exists")

// WriteTemp writes data to a fresh temp file beside path (same directory, so a later rename is
// atomic) and fsyncs it. The caller places or removes it.
func WriteTemp(path string, data []byte, mode os.FileMode) (string, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		os.Remove(tmp)
		return "", err
	}
	_ = os.Chmod(tmp, mode)
	return tmp, nil
}
