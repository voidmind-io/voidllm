package app

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
)

func TestEvictStaleThrottles_CoversTheOAuthCallbackThrottle(t *testing.T) {
	t.Parallel()
	var now atomic.Int64
	now.Store(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()).UTC() }
	a := &Application{
		loginThrottle:         auth.NewLoginThrottleWithClock(clock),
		oauthCallbackThrottle: auth.NewLoginThrottleWithClock(clock),
	}
	for _, ip := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"} {
		_ = a.loginThrottle.Allow(ip, "")
		_ = a.oauthCallbackThrottle.Allow(ip, "")
	}
	if a.loginThrottle.TrackedIPs() != 3 || a.oauthCallbackThrottle.TrackedIPs() != 3 {
		t.Fatalf("tracked = %d and %d, want 3 and 3", a.loginThrottle.TrackedIPs(), a.oauthCallbackThrottle.TrackedIPs())
	}
	a.evictStaleThrottles()
	if a.oauthCallbackThrottle.TrackedIPs() != 3 {
		t.Errorf("entries of the current window were evicted")
	}
	now.Add(int64(2 * time.Minute))
	a.evictStaleThrottles()
	if got := a.loginThrottle.TrackedIPs(); got != 0 {
		t.Errorf("login throttle still tracks %d addresses", got)
	}
	if got := a.oauthCallbackThrottle.TrackedIPs(); got != 0 {
		t.Errorf("callback throttle still tracks %d addresses after the window passed", got)
	}
}
