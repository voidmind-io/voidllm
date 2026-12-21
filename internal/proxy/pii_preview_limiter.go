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

// previewLimiter is a small fixed-window, in-memory counter per key id. The
// zero value is ready to use with previewRatePerMinute and the wall clock. It
// is per process and holds only key ids and counts, never request content.
type previewLimiter struct {
	mu      sync.Mutex
	windows map[string]previewCount
	// limit overrides previewRatePerMinute when positive.
	limit int
	// now overrides time.Now when set.
	now func() time.Time
}

// previewCount is the count of one key within the window that began at start.
type previewCount struct {
	start time.Time
	n     int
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

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = make(map[string]previewCount)
	}
	for id, w := range l.windows {
		if now.Sub(w.start) >= previewWindow {
			delete(l.windows, id)
		}
	}
	w, ok := l.windows[keyID]
	if !ok {
		w = previewCount{start: now}
	}
	if w.n >= limit {
		return false, previewWindow - now.Sub(w.start)
	}
	w.n++
	l.windows[keyID] = w
	return true, 0
}
