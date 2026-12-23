//go:build unix

package modelstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLockFileExcludesAndRespectsContext(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), ".lock")
	unlock, err := lockFile(context.Background(), path)
	if err != nil {
		t.Fatalf("lockFile: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := lockFile(ctx, path); !errors.Is(err, ErrStorage) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second lockFile while held = %v, want ErrStorage and DeadlineExceeded", err)
	}

	if err := unlock(); err != nil {
		t.Fatalf("unlock: %v", err)
	}
	again, err := lockFile(context.Background(), path)
	if err != nil {
		t.Fatalf("lockFile after release: %v", err)
	}
	if err := again(); err != nil {
		t.Fatalf("unlock: %v", err)
	}
}

func TestLockFileRefusesSymlink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, ".lock")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := lockFile(context.Background(), link); !errors.Is(err, ErrStorage) {
		t.Fatalf("lockFile on a symlink = %v, want ErrStorage", err)
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the symlink target was created: %v", err)
	}
}
