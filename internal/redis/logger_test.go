// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package redis

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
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

func TestSlogAdapterEvictsOldestNotAll(t *testing.T) {
	now := time.Unix(1000, 0)
	a := &slogAdapter{
		log:  slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		now:  func() time.Time { return now },
		last: make(map[string]time.Time),
	}
	ctx := context.Background()
	for i := 0; i < maxLoggedFormats; i++ {
		now = now.Add(time.Millisecond)
		a.last[fmt.Sprintf("msg %d", i)] = now
	}
	now = now.Add(time.Millisecond)
	a.Printf(ctx, "one more")
	if _, ok := a.last["msg 0"]; ok {
		t.Error("oldest entry survived eviction")
	}
	if _, ok := a.last["msg 255"]; !ok {
		t.Error("newest entry was evicted")
	}
	if len(a.last) > maxLoggedFormats || len(a.last) < maxLoggedFormats/2 {
		t.Errorf("table size = %d after eviction", len(a.last))
	}
}

func TestRedact(t *testing.T) {
	tests := map[string]string{
		"dial redis://user:secret@host:6379/0 failed": "dial redis://[redacted]@host:6379/0 failed",
		"parse rediss://:pw@host":                     "parse rediss://[redacted]@host",
		"opts password=hunter2 x":                     "opts password=[redacted] x",
		"no credentials here":                         "no credentials here",
	}
	for in, want := range tests {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlogAdapterRedactsOutput(t *testing.T) {
	var buf bytes.Buffer
	a := &slogAdapter{
		log:  slog.New(slog.NewTextHandler(&buf, nil)),
		now:  time.Now,
		last: make(map[string]time.Time),
	}
	a.Printf(context.Background(), "dial %s failed", "redis://u:topsecret@h:1")
	if strings.Contains(buf.String(), "topsecret") {
		t.Errorf("credential leaked: %s", buf.String())
	}
}

func TestSetLoggerInstallsOnce(t *testing.T) {
	setLoggerOnce = sync.Once{}
	t.Cleanup(func() { setLoggerOnce = sync.Once{} })
	SetLogger(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	ran := false
	setLoggerOnce.Do(func() { ran = true })
	if ran {
		t.Fatal("SetLogger did not consume the once")
	}
}
