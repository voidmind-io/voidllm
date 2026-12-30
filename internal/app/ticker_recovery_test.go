package app

import (
	"context"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestTickerRecovers(t *testing.T) {
	logs := recoverytest.CaptureDefault(t)
	stop := startTicker(time.Millisecond, func() { panic(recoverytest.Marker) })
	defer stop()

	logs.Wait(t, "app.ticker", 2)
}

func TestEnsureAfterFailedReload(t *testing.T) {
	ensured := false
	hook := ensureAfter(
		func(context.Context) { panic(recoverytest.Marker) },
		func(context.Context) { ensured = true },
	)
	defer func() {
		if recover() == nil {
			t.Error("the panic of the reload did not reach the caller")
		}
		if !ensured {
			t.Error("heartbeat not ensured")
		}
	}()
	hook(context.Background())
}
