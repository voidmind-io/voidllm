package db

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestWarnIfNotWAL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		dsn  func(dir string) string
		want string // empty means nothing is logged
	}{
		{
			name: "file in WAL mode",
			dsn:  func(dir string) string { return filepath.Join(dir, "voidllm.db") },
		},
		{
			name: "nolock keeps the old mode",
			dsn: func(dir string) string {
				return "file:" + filepath.ToSlash(filepath.Join(dir, "voidllm.db")) + "?nolock=1"
			},
			want: "journal_mode=delete",
		},
		{
			name: "nolock with a journal in memory",
			dsn: func(dir string) string {
				return "file:" + filepath.ToSlash(filepath.Join(dir, "voidllm.db")) + "?nolock=1&_pragma=journal_mode(memory)"
			},
			want: "journal_mode=memory",
		},
		{
			name: "in-memory",
			dsn:  func(string) string { return ":memory:" },
		},
		{
			name: "in-memory with a shared cache",
			dsn:  func(string) string { return "file:wal-warning?mode=memory&cache=shared" },
		},
		{
			name: "in-memory without a journal",
			dsn:  func(string) string { return "file::memory:?_pragma=journal_mode(off)" },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			d, err := Open(ctx, config.DatabaseConfig{Driver: "sqlite", DSN: tc.dsn(t.TempDir())})
			if err != nil {
				t.Fatalf("Open(): %v", err)
			}
			t.Cleanup(func() { _ = d.Close() })

			var logs bytes.Buffer
			d.WarnIfNotWAL(ctx, slog.New(slog.NewTextHandler(&logs, nil)))

			if tc.want == "" {
				if logs.Len() > 0 {
					t.Errorf("logged %q, want nothing", logs.String())
				}
				return
			}
			if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, tc.want) {
				t.Errorf("logged %q, want a warning with %q", got, tc.want)
			}
		})
	}
}
