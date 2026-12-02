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
