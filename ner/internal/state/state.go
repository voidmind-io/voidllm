// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

// Package state is the small store of serve mode: a few string settings in
// one JSON file. It implements license.SettingsReadWriter. A store that cannot
// use its directory keeps the settings in memory, so the helper always starts.
//
// The data directory belongs to one helper alone. Another process that can
// write there can replace the downloaded model, the lock and the state; that
// is outside the threat model. This also holds on a network file system, where
// the lock may not work and so does not keep a second helper out.
package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/voidmind-io/voidllm/internal/license"
)

// File names inside the data directory.
const (
	// FileName holds the settings.
	FileName = "state.json"
	// CorruptFileName keeps the last file that could not be read.
	CorruptFileName = FileName + ".corrupt"
	lockFileName    = "state.lock"
	tempPattern     = ".state-*.tmp"
)

// MaxSize is the largest state file that is read or written.
const MaxSize = 64 << 10

var _ license.SettingsReadWriter = (*Store)(nil)

// lockWait is how long Open waits for another process to release the state. A
// rolling update starts the new helper while the old one is still stopping. The
// old one gives running requests 10 seconds (shutdownTimeout) and a model that
// is still loading 10 seconds (loadDrainTimeout). A handler that ignores its
// cancellation can hold it longer, until Kubernetes kills it after the
// termination grace period, 30 seconds with the chart, which releases the lock.
// The wait has to outlast that and stay well inside the 60 seconds of the
// startup probe (30 times 2 seconds), since nothing is served while waiting.
const lockWait = 40 * time.Second

// lockRetry is the pause between two attempts to take the lock.
const lockRetry = 200 * time.Millisecond

var errTooLarge = fmt.Errorf("state is larger than %d bytes", MaxSize)

// Store holds the settings. It is safe for concurrent use.
type Store struct {
	mu     sync.Mutex
	values map[string]string
	// dir is empty for a store that lives in memory only.
	dir  string
	lock *os.File
	// rename moves a written file into place. Tests replace it to interrupt a
	// write.
	rename func(oldpath, newpath string) error
}

// Open reads the state in dir and locks it against other processes. A missing
// dir is created when its parent exists. When dir cannot be created or written
// to, or stays locked for lockWait or until ctx ends, one warning is logged and
// the returned store keeps everything in memory. A file that cannot be parsed or is too large is
// renamed to CorruptFileName and the store starts empty. A store opened while
// ctx has ended holds nothing and touches no state; callers check ctx.
func Open(ctx context.Context, dir string, log *slog.Logger) *Store {
	return openWithin(ctx, dir, log, lockWait)
}

// openWithin is Open with the time to wait for the lock.
func openWithin(ctx context.Context, dir string, log *slog.Logger, wait time.Duration) *Store {
	s := &Store{values: map[string]string{}, rename: os.Rename}
	if err := s.open(ctx, dir, log, wait); err != nil {
		s.values = map[string]string{}
		if ctx.Err() != nil {
			// Being stopped, not a fault of the directory.
			return s
		}
		log.LogAttrs(context.Background(), slog.LevelWarn,
			"data directory is not usable, state is kept in memory only and lost at restart; mount a writable volume there",
			slog.String("dir", dir), slog.String("error", err.Error()))
	}
	return s
}

// Persistent reports whether the settings are written to disk.
func (s *Store) Persistent() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dir != ""
}

func (s *Store) open(ctx context.Context, dir string, log *slog.Logger, wait time.Duration) (err error) {
	// Only the last element is created: a missing parent is more likely a
	// wrong path or an absent volume than a directory to make.
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		// An existing directory on a read-only file system also fails to be
		// created; what is there is judged below.
		if _, serr := os.Stat(dir); serr != nil {
			return fmt.Errorf("create: %w", err)
		}
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("stat: %w", err)
	}
	if !info.IsDir() {
		return errors.New("not a directory")
	}
	lock, err := os.OpenFile(filepath.Join(dir, lockFileName), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open lock file: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, lock.Close())
		}
	}()
	if err := takeLock(ctx, lock, log, wait); err != nil {
		return err
	}
	// The lock file may be left over in a directory that became read-only.
	probe, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return fmt.Errorf("write: %w", err)
	}
	if err := errors.Join(probe.Close(), os.Remove(probe.Name())); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	removeStale(dir, log)

	path := filepath.Join(dir, FileName)
	values, err := read(path)
	switch {
	case err == nil:
		s.values = values
	case errors.Is(err, fs.ErrNotExist):
	case errors.Is(err, errCorrupt):
		log.LogAttrs(context.Background(), slog.LevelWarn, "state file is damaged, keeping it aside and starting new",
			slog.String("kept_as", CorruptFileName), slog.String("error", err.Error()))
		if err := os.Rename(path, filepath.Join(dir, CorruptFileName)); err != nil {
			return fmt.Errorf("keep damaged state file aside: %w", err)
		}
	default:
		return err
	}
	s.dir, s.lock = dir, lock
	return nil
}

// takeLock takes the exclusive lock on f, trying again while another process
// holds it, for at most wait. It fails when ctx has ended, also if the lock was
// free; closing f then releases it.
func takeLock(ctx context.Context, f *os.File, log *slog.Logger, wait time.Duration) error {
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for waiting := false; ; waiting = true {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			// A process that is being stopped must not write state.
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("stopped while taking the state lock: %w", err)
			}
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("lock state: %w", err)
		}
		if !waiting {
			log.LogAttrs(ctx, slog.LevelInfo, "another process holds the state lock, waiting for it")
		}
		select {
		case <-waitCtx.Done():
			return fmt.Errorf("another process holds the state lock: %w", err)
		case <-time.After(lockRetry):
		}
	}
}

var errCorrupt = errors.New("damaged state file")

// read loads the file at path. An error wrapping errCorrupt means the content
// is unusable; other errors mean it could not be read.
func read(path string) (map[string]string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%w: it is a symlink", errCorrupt)
	}
	if err != nil {
		return nil, fmt.Errorf("open state file: %w", err)
	}
	defer func() { _ = f.Close() }() // read only, nothing to lose
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat state file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: not a regular file", errCorrupt)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxSize+1))
	if err != nil {
		return nil, fmt.Errorf("read state file: %w", err)
	}
	if len(data) > MaxSize {
		return nil, fmt.Errorf("%w: %w", errCorrupt, errTooLarge)
	}
	values := map[string]string{}
	if err := json.Unmarshal(data, &values); err != nil {
		// The decoder error can quote the content, which holds the key.
		return nil, fmt.Errorf("%w: not a JSON object of strings", errCorrupt)
	}
	if values == nil {
		values = map[string]string{}
	}
	return values, nil
}

// removeStale deletes temporary files of an interrupted write. The caller
// holds the lock.
func removeStale(dir string, log *slog.Logger) {
	stale, err := filepath.Glob(filepath.Join(dir, tempPattern))
	if err != nil {
		return
	}
	for _, p := range stale {
		if err := os.Remove(p); err != nil {
			log.LogAttrs(context.Background(), slog.LevelWarn, "remove stale state file failed", slog.String("error", err.Error()))
		}
	}
}

// GetSetting returns the value of key, or an empty string when it is not set.
func (s *Store) GetSetting(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.values[key], nil
}

// SetSetting stores value under key. When the file cannot be written the value
// is still held in memory and the error is returned.
func (s *Store) SetSetting(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.values[key] = value
	return s.save()
}

// SetSettings stores all values in one write, so the file holds either all of
// them or none. When it cannot be written they are still held in memory and the
// error is returned.
func (s *Store) SetSettings(_ context.Context, values map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	maps.Copy(s.values, values)
	return s.save()
}

// SetSettingIfNotExists stores value under key unless key is already set.
func (s *Store) SetSettingIfNotExists(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.values[key]; ok {
		return nil
	}
	s.values[key] = value
	return s.save()
}

// CompareAndSwapSetting stores value under key only while the stored value is
// still old, where an empty old also matches a key that is not set. It reports
// whether value was stored. Unlike SetSetting it leaves the previous value in
// place when the file cannot be written, so the same swap can be tried again.
func (s *Store) CompareAndSwapSetting(_ context.Context, key, old, value string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous, set := s.values[key]
	if previous != old {
		return false, nil
	}
	s.values[key] = value
	if err := s.save(); err != nil {
		if set {
			s.values[key] = previous
		} else {
			delete(s.values, key)
		}
		return false, err
	}
	return true, nil
}

// save replaces the file atomically: a temporary file in the same directory
// is written and synced, renamed over the old one, and the directory synced.
// The caller holds the mutex.
func (s *Store) save() (err error) {
	if s.dir == "" {
		return nil
	}
	data, err := json.Marshal(s.values)
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	if len(data) > MaxSize {
		return errTooLarge
	}
	tmp, err := os.CreateTemp(s.dir, tempPattern) // mode 0600
	if err != nil {
		return fmt.Errorf("create state file: %w", err)
	}
	renamed := false
	defer func() {
		if !renamed {
			if rerr := os.Remove(tmp.Name()); rerr != nil {
				err = errors.Join(err, fmt.Errorf("remove temporary state file: %w", rerr))
			}
		}
	}()
	_, werr := tmp.Write(data)
	if werr == nil {
		werr = tmp.Chmod(0o600)
	}
	if werr == nil {
		werr = tmp.Sync()
	}
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return fmt.Errorf("write state file: %w", err)
	}
	if err := s.rename(tmp.Name(), filepath.Join(s.dir, FileName)); err != nil {
		return fmt.Errorf("replace state file: %w", err)
	}
	renamed = true
	d, err := os.Open(s.dir)
	if err != nil {
		return fmt.Errorf("open data directory: %w", err)
	}
	if err := errors.Join(d.Sync(), d.Close()); err != nil {
		return fmt.Errorf("sync data directory: %w", err)
	}
	return nil
}

// Close releases the lock. The store works in memory afterwards.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := s.lock.Close()
	s.lock, s.dir = nil, ""
	if err != nil {
		return fmt.Errorf("release state lock: %w", err)
	}
	return nil
}
