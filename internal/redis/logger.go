// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package redis

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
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
	if _, ok := a.last[format]; !ok && len(a.last) >= maxLoggedFormats {
		a.evictOldest()
	}
	a.last[format] = now
	a.mu.Unlock()

	a.log.LogAttrs(ctx, slog.LevelWarn, "redis client: "+Redact(fmt.Sprintf(format, v...)))
}

// evictOldest drops the older half of the dedup table. The caller must hold
// a.mu.
func (a *slogAdapter) evictOldest() {
	times := make([]time.Time, 0, len(a.last))
	for _, t := range a.last {
		times = append(times, t)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	cutoff := times[len(times)/2]
	for k, t := range a.last {
		if !t.After(cutoff) {
			delete(a.last, k)
		}
	}
}

var (
	urlUserinfoRe = regexp.MustCompile(`(?i)(rediss?://)[^/\s@]*@`)
	passwordRe    = regexp.MustCompile(`(?i)(password|passwd|pwd)(\s*[=:]\s*)[^\s&,;]+`)
)

// Redact masks credentials in s: the userinfo of redis:// and rediss:// URLs
// and values of password=, passwd= and pwd= style pairs. Use it for any log
// message that may contain the Redis URL or an error quoting it.
func Redact(s string) string {
	s = urlUserinfoRe.ReplaceAllString(s, "${1}[redacted]@")
	return passwordRe.ReplaceAllString(s, "${1}${2}[redacted]")
}

// SetLogger routes the internal log output of the go-redis library through
// log instead of raw stderr lines. Each distinct message is logged at warn
// level at most once per 10 seconds, so connection retries during an outage do
// not flood the log. The setting is process-wide. A nil log is ignored.
//
// Only the first call with a non-nil logger takes effect.
func SetLogger(log *slog.Logger) {
	if log == nil {
		return
	}
	setLoggerOnce.Do(func() {
		goredis.SetLogger(&slogAdapter{log: log, now: time.Now, last: make(map[string]time.Time)})
	})
}

// setLoggerOnce guards the process-wide go-redis logger installation.
var setLoggerOnce sync.Once
