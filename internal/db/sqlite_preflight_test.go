package db

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSQLiteFilePath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		dsn  string
		want string
		ok   bool
	}{
		{"/data/voidllm.db", "/data/voidllm.db", true},
		{"voidllm.db", "voidllm.db", true},
		{"file:/data/voidllm.db?_pragma=busy_timeout(5000)", "/data/voidllm.db", true},
		{"file:///data/voidllm.db", "/data/voidllm.db", true},
		{"file://localhost/data/voidllm.db", "/data/voidllm.db", true},
		{"file:/data/my%20db.db", "/data/my db.db", true},
		{"file:/data/voidllm.db#frag", "/data/voidllm.db", true},
		{"file:/data/voidllm.db?_pragma=busy_timeout(5000)#frag", "/data/voidllm.db", true},
		{"file:/data/x.db?mode=ro#frag", "", false},
		{":memory:", "", false},
		{"file::memory:?cache=shared", "", false},
		{"file:test?mode=memory&cache=private", "", false},
		{"file:/data/x.db?mode=ro", "", false},
		{"file://remote/x.db", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		got, ok := sqliteFilePath(tt.dsn)
		if got != tt.want || ok != tt.ok {
			t.Errorf("sqliteFilePath(%q) = %q, %v; want %q, %v", tt.dsn, got, ok, tt.want, tt.ok)
		}
	}
}

func TestCheckSQLiteDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := checkSQLiteDir(filepath.Join(dir, "a.db")); err != nil {
		t.Fatalf("writable dir: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("probe file left behind: %v", entries)
	}
	if err := checkSQLiteDir(":memory:"); err != nil {
		t.Errorf("memory dsn: %v", err)
	}

	err = checkSQLiteDir(filepath.Join(dir, "missing", "a.db"))
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("missing dir error = %v", err)
	}
}

func TestCheckSQLiteDir_ExistingFileSkipsProbe(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can write to any directory")
	}
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(dir, "a.db")
	if err := os.WriteFile(dbFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := checkSQLiteDir(dbFile); err != nil {
		t.Errorf("existing database in a read-only directory: %v", err)
	}
	if err := checkSQLiteDir("file:" + dbFile + "#frag"); err != nil {
		t.Errorf("existing database with fragment: %v", err)
	}
	if err := checkSQLiteDir(filepath.Join(dir, "new.db")); err == nil {
		t.Error("new database in a read-only directory must fail")
	}
}

func TestCheckSQLiteDir_Unwritable(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root can write to any directory")
	}
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	err := checkSQLiteDir("file:" + filepath.Join(dir, "a.db") + "?secret=hunter2")
	if err == nil {
		t.Fatal("expected an error for an unwritable directory")
	}
	msg := err.Error()
	for _, want := range []string{dir, "uid=", "mode=", "uid 101", "named volume"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, "hunter2") {
		t.Errorf("error leaks DSN query: %q", msg)
	}
}

func TestCanonicalTimestamp(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"2026-09-26 21:23:17":           "2026-09-26T21:23:17Z",
		"2026-09-26T21:23:17Z":          "2026-09-26T21:23:17Z",
		"2026-09-26T23:23:17+02:00":     "2026-09-26T21:23:17Z",
		"2026-09-26 21:23:17.123456+00": "2026-09-26T21:23:17Z",
		"2026-09-26T21:23:17.5Z":        "2026-09-26T21:23:17Z",
		"":                              "",
		"not a time":                    "not a time",
	}
	for in, want := range tests {
		if got := CanonicalTimestamp(in); got != want {
			t.Errorf("CanonicalTimestamp(%q) = %q, want %q", in, got, want)
		}
	}
	if CanonicalTimestampPtr(nil) != nil {
		t.Error("nil pointer must stay nil")
	}
	in := "2026-09-26 21:23:17"
	if got := CanonicalTimestampPtr(&in); got == nil || *got != "2026-09-26T21:23:17Z" || in != "2026-09-26 21:23:17" {
		t.Errorf("CanonicalTimestampPtr = %v, input %q", got, in)
	}
}
