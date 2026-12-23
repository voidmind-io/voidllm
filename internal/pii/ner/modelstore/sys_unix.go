//go:build unix

package modelstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// ownerUID returns the owner of a file.
func ownerUID(info os.FileInfo) (uint32, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}

// lockFile takes an exclusive advisory lock on the file at path, creating it
// with mode 0600, and waits until the lock is free or ctx ends. The returned
// function releases the lock.
func lockFile(ctx context.Context, path string) (func() error, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("%w: open lock file: %w", ErrStorage, err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return nil, errors.Join(fmt.Errorf("%w: lock: %w", ErrStorage, err), f.Close())
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(fmt.Errorf("%w: wait for lock: %w", ErrStorage, ctx.Err()), f.Close())
		case <-time.After(50 * time.Millisecond):
		}
	}
	return f.Close, nil
}
