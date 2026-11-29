package redis

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestSlogAdapterDeduplicates(t *testing.T) {
	var buf bytes.Buffer
	now := time.Unix(1000, 0)
	a := &slogAdapter{
		log:  slog.New(slog.NewTextHandler(&buf, nil)),
		now:  func() time.Time { return now },
		last: make(map[string]time.Time),
	}
	ctx := context.Background()
	a.Printf(ctx, "dial failed: %s", "a")
	a.Printf(ctx, "dial failed: %s", "b")
	a.Printf(ctx, "other: %d", 1)
	if got := strings.Count(buf.String(), "\n"); got != 2 {
		t.Fatalf("got %d lines within interval, want 2:\n%s", got, buf.String())
	}
	now = now.Add(logInterval)
	a.Printf(ctx, "dial failed: %s", "c")
	if got := strings.Count(buf.String(), "\n"); got != 3 {
		t.Fatalf("got %d lines after interval, want 3", got)
	}
}
