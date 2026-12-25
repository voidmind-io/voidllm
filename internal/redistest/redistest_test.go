package redistest_test

import (
	"context"
	"errors"
	"syscall"
	"testing"

	goredis "github.com/redis/go-redis/v9"

	"github.com/voidmind-io/voidllm/internal/redistest"
)

// TestServer_CloseAndRestart verifies that the server refuses connections
// while it is down and that a client finds it again, with its data, at the
// same URL.
func TestServer_CloseAndRestart(t *testing.T) {
	t.Parallel()
	srv := redistest.RunT(t)
	opts, err := goredis.ParseURL(srv.URL())
	if err != nil {
		t.Fatalf("ParseURL(%q): %v", srv.URL(), err)
	}
	opts.MaxRetries = -1
	opts.DialerRetries = 1
	client := goredis.NewClient(opts)
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	if err := client.Set(ctx, "k", "v", 0).Err(); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := srv.Restart(); err == nil {
		t.Error("Restart() of a running server error = nil, want an error")
	}

	srv.Close()
	srv.Close() // a second Close is a no-op
	// The first command may fail on the closed pooled connection; the second
	// one has to dial.
	_ = client.Ping(ctx).Err()
	if err := client.Ping(ctx).Err(); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("Ping() while down error = %v, want connection refused", err)
	}

	if err := srv.Restart(); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if got, err := client.Get(ctx, "k").Result(); err != nil || got != "v" {
		t.Errorf("Get() after Restart = %q, %v; want %q", got, err, "v")
	}
}
