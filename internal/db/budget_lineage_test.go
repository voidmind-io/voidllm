package db

import (
	"context"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// rotateForTest rotates oldID and returns the new key record.
func rotateForTest(t *testing.T, d *DB, old *APIKey, plain, createdBy string) *APIKey {
	t.Helper()
	res, err := d.RotateKeyTx(context.Background(), old.ID, FormatTimestamp(time.Now().Add(time.Hour)), CreateAPIKeyParams{
		KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain),
		KeyType: old.KeyType, Name: "rotated", OrgID: old.OrgID,
		TeamID: old.TeamID, UserID: old.UserID, CreatedBy: createdBy,
		DailyTokenLimit: old.DailyTokenLimit, MonthlyTokenLimit: old.MonthlyTokenLimit, RequestsPerMinute: old.RequestsPerMinute,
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

// TestUsageQueries_BudgetLineageAfterRootDeleted verifies that the seed and
// totals queries still attribute the usage of a soft-deleted root key to its
// lineage.
func TestUsageQueries_BudgetLineageAfterRootDeleted(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "lineage-del-org"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "lineage-del@example.com", DisplayName: "U"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lineage-del-team"})
		root := mustCreateAPIKey(t, d, testKeyParams(org.ID, user.ID, team.ID, user.ID))
		second := rotateForTest(t, d, root, "vl_uk_lineagedel100000000000000000000000000000000", user.ID)
		third := rotateForTest(t, d, second, "vl_uk_lineagedel200000000000000000000000000000000", user.ID)

		monthStart := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		dayStart := monthStart.Add(48 * time.Hour)
		for _, e := range []seedEvent{
			{id: "d1", keyID: root.ID, orgID: org.ID, userID: user.ID, tokens: 10, createdAt: monthStart.Add(time.Hour)},
			{id: "d2", keyID: third.ID, orgID: org.ID, userID: user.ID, tokens: 20, createdAt: dayStart.Add(time.Hour)},
		} {
			insertSeedEvent(t, d, e)
		}
		if err := d.DeleteAPIKey(context.Background(), root.ID); err != nil {
			t.Fatalf("DeleteAPIKey: %v", err)
		}
		if err := d.DeleteAPIKey(context.Background(), second.ID); err != nil {
			t.Fatalf("DeleteAPIKey: %v", err)
		}

		seed := map[string]int64{}
		for _, r := range querySeedRows(t, d, monthStart, dayStart) {
			seed[r.keyID] += r.tokens
		}
		if len(seed) != 1 || seed[root.ID] != 30 {
			t.Errorf("seed tokens by key = %v, want {%s: 30}", seed, root.ID)
		}
		totals := queryTotals(t, d, monthStart, time.Time{}, dayStart)
		if got := totals[root.ID+"//"+user.ID]; len(totals) != 1 || got.tokens != 30 || got.dayTokens != 20 {
			t.Errorf("totals = %+v, want one lineage row with 30 tokens, 20 today", totals)
		}
	})
}

// TestUpdateAPIKey_AppliesBudgetLimitsToLineage verifies that changing a token
// or cost limit is written to the other active keys of the lineage, while
// request rate limits, deleted keys and unrelated keys stay untouched.
func TestUpdateAPIKey_AppliesBudgetLimitsToLineage(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "lineage-upd-org"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "lineage-upd@example.com", DisplayName: "U"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lineage-upd-team"})
		params := testKeyParams(org.ID, user.ID, team.ID, user.ID)
		params.DailyTokenLimit = 100
		params.MonthlyTokenLimit = 1000
		params.RequestsPerMinute = 5
		root := mustCreateAPIKey(t, d, params)
		second := rotateForTest(t, d, root, "vl_uk_lineageupd100000000000000000000000000000000", user.ID)
		third := rotateForTest(t, d, second, "vl_uk_lineageupd200000000000000000000000000000000", user.ID)
		if err := d.DeleteAPIKey(ctx, second.ID); err != nil {
			t.Fatalf("DeleteAPIKey: %v", err)
		}
		otherParams := params
		otherParams.KeyHash = keygen.Hash("vl_uk_unrelated0000000000000000000000000000000000", testHMACSecret)
		other := mustCreateAPIKey(t, d, otherParams)

		daily, cost, rpm := int64(40), money.Micros(5_000_000), 9
		if _, err := d.UpdateAPIKey(ctx, third.ID, UpdateAPIKeyParams{
			DailyTokenLimit: &daily, DailyCostLimit: &cost, RequestsPerMinute: &rpm,
		}); err != nil {
			t.Fatalf("UpdateAPIKey: %v", err)
		}

		get := func(id string) *APIKey {
			k, err := d.GetAPIKey(ctx, id)
			if err != nil {
				t.Fatalf("GetAPIKey(%s): %v", id, err)
			}
			return k
		}
		if k := get(root.ID); k.DailyTokenLimit != 40 || k.DailyCostLimit != cost || k.MonthlyTokenLimit != 1000 || k.RequestsPerMinute != 5 {
			t.Errorf("root = daily %d cost %d monthly %d rpm %d, want 40, %d, 1000, 5", k.DailyTokenLimit, k.DailyCostLimit, k.MonthlyTokenLimit, k.RequestsPerMinute, cost)
		}
		if k := get(third.ID); k.DailyTokenLimit != 40 || k.RequestsPerMinute != 9 {
			t.Errorf("edited key = daily %d rpm %d, want 40, 9", k.DailyTokenLimit, k.RequestsPerMinute)
		}
		if k, err := d.sqlGetAPIKeyIncludingDeleted(ctx, second.ID); err != nil || k.DailyTokenLimit != 100 {
			t.Errorf("deleted key = %+v, %v, want daily limit untouched at 100", k, err)
		}
		if k := get(other.ID); k.DailyTokenLimit != 100 {
			t.Errorf("unrelated key daily limit = %d, want 100", k.DailyTokenLimit)
		}

		siblings, err := d.ListBudgetLineageKeys(ctx, third.ID)
		if err != nil {
			t.Fatalf("ListBudgetLineageKeys: %v", err)
		}
		if len(siblings) != 1 || siblings[0].ID != root.ID {
			t.Errorf("lineage siblings = %+v, want only the root key", siblings)
		}
	})
}

// sqlGetAPIKeyIncludingDeleted reads a key row regardless of soft deletion.
func (d *DB) sqlGetAPIKeyIncludingDeleted(ctx context.Context, id string) (*APIKey, error) {
	row := d.sql.QueryRowContext(ctx, "SELECT "+apiKeySelectColumns+" FROM api_keys WHERE id = "+d.dialect.Placeholder(1), id)
	return scanAPIKey(row)
}

// TestRotateKeyTx_UsesLimitsOfOldRowInTransaction verifies that the new key
// takes the budget limits the old key holds when the rotation runs, not the
// ones in the params (read before the transaction), so a limit change made in
// between is not lost.
func TestRotateKeyTx_UsesLimitsOfOldRowInTransaction(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "lineage-race-org"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "lineage-race@example.com", DisplayName: "U"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lineage-race-team"})
		params := testKeyParams(org.ID, user.ID, team.ID, user.ID)
		params.DailyTokenLimit = 100
		root := mustCreateAPIKey(t, d, params)

		stale := root // the limits a handler read before the concurrent edit
		daily := int64(40)
		if _, err := d.UpdateAPIKey(ctx, root.ID, UpdateAPIKeyParams{DailyTokenLimit: &daily}); err != nil {
			t.Fatalf("UpdateAPIKey: %v", err)
		}
		res, err := d.RotateKeyTx(ctx, root.ID, FormatTimestamp(time.Now().Add(time.Hour)), CreateAPIKeyParams{
			KeyHash: keygen.Hash("vl_uk_lineagerace0000000000000000000000000000000000", testHMACSecret),
			KeyHint: "hint", KeyType: stale.KeyType, Name: "rotated", OrgID: stale.OrgID,
			TeamID: stale.TeamID, UserID: stale.UserID, CreatedBy: user.ID,
			DailyTokenLimit: stale.DailyTokenLimit,
		})
		if err != nil {
			t.Fatalf("RotateKeyTx: %v", err)
		}
		if res.NewKey.DailyTokenLimit != 40 {
			t.Errorf("new key daily limit = %d, want 40 (the old row's current value)", res.NewKey.DailyTokenLimit)
		}
	})
}

// TestUpdateAPIKey_BudgetLimitsReachExpiredLineageKey verifies that an expired
// but not deleted key of the lineage gets the new budget limits too, so it
// never comes back with stale ones.
func TestUpdateAPIKey_BudgetLimitsReachExpiredLineageKey(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "lineage-exp-org"})
		user := mustCreateUser(t, d, CreateUserParams{Email: "lineage-exp@example.com", DisplayName: "U"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lineage-exp-team"})
		params := testKeyParams(org.ID, user.ID, team.ID, user.ID)
		params.DailyTokenLimit = 100
		root := mustCreateAPIKey(t, d, params)
		second := rotateForTest(t, d, root, "vl_uk_lineageexp100000000000000000000000000000000", user.ID)

		past := FormatTimestamp(time.Now().Add(-time.Hour))
		if _, err := d.UpdateAPIKey(ctx, root.ID, UpdateAPIKeyParams{ExpiresAt: &past}); err != nil {
			t.Fatalf("expire root: %v", err)
		}
		daily := int64(7)
		if _, err := d.UpdateAPIKey(ctx, second.ID, UpdateAPIKeyParams{DailyTokenLimit: &daily}); err != nil {
			t.Fatalf("UpdateAPIKey: %v", err)
		}
		got, err := d.GetAPIKey(ctx, root.ID)
		if err != nil {
			t.Fatalf("GetAPIKey: %v", err)
		}
		if got.DailyTokenLimit != 7 {
			t.Errorf("expired root daily limit = %d, want 7", got.DailyTokenLimit)
		}
	})
}
