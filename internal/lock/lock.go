// Package lock is the per-computer sync lock (~/.amplifiers/sync.lock): one sync at a time.
package lock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/aiblewmymind/bridget-cli/internal/paths"
	"github.com/gofrs/flock"
)

// ErrBusy means another sync held the lock for the whole wait.
var ErrBusy = errors.New("another sync is running")

// Acquire takes the lock, waiting up to wait. The returned func releases it.
func Acquire(ctx context.Context, wait time.Duration) (func(), error) {
	p := paths.Lock()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	fl := flock.New(p)
	cctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ok, err := fl.TryLockContext(cctx, 250*time.Millisecond)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return nil, err
	}
	if !ok {
		return nil, ErrBusy
	}
	return func() { _ = fl.Unlock() }, nil
}
