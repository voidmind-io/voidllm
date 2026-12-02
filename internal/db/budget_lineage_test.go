package db

import (
	"context"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// rotateForTest rotates oldID and returns the new key record.
func rotateForTest(t *testing.T, d *DB, old *APIKey, plain, createdBy string) *APIKey {
	t.Helper()
	res, err := d.RotateKeyTx(context.Background(), old.ID, FormatTimestamp(time.Now().Add(time.Hour)), CreateAPIKeyParams{
		KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
		KeyType: old.KeyType, Name: "rotated", OrgID: old.OrgID,
		TeamID: old.TeamID, UserID: old.UserID, CreatedBy: createdBy,
	})
	if err != nil {
		t.Fatalf("RotateKeyTx: %v", err)
	}
	return res.NewKey
}

// TestRotateKeyTx_BudgetLineage verifies that a rotated key records the root
// of its lineage as budget_key_id, also across a chain of rotations, and that
// an unrotated key has none.
func TestRotateKeyTx_BudgetLineage(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "lineage-org"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "lineage@example.com", DisplayName: "U"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lineage-team"})
		root := mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
		if root.BudgetKeyID != nil {
			t.Errorf("root BudgetKeyID = %q, want nil", *root.BudgetKeyID)
		}

		second := rotateForTest(t, d, root, "vl_uk_lineage1000000000000000000000000000000000000", user.ID)
		third := rotateForTest(t, d, second, "vl_uk_lineage2000000000000000000000000000000000000", user.ID)
		for name, k := range map[string]*APIKey{"second": second, "third": third} {
			if k.BudgetKeyID == nil || *k.BudgetKeyID != root.ID {
				t.Errorf("%s BudgetKeyID = %v, want %q", name, k.BudgetKeyID, root.ID)
			}
		}

		rec, err := d.LoadActiveKey(context.Background(), third.ID)
		if err != nil {
			t.Fatalf("LoadActiveKey: %v", err)
		}
		if rec.BudgetKeyID != root.ID {
			t.Errorf("KeyRecord.BudgetKeyID = %q, want %q", rec.BudgetKeyID, root.ID)
		}
	})
}

// TestUsageQueries_BudgetLineage verifies that the budget seed and the
// refresh totals attribute the usage of every key of a rotation chain to the
// lineage root, while an unrelated key and an event of a key that is no
// longer in api_keys keep their own ID.
func TestUsageQueries_BudgetLineage(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "lineage-use-org"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "lineage-use@example.com", DisplayName: "U"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lineage-use-team"})
		root := mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
		second := rotateForTest(t, d, root, "vl_uk_lineageuse100000000000000000000000000000000", user.ID)
		third := rotateForTest(t, d, second, "vl_uk_lineageuse200000000000000000000000000000000", user.ID)

		monthStart := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		dayStart := monthStart.Add(48 * time.Hour)
		noon := dayStart.Add(12 * time.Hour)
		cost := func(v float64) *float64 { return &v }
		for _, e := range []seedEvent{
			{id: "l1", keyID: root.ID, orgID: org.ID, userID: user.ID, tokens: 10, cost: cost(0.5), createdAt: monthStart.Add(time.Hour)},
			{id: "l2", keyID: second.ID, orgID: org.ID, userID: user.ID, tokens: 20, cost: cost(0.25), createdAt: noon},
			{id: "l3", keyID: third.ID, orgID: org.ID, userID: user.ID, tokens: 40, cost: cost(0.125), createdAt: noon},
			{id: "l4", keyID: "gone-key", orgID: org.ID, userID: user.ID, tokens: 80, createdAt: noon},
		} {
			insertSeedEvent(t, d, e)
		}

		seed := map[string]int64{}
		for _, r := range querySeedRows(t, d, monthStart, dayStart) {
			seed[r.keyID] += r.tokens
		}
		if len(seed) != 2 || seed[root.ID] != 70 || seed["gone-key"] != 80 {
			t.Errorf("seed tokens by key = %v, want {%s: 70, gone-key: 80}", seed, root.ID)
		}

		totals := queryTotals(t, d, monthStart, time.Time{}, dayStart)
		if len(totals) != 2 {
			t.Fatalf("totals = %+v, want 2 rows", totals)
		}
		got := totals[root.ID+"//"+user.ID]
		if got.tokens != 70 || got.dayTokens != 60 || got.cost != 875_000_000 || got.dayCost != 375_000_000 {
			t.Errorf("lineage totals = %+v, want tokens 70, day tokens 60, cost 875000000, day cost 375000000 nanos", got)
		}
		if g := totals["gone-key//"+user.ID]; g.tokens != 80 {
			t.Errorf("unrelated totals = %+v, want 80 tokens", g)
		}
	})
}
