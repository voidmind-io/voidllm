// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package ratelimit

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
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

// TestRedisBudgetCounter_PermitKeepsSharedTotals checks that usage of another
// instance, known only from Redis, still counts once the permit is withdrawn,
// not beyond its window, and that Redis wins again once the permit is back.
func TestRedisBudgetCounter_PermitKeepsSharedTotals(t *testing.T) {
	env := newRedisBudgetEnv(t)
	other, _ := env.counter(t, &fakeUsageSeeder{})
	c, _ := env.newCounter(t, &fakeUsageSeeder{})
	var permitted atomic.Bool
	permitted.Store(true)
	c.SetPermit(permitted.Load)
	env.start(t, c)

	s := Scopes{KeyID: "k", OrgID: "o"}
	limits := ScopeLimits{Org: Limits{DailyTokenLimit: 100}}
	addTokens(other, s, 120)
	flushNow(other)
	if err := checkTokens(c, s, limits); err == nil {
		t.Fatal("Check() = nil, want the shared total to reject")
	}
	// A snapshot reads all four counters of the scope.
	if got := snapshotOf(t, c, "org:o").Monthly.Tokens; got != 120 {
		t.Fatalf("monthly Snapshot() = %d, want 120", got)
	}

	permitted.Store(false)
	commands := env.countDataCommands()
	if err := checkTokens(c, s, limits); err == nil {
		t.Error("Check() without permit = nil, want the last shared total to reject")
	}
	if got := snapshotOf(t, c, "org:o").Daily.Tokens; got != 120 {
		t.Errorf("Snapshot() without permit = %d, want 120", got)
	}
	if got := commands(); got != 0 {
		t.Errorf("redis received %d commands without a permit, want 0", got)
	}

	// The next day the daily sum is gone and the monthly one still counts.
	env.setTime(redisTestNow.Add(24 * time.Hour))
	if err := checkTokens(c, s, limits); err != nil {
		t.Errorf("Check() on the next day = %v, want nil", err)
	}
	if got := snapshotOf(t, c, "org:o").Monthly.Tokens; got != 120 {
		t.Errorf("monthly Snapshot() on the next day = %d, want 120", got)
	}

	// With the permit back Redis counts again, also when it says less.
	env.setTime(redisTestNow)
	permitted.Store(true)
	if got := snapshotOf(t, c, "org:o").Daily.Tokens; got != 120 {
		t.Fatalf("Snapshot() with the permit back = %d, want 120", got)
	}
	env.mr.FlushAll()
	if err := checkTokens(c, s, limits); err != nil {
		t.Errorf("Check() on an emptied Redis = %v, want nil", err)
	}
	permitted.Store(false)
	if err := checkTokens(c, s, limits); err != nil {
		t.Errorf("Check() without permit after the reset = %v, want nil", err)
	}
}
