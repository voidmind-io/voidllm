package app

import (
	"sync"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery"
)

// startTicker runs fn on the given interval and returns a stop function that
// signals the goroutine to exit and waits for it to finish. A call of fn that
// panics is logged, and the next one still comes.
func startTicker(interval time.Duration, fn func()) func() {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				recovery.Run(nil, "app.ticker", fn)
			case <-done:
				return
			}
		}
	}()
	return func() { close(done); wg.Wait() }
}
