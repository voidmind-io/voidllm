package ratelimit

import (
	"context"
	"sync/atomic"
	"testing"
)

// TestRedisBudgetCounter_Permit checks that a counter whose permit is
// withdrawn keeps enforcing budgets without touching Redis, and writes what it
// recorded meanwhile once the permit is back.
func TestRedisBudgetCounter_Permit(t *testing.T) {
	env := newRedisBudgetEnv(t)
	c, _ := env.newCounter(t, &fakeUsageSeeder{})
	var permitted atomic.Bool
	permitted.Store(true)
	c.SetPermit(permitted.Load)
	env.start(t, c)

	s := Scopes{KeyID: "k", OrgID: "o"}
	limits := ScopeLimits{Org: Limits{DailyTokenLimit: 100}}
	orgDay := env.key("tok", redisTestDay, "org:o")

	addTokens(c, s, 40)
	flushNow(c)
	if got := env.sum(t, orgDay); got != 40 {
		t.Fatalf("shared total = %d, want 40", got)
	}

	permitted.Store(false)
	commands := env.countDataCommands()
	addTokens(c, s, 70)
	flushNow(c)
	c.flush(context.Background(), true)
	c.probeIfDegraded(context.Background())
	if err := checkTokens(c, s, limits); err == nil {
		t.Error("Check() = nil, want the budget enforced from the local values (110 of 100)")
	}
	if got := snapshotOf(t, c, "org:o").Daily.Tokens; got != 110 {
		t.Errorf("Snapshot() = %d, want 110", got)
	}
	if got := commands(); got != 0 {
		t.Errorf("redis received %d commands without a permit, want 0", got)
	}

	permitted.Store(true)
	flushNow(c)
	if got := env.sum(t, orgDay); got != 110 {
		t.Errorf("shared total after the permit came back = %d, want 110", got)
	}
}
