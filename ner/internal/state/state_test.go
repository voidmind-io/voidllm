package state

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/license"
)

func open(t *testing.T, dir string) (*Store, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	s := Open(dir, slog.New(slog.NewJSONHandler(logs, nil)))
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
		"missing":   filepath.Join(t.TempDir(), "nope"),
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
	if _, err := os.Stat(cases["missing"]); !os.IsNotExist(err) {
		t.Error("a missing directory must not be created")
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
