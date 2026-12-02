package ratelimit

import (
	"context"
	"errors"
	"testing"
)

// TestBudgetKeyID_SharedAcrossKeyIDs verifies, for both backends, that two
// keys with the same BudgetKeyID share one key budget while their own KeyIDs
// differ, and that a key without BudgetKeyID uses its own ID.
func TestBudgetKeyID_SharedAcrossKeyIDs(t *testing.T) {
	limits := ScopeLimits{Key: Limits{DailyTokenLimit: 100}}
	oldKey := Scopes{KeyID: "old", BudgetKeyID: "old", OrgID: "o"}
	newKey := Scopes{KeyID: "new", BudgetKeyID: "old", OrgID: "o"}
	other := Scopes{KeyID: "other", OrgID: "o"}

	costBackends(t, func(t *testing.T, c BudgetCounter) {
		c.Add(context.Background(), oldKey, Usage{Tokens: 60})
		c.Add(context.Background(), newKey, Usage{Tokens: 40})

		if err := checkTokens(c, newKey, limits); !errors.Is(err, ErrTokenBudgetExceeded) {
			t.Errorf("Check(new key) = %v, want ErrTokenBudgetExceeded", err)
		}
		if err := checkTokens(c, oldKey, limits); !errors.Is(err, ErrTokenBudgetExceeded) {
			t.Errorf("Check(old key) = %v, want ErrTokenBudgetExceeded", err)
		}
		if err := checkTokens(c, other, limits); err != nil {
			t.Errorf("Check(unrelated key) = %v, want nil", err)
		}
		snap, err := c.Snapshot(context.Background(), []string{KeyScope("old"), KeyScope("new")})
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		if got := snap[KeyScope("old")].Daily.Tokens; got != 100 {
			t.Errorf("lineage counter = %d tokens, want 100", got)
		}
		if got := snap[KeyScope("new")].Daily.Tokens; got != 0 {
			t.Errorf("counter under the new key's own ID = %d tokens, want 0", got)
		}
	})
}

// TestBudgetKeyID_CostAndMonthlyTokensShared verifies, for both backends, that
// the daily cost budget and the monthly token budget of a lineage are shared
// between its keys.
func TestBudgetKeyID_CostAndMonthlyTokensShared(t *testing.T) {
	oldKey := Scopes{KeyID: "old", BudgetKeyID: "old", OrgID: "o"}
	newKey := Scopes{KeyID: "new", BudgetKeyID: "old", OrgID: "o"}

	costBackends(t, func(t *testing.T, c BudgetCounter) {
		c.Add(context.Background(), oldKey, Usage{Tokens: 60, CostNanos: 600_000})
		c.Add(context.Background(), newKey, Usage{Tokens: 40, CostNanos: 400_000})

		cost := ScopeLimits{Key: Limits{DailyCostLimit: 1000}}
		if err := checkTokens(c, newKey, cost); !errors.Is(err, ErrCostBudgetExceeded) {
			t.Errorf("daily cost Check(new key) = %v, want ErrCostBudgetExceeded", err)
		}
		if err := checkTokens(c, oldKey, cost); !errors.Is(err, ErrCostBudgetExceeded) {
			t.Errorf("daily cost Check(old key) = %v, want ErrCostBudgetExceeded", err)
		}
		monthly := ScopeLimits{Key: Limits{MonthlyTokenLimit: 100}}
		if err := checkTokens(c, newKey, monthly); !errors.Is(err, ErrTokenBudgetExceeded) {
			t.Errorf("monthly tokens Check(new key) = %v, want ErrTokenBudgetExceeded", err)
		}
		if err := checkTokens(c, oldKey, monthly); !errors.Is(err, ErrTokenBudgetExceeded) {
			t.Errorf("monthly tokens Check(old key) = %v, want ErrTokenBudgetExceeded", err)
		}
		below := ScopeLimits{Key: Limits{DailyCostLimit: 1001, MonthlyTokenLimit: 101}}
		if err := checkTokens(c, newKey, below); err != nil {
			t.Errorf("Check below both limits = %v, want nil", err)
		}
	})
}
