package proxy

import (
	"sync"
	"time"
)

// previewRatePerMinute is the number of PII previews one key may request per
// minute. Previews have their own budget so they never use up the request,
// token or cost limits of the key, yet each one runs the detectors, so they
// are bounded.
const previewRatePerMinute = 60

// previewWindow is the length of the preview limiter's counting window.
const previewWindow = time.Minute

// previewMaxKeys bounds the number of keys counted within one window. When it
// is reached, further keys are refused until the next window, so the map cannot
// grow without limit.
const previewMaxKeys = 10000

// previewLimiter is a small in-memory counter per key id over fixed minute
// windows aligned to the clock. At a window change the whole map is dropped, so
// expired entries cost nothing and no scan is needed. The zero value is ready
// to use with previewRatePerMinute and the wall clock. It is per process and
// holds only key ids and counts, never request content.
type previewLimiter struct {
	mu     sync.Mutex
	window int64
	counts map[string]int
	// limit overrides previewRatePerMinute when positive.
	limit int
	// maxKeys overrides previewMaxKeys when positive.
	maxKeys int
	// now overrides time.Now when set.
	now func() time.Time
}

// allow records one preview for keyID. It reports whether the preview is
// within the limit and, when it is not, how long until the window ends.
func (l *previewLimiter) allow(keyID string) (bool, time.Duration) {
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	limit := previewRatePerMinute
	if l.limit > 0 {
		limit = l.limit
	}
	maxKeys := previewMaxKeys
	if l.maxKeys > 0 {
		maxKeys = l.maxKeys
	}
	window := now.UnixNano() / int64(previewWindow)
	wait := time.Duration((window+1)*int64(previewWindow) - now.UnixNano())

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.counts == nil || l.window != window {
		l.counts = make(map[string]int)
		l.window = window
	}
	n, known := l.counts[keyID]
	if n >= limit || (!known && len(l.counts) >= maxKeys) {
		return false, wait
	}
	l.counts[keyID] = n + 1
	return true, 0
}
