package auth

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery"
	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestReloaderRecovers(t *testing.T) {
	t.Parallel()
	logs := &recoverytest.Logs{}
	var loads atomic.Int32
	r := newReloader(func(context.Context) error {
		if loads.Add(1) == 1 {
			panic(recoverytest.Marker)
		}
		return nil
	}, logs.Logger())
	t.Cleanup(r.Stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := r.Reload(ctx); !errors.Is(err, recovery.ErrRecovered) {
		t.Fatalf("first reload error = %v, want ErrRecovered", err)
	}
	if err := r.Reload(ctx); err != nil {
		t.Fatalf("second reload: %v", err)
	}
	logs.Wait(t, "auth.key_reload", 1)
}
