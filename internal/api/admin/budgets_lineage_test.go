package admin_test

import (
	"context"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// TestBudgetStatus_RotatedKeyShowsSharedUsage verifies that after a rotation
// the new key's budget row shows the usage counted under the lineage root, and
// that the old key (still in its grace period) shows the same figure.
func TestBudgetStatus_RotatedKeyShowsSharedUsage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	f := newBudgetFixture(t, "BudgetLineage", true, now, nil)

	plain, err := keygen.Generate(keygen.KeyTypeUser)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	res, err := f.database.RotateKeyTx(ctx, f.keyB.ID, db.FormatTimestamp(now.Add(time.Hour)), db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
		KeyType: f.keyB.KeyType, Name: "keyB-rotated", OrgID: f.keyB.OrgID, UserID: f.keyB.UserID,
		DailyTokenLimit: f.keyB.DailyTokenLimit, CreatedBy: f.userA.ID,
	})
	if err != nil {
		t.Fatalf("RotateKeyTx: %v", err)
	}

	if res.NewKey.BudgetKeyID == nil || *res.NewKey.BudgetKeyID != f.keyB.ID {
		t.Fatalf("new key BudgetKeyID = %v, want %q", res.NewKey.BudgetKeyID, f.keyB.ID)
	}

	// Usage of the old key, counted under the lineage root.
	f.counter.Add(ctx, ratelimit.Scopes{KeyID: f.keyB.ID, BudgetKeyID: f.keyB.ID, OrgID: f.org.ID}, ratelimit.Usage{Tokens: 30})

	member := f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "mb", UserID: f.userB.ID})
	got := f.status(t, member)
	for _, id := range []string{f.keyB.ID, res.NewKey.ID} {
		found := false
		for _, e := range got.Budgets {
			if e.Scope == "key" && e.ScopeID == id && e.Metric == "tokens" && e.Window == "daily" {
				found = true
				if e.Used != "30" || e.Limit != "50" {
					t.Errorf("key %s daily tokens = used %s limit %s, want 30 of 50", id, e.Used, e.Limit)
				}
			}
		}
		if !found {
			t.Errorf("no daily token budget entry for key %s in %+v", id, got.Budgets)
		}
	}
}
