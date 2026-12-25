// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package state

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/license"
)

func open(t *testing.T, dir string) (*Store, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	s := openWithin(context.Background(), dir, slog.New(slog.NewJSONHandler(logs, nil)), 100*time.Millisecond)
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, logs
}

func get(t *testing.T, s *Store, key string) string {
	t.Helper()
	v, err := s.GetSetting(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func set(t *testing.T, s *Store, key, value string) {
	t.Helper()
	if err := s.SetSetting(context.Background(), key, value); err != nil {
		t.Fatal(err)
	}
}

func warnings(logs *bytes.Buffer) int { return strings.Count(logs.String(), `"level":"WARN"`) }

func TestSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, logs := open(t, dir)
	id, err := license.GetOrCreateInstanceID(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	set(t, s, "license_jwt", "secret-key")
	if err := s.SetSettingIfNotExists(ctx, "license_jwt", "other"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// What an interrupted write leaves behind does not matter.
	if err := os.WriteFile(filepath.Join(dir, ".state-123.tmp"), []byte("{half"), 0o600); err != nil {
		t.Fatal(err)
	}

	again, _ := open(t, dir)
	if got, err := license.GetOrCreateInstanceID(ctx, again); err != nil || got != id {
		t.Errorf("instance id = %q, %v, want %q", got, err, id)
	}
	if got := get(t, again, "license_jwt"); got != "secret-key" {
		t.Errorf("key = %q", got)
	}
	if !again.Persistent() || warnings(logs) != 0 {
		t.Errorf("persistent = %v, log: %s", again.Persistent(), logs)
	}
	info, err := os.Stat(filepath.Join(dir, FileName))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("state file: %v %v", info, err)
	}
	left, err := filepath.Glob(filepath.Join(dir, ".state-*"))
	if err != nil || len(left) != 0 {
		t.Errorf("temporary files left: %v %v", left, err)
	}
}

func TestDamagedFileIsKeptAside(t *testing.T) {
	for name, content := range map[string]string{
		"not json":   `{"license_jwt":"secret-`,
		"wrong type": `{"license_jwt":5}`,
		"too large":  `{"a":"` + strings.Repeat("x", MaxSize) + `"}`,
		"empty":      ``,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			s, logs := open(t, dir)
			if got := get(t, s, "license_jwt"); got != "" {
				t.Errorf("value = %q", got)
			}
			kept, err := os.ReadFile(filepath.Join(dir, CorruptFileName))
			if err != nil || string(kept) != content {
				t.Errorf("kept aside: %v", err)
			}
			set(t, s, "k", "v")
			if !s.Persistent() || warnings(logs) != 1 || strings.Contains(logs.String(), "secret-") {
				t.Errorf("persistent = %v, log: %s", s.Persistent(), logs)
			}
		})
	}
}

func TestNullFileStartsEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _ := open(t, dir)
	set(t, s, "k", "v")
}

func TestUnusableDirectoryKeepsMemory(t *testing.T) {
	readOnly := t.TempDir()
	// A lock file of an earlier run must not hide that nothing can be written.
	if err := os.WriteFile(filepath.Join(readOnly, lockFileName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(readOnly, 0o700); err != nil {
			t.Error(err)
		}
	})
	locked := t.TempDir()
	holder, _ := open(t, locked)
	set(t, holder, "license_jwt", "of-the-other-process")

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"no parent": filepath.Join(t.TempDir(), "no", "data"),
		"not a dir": file,
		"locked":    locked,
	}
	if os.Geteuid() != 0 {
		cases["read only"] = readOnly
	}
	for name, dir := range cases {
		t.Run(name, func(t *testing.T) {
			s, logs := open(t, dir)
			set(t, s, "k", "v")
			if s.Persistent() || get(t, s, "k") != "v" || get(t, s, "license_jwt") != "" {
				t.Error("want an empty memory store that works")
			}
			if warnings(logs) != 1 {
				t.Errorf("want one warning, log: %s", logs)
			}
		})
	}
	if _, err := os.Stat(filepath.Dir(cases["no parent"])); !os.IsNotExist(err) {
		t.Error("missing parents must not be created")
	}
}

func TestMissingDirectoryIsCreated(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s, logs := open(t, dir)
	set(t, s, "k", "v")
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v %v", info, err)
	}
	if !s.Persistent() || warnings(logs) != 0 {
		t.Errorf("persistent = %v, log: %s", s.Persistent(), logs)
	}
}

// A write that fails after the new file is complete but before it replaces the
// old one leaves the old state on disk and nothing else behind.
func TestInterruptedWriteKeepsTheOldFile(t *testing.T) {
	dir := t.TempDir()
	s, _ := open(t, dir)
	set(t, s, "k", "old")
	var written string
	s.rename = func(tmp, _ string) error {
		data, err := os.ReadFile(tmp)
		if err != nil {
			return err
		}
		written = string(data)
		return errors.New("interrupted")
	}
	if err := s.SetSetting(context.Background(), "k", "new"); err == nil {
		t.Fatal("want error")
	}
	if written != `{"k":"new"}` {
		t.Errorf("the new file held %q before the rename", written)
	}
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil || string(data) != `{"k":"old"}` {
		t.Errorf("file = %s, %v", data, err)
	}
	if left, err := filepath.Glob(filepath.Join(dir, ".state-*")); err != nil || len(left) != 0 {
		t.Errorf("temporary files left: %v %v", left, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, _ := open(t, dir)
	if got := get(t, again, "k"); got != "old" {
		t.Errorf("after a restart = %q", got)
	}
}

func TestSetSettingsIsOneWrite(t *testing.T) {
	dir := t.TempDir()
	s, _ := open(t, dir)
	set(t, s, "a", "old")
	writes := 0
	rename := s.rename
	s.rename = func(from, to string) error {
		writes++
		return rename(from, to)
	}
	if err := s.SetSettings(context.Background(), map[string]string{"a": "new", "b": ""}); err != nil {
		t.Fatal(err)
	}
	if writes != 1 {
		t.Errorf("writes = %d", writes)
	}
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil || string(data) != `{"a":"new","b":""}` {
		t.Errorf("file = %s, %v", data, err)
	}

	s.rename = func(string, string) error { return errors.New("interrupted") }
	if err := s.SetSettings(context.Background(), map[string]string{"a": "lost", "b": "lost"}); err == nil {
		t.Fatal("want error")
	}
	data, err = os.ReadFile(filepath.Join(dir, FileName))
	if err != nil || string(data) != `{"a":"new","b":""}` {
		t.Errorf("file after an interrupted write = %s, %v", data, err)
	}
}

func TestSizeIsBounded(t *testing.T) {
	dir := t.TempDir()
	s, _ := open(t, dir)
	set(t, s, "k", "v")
	if err := s.SetSetting(context.Background(), "big", strings.Repeat("x", MaxSize)); err == nil {
		t.Fatal("want error")
	}
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil || string(data) != `{"k":"v"}` {
		t.Errorf("file = %.40s %v", data, err)
	}
}

// A new helper takes over the state of one that is still stopping.
func TestOpenWaitsForTheLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	old := Open(context.Background(), dir, log)
	if err := old.SetSetting(context.Background(), "instance_id", "kept"); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	time.AfterFunc(2*lockRetry, func() { closed <- old.Close() })
	s := openWithin(context.Background(), dir, log, 4*time.Second)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	if v, err := s.GetSetting(context.Background(), "instance_id"); !s.Persistent() || err != nil || v != "kept" {
		t.Errorf("persistent = %v, instance_id = %q, err = %v", s.Persistent(), v, err)
	}
}

// waitingLog closes waiting when Open says that it waits for the lock.
type waitingLog struct {
	once    sync.Once
	waiting chan struct{}
	mu      sync.Mutex
	b       bytes.Buffer
}

func newWaitingLog() *waitingLog { return &waitingLog{waiting: make(chan struct{})} }

func (w *waitingLog) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("waiting for it")) {
		w.once.Do(func() { close(w.waiting) })
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *waitingLog) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// untouched fails when dir holds anything but the lock file.
func untouched(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != lockFileName {
			t.Errorf("%s was written", e.Name())
		}
	}
}

func TestOpenStopsWaitingWhenCanceled(t *testing.T) {
	t.Parallel()
	for name, release := range map[string]bool{"lock still held": false, "lock released at the same moment": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			old := Open(context.Background(), dir, slog.New(slog.DiscardHandler))
			defer func() {
				if err := old.Close(); err != nil {
					t.Error(err)
				}
			}()
			logs := newWaitingLog()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			opened := make(chan *Store, 1)
			go func() { opened <- openWithin(ctx, dir, slog.New(slog.NewJSONHandler(logs, nil)), time.Minute) }()
			select {
			case <-logs.waiting:
			case <-time.After(4 * time.Second):
				t.Fatal("did not wait for the lock")
			}
			cancel()
			if release {
				if err := old.Close(); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case s := <-opened:
				if s.Persistent() {
					t.Error("kept the lock")
				}
			case <-time.After(4 * time.Second):
				t.Fatal("still waiting after cancel")
			}
			if strings.Contains(logs.String(), "WARN") {
				t.Errorf("a stop was reported as a fault: %s", logs.String())
			}
			untouched(t, dir)
		})
	}
}

// A lock that is free must not be kept by a process that is being stopped.
func TestOpenCanceledReleasesAFreeLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s := Open(ctx, dir, log); s.Persistent() {
		t.Error("opened the state after cancel")
	}
	untouched(t, dir)
	s := openWithin(context.Background(), dir, log, 0)
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	if !s.Persistent() {
		t.Error("the lock was not released")
	}
}

// A conditional write that cannot be saved must be repeatable, or the value
// never reaches the file.
func TestFailedCompareAndSwapCanBeRepeated(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, _ := open(t, dir)
	set(t, s, "license_jwt", "old")
	rename := s.rename
	s.rename = func(string, string) error { return errors.New("disk full") }
	if ok, err := s.CompareAndSwapSetting(ctx, "license_jwt", "old", "renewed"); ok || err == nil {
		t.Fatalf("swap = %t, %v; want a failure", ok, err)
	}
	if ok, err := s.CompareAndSwapSetting(ctx, "absent", "", "v"); ok || err == nil {
		t.Fatalf("swap of an unset key = %t, %v; want a failure", ok, err)
	}
	s.rename = rename
	if ok, err := s.CompareAndSwapSetting(ctx, "license_jwt", "old", "renewed"); !ok || err != nil {
		t.Fatalf("second swap = %t, %v", ok, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, _ := open(t, dir)
	if got := get(t, again, "license_jwt"); got != "renewed" {
		t.Errorf("after a restart = %q, want the renewed key", got)
	}
	if got := get(t, again, "absent"); got != "" {
		t.Errorf("a failed swap left %q behind", got)
	}
}
