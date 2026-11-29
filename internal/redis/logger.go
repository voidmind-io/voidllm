package redis

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// logInterval is the minimum time between two log lines with the same format
// string, so a Redis outage does not flood the log with one line per retry.
const logInterval = 10 * time.Second

// maxLoggedFormats bounds the dedup table so it cannot grow without limit.
const maxLoggedFormats = 256

// slogAdapter routes go-redis internal log lines through slog, logging at most
// one line per format string every logInterval.
type slogAdapter struct {
	log  *slog.Logger
	now  func() time.Time
	mu   sync.Mutex
	last map[string]time.Time
}

// Printf implements the go-redis logger interface. Messages are logged at
// warn level, suppressed when the same format string was logged within
// logInterval.
func (a *slogAdapter) Printf(ctx context.Context, format string, v ...interface{}) {
	now := a.now()
	a.mu.Lock()
	if prev, ok := a.last[format]; ok && now.Sub(prev) < logInterval {
		a.mu.Unlock()
		return
	}
	if len(a.last) >= maxLoggedFormats {
		clear(a.last)
	}
	a.last[format] = now
	a.mu.Unlock()

	a.log.LogAttrs(ctx, slog.LevelWarn, "redis client: "+fmt.Sprintf(format, v...))
}

// SetLogger routes the internal log output of the go-redis library through
// log instead of raw stderr lines. Each distinct message is logged at warn
// level at most once per 10 seconds, so connection retries during an outage do
// not flood the log. The setting is process-wide. A nil log is ignored.
func SetLogger(log *slog.Logger) {
	if log == nil {
		return
	}
	goredis.SetLogger(&slogAdapter{log: log, now: time.Now, last: make(map[string]time.Time)})
}
