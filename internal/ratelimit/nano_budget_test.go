package ratelimit

import (
	"context"
	"errors"
	"testing"

	"github.com/voidmind-io/voidllm/internal/money"
)

// TestNanoCost_SubMicroRequestsAccumulate verifies, for both backends, that
// requests costing less than half a micro-unit still count towards a cost
// budget: 30 requests of 0.08 micro-units exceed a limit of 1 micro-unit.
func TestNanoCost_SubMicroRequestsAccumulate(t *testing.T) {
	s := Scopes{KeyID: "k", OrgID: "o"}
	limits := ScopeLimits{Org: Limits{DailyCostLimit: 1}}
	perRequest := money.NanosFromCost(0.00000008)
	if perRequest != 80 {
		t.Fatalf("NanosFromCost(0.00000008) = %d, want 80", perRequest)
	}

	costBackends(t, func(t *testing.T, c BudgetCounter) {
		for i := range 12 {
			c.Add(context.Background(), s, Usage{CostNanos: perRequest})
			if err := checkTokens(c, s, limits); err != nil {
				t.Fatalf("Check() after %d requests (960 nanos) = %v, want nil", i+1, err)
			}
		}
		for i := 12; i < 30; i++ {
			c.Add(context.Background(), s, Usage{CostNanos: perRequest})
		}
		if err := checkTokens(c, s, limits); !errors.Is(err, ErrCostBudgetExceeded) {
			t.Fatalf("Check() after 30 requests (2400 nanos) = %v, want ErrCostBudgetExceeded", err)
		}
	})
}

// TestNanoCost_HaikuSizedRequestsSumExactly verifies that 1000 requests of
// 3.2 micro-units sum to exactly 3200 micro-units on both backends.
func TestNanoCost_HaikuSizedRequestsSumExactly(t *testing.T) {
	s := Scopes{KeyID: "k", OrgID: "o"}
	perRequest := money.NanosFromCost(0.0000032)
	if perRequest != 3200 {
		t.Fatalf("NanosFromCost(0.0000032) = %d, want 3200", perRequest)
	}

	costBackends(t, func(t *testing.T, c BudgetCounter) {
		for range 1000 {
			c.Add(context.Background(), s, Usage{CostNanos: perRequest})
		}
		snap, err := c.Snapshot(context.Background(), []string{OrgScope("o")})
		if err != nil {
			t.Fatalf("Snapshot() error = %v", err)
		}
		got := snap[OrgScope("o")].Daily.CostNanos
		if got != 3_200_000 {
			t.Fatalf("daily cost = %d nanos, want 3200000", got)
		}
		if micros := money.NanosToMicros(got); micros != 3200 {
			t.Errorf("daily cost = %d micros, want 3200", micros)
		}
		if err := checkTokens(c, s, ScopeLimits{Org: Limits{DailyCostLimit: 3201}}); err != nil {
			t.Errorf("Check() at 3200 of 3201 micros = %v, want nil", err)
		}
		if err := checkTokens(c, s, ScopeLimits{Org: Limits{DailyCostLimit: 3200}}); !errors.Is(err, ErrCostBudgetExceeded) {
			t.Errorf("Check() at 3200 of 3200 micros = %v, want ErrCostBudgetExceeded", err)
		}
	})
}

// TestNanoCost_SeedKeepsSubMicroPrecision verifies that seeding from stored
// events counts sub-micro costs like the live path does.
func TestNanoCost_SeedKeepsSubMicroPrecision(t *testing.T) {
	t.Parallel()

	tc := NewMemoryBudgetCounter()
	rows := make([]seedRow, 0, 30)
	for range 30 {
		rows = append(rows, seedRow{keyID: "k", orgID: "o", tokens: 1, cost: 0.00000008})
	}
	if err := tc.Seed(context.Background(), &fakeUsageSeeder{rows: rows}); err != nil {
		t.Fatalf("Seed() error = %v", err)
	}
	if err := checkTokens(tc, Scopes{KeyID: "k", OrgID: "o"}, ScopeLimits{Org: Limits{MonthlyCostLimit: 1}}); !errors.Is(err, ErrCostBudgetExceeded) {
		t.Fatalf("Check() after seeding 2400 nanos = %v, want ErrCostBudgetExceeded", err)
	}
}

// TestRedisBudgetCounter_IgnoresLegacyMicroCounters verifies that a field an
// older instance wrote under the pre-nano "cost" key is never summed with the
// nano-unit counters.
func TestRedisBudgetCounter_IgnoresLegacyMicroCounters(t *testing.T) {
	env := newRedisBudgetEnv(t)
	c, _ := env.counter(t, &fakeUsageSeeder{})
	s := Scopes{KeyID: "k", OrgID: "o"}

	env.mr.HSet(env.key("cost", redisTestDay, "org:o"), "old-instance", "999999999")
	env.mr.HSet(env.key("cost", redisTestMonth, "org:o"), "old-instance", "999999999")

	c.Add(context.Background(), s, Usage{CostNanos: 500})
	flushNow(c)

	if got := env.sum(t, env.key("costn", redisTestDay, "org:o")); got != 500 {
		t.Fatalf("nano counter = %d, want 500 without the legacy field", got)
	}
	if err := checkTokens(c, s, ScopeLimits{Org: Limits{DailyCostLimit: 1, MonthlyCostLimit: 1}}); err != nil {
		t.Fatalf("Check() = %v, want nil: the legacy micro counter must not count", err)
	}
}

// TestNanoCost_TotalsSaturateInsteadOfWrapping verifies that adding more
// maximal events than int64 can hold keeps the counter at its maximum on
// both backends, so a budget stays exceeded.
func TestNanoCost_TotalsSaturateInsteadOfWrapping(t *testing.T) {
	s := Scopes{KeyID: "k", OrgID: "o"}
	maxEvent := money.NanosFromCost(1e30)
	if maxEvent != money.MaxEventNanos {
		t.Fatalf("NanosFromCost(1e30) = %d, want %d", maxEvent, money.MaxEventNanos)
	}

	costBackends(t, func(t *testing.T, c BudgetCounter) {
		for range 10_000 {
			c.Add(context.Background(), s, Usage{CostNanos: maxEvent})
		}
		snap, err := c.Snapshot(context.Background(), []string{OrgScope("o")})
		if err != nil {
			t.Fatalf("Snapshot() error = %v", err)
		}
		if got := snap[OrgScope("o")].Daily.CostNanos; got != money.MaxNanos {
			t.Fatalf("daily cost = %d after 10000 maximal events, want exactly %d", got, money.MaxNanos)
		}
		if err := checkTokens(c, s, ScopeLimits{Org: Limits{DailyCostLimit: int64(money.MaxMicros)}}); !errors.Is(err, ErrCostBudgetExceeded) {
			t.Fatalf("Check() = %v, want ErrCostBudgetExceeded", err)
		}
	})
}

// TestAddSat verifies that addSat saturates instead of wrapping.
func TestAddSat(t *testing.T) {
	t.Parallel()

	maxInt64 := money.MaxNanos
	for _, tc := range []struct{ a, b, want int64 }{
		{1, 2, 3},
		{maxInt64, 1, maxInt64},
		{maxInt64 - 1, 1, maxInt64},
		{maxInt64 - 1, 5, maxInt64},
		{0, maxInt64, maxInt64},
		{maxInt64, maxInt64, maxInt64},
	} {
		if got := addSat(tc.a, tc.b); got != tc.want {
			t.Errorf("addSat(%d, %d) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
