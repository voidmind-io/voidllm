package db

import (
	"context"
	"testing"

	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// bigTPM exceeds the int32 range to prove the columns are 64 bit on both
// dialects.
const bigTPM = int64(5_000_000_000)

func TestTokensPerMinute_ColumnsExistWithZeroDefaults(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		for _, table := range []string{"organizations", "teams", "api_keys", "org_memberships"} {
			if !columnExists(t, d, table, "tokens_per_minute") {
				t.Errorf("column %s.tokens_per_minute missing", table)
			}
		}
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "tpm-defaults"})
		if org.TokensPerMinute != 0 {
			t.Errorf("new org TokensPerMinute = %d, want 0", org.TokensPerMinute)
		}
	})
}

func TestTokensPerMinute_RoundTripAllScopesAndJoinedLoad(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "tpm-rt", TokensPerMinute: bigTPM})
		if org.TokensPerMinute != bigTPM {
			t.Errorf("created org = %d", org.TokensPerMinute)
		}
		user := mustCreateUser(t, d, CreateUserParams{Email: "tpm-rt@example.com", DisplayName: "U"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "tpm-rt-team", TokensPerMinute: 2000})
		if team.TokensPerMinute != 2000 {
			t.Errorf("created team = %d", team.TokensPerMinute)
		}
		membership := mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: org.ID, UserID: user.ID, Role: "member"})
		if membership.TokensPerMinute != 0 {
			t.Errorf("new membership = %d, want 0", membership.TokensPerMinute)
		}
		membership, err := d.UpdateOrgMembership(ctx, membership.ID, UpdateOrgMembershipParams{TokensPerMinute: ptr(int64(300))})
		if err != nil {
			t.Fatalf("UpdateOrgMembership: %v", err)
		}
		if membership.TokensPerMinute != 300 {
			t.Errorf("updated membership = %d, want 300 (a TPM-only update must write)", membership.TokensPerMinute)
		}

		keyParams := testKeyParams(org.ID, user.ID, team.ID, user.ID)
		keyParams.TokensPerMinute = 100
		key := mustCreateAPIKey(t, d, keyParams)
		if key.TokensPerMinute != 100 {
			t.Errorf("created key = %d", key.TokensPerMinute)
		}

		updatedOrg, err := d.UpdateOrg(ctx, org.ID, UpdateOrgParams{TokensPerMinute: ptr(int64(0))})
		if err != nil || updatedOrg.TokensPerMinute != 0 {
			t.Fatalf("UpdateOrg to 0: %v, %+v", err, updatedOrg)
		}
		if _, err := d.UpdateOrg(ctx, org.ID, UpdateOrgParams{TokensPerMinute: ptr(bigTPM)}); err != nil {
			t.Fatalf("UpdateOrg: %v", err)
		}
		updatedTeam, err := d.UpdateTeam(ctx, team.ID, UpdateTeamParams{TokensPerMinute: ptr(int64(7))})
		if err != nil || updatedTeam.TokensPerMinute != 7 {
			t.Fatalf("UpdateTeam: %v, %+v", err, updatedTeam)
		}
		updatedKey, err := d.UpdateAPIKey(ctx, key.ID, UpdateAPIKeyParams{TokensPerMinute: ptr(int64(250))})
		if err != nil || updatedKey.TokensPerMinute != 250 {
			t.Fatalf("UpdateAPIKey: %v, %+v", err, updatedKey)
		}

		// The joined load resolves all four tiers.
		rec, err := d.LoadActiveKey(ctx, key.ID)
		if err != nil {
			t.Fatalf("LoadActiveKey: %v", err)
		}
		if rec.TokensPerMinute != 250 || rec.OrgTokensPerMinute != bigTPM || rec.TeamTokensPerMinute != 7 || rec.UserTokensPerMinute != 300 {
			t.Errorf("joined load = key %d org %d team %d user %d", rec.TokensPerMinute, rec.OrgTokensPerMinute, rec.TeamTokensPerMinute, rec.UserTokensPerMinute)
		}

		// Rotation copies the key's own TPM; the old key keeps its value.
		plain, err := keygen.Generate(keygen.KeyTypeUser)
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		rotated, err := d.RotateKeyTx(ctx, key.ID, "2099-01-01T00:00:00Z", CreateAPIKeyParams{
			KeyHash: keygen.Hash(plain, testHMACSecret), KeyHint: keygen.Hint(plain), KeyType: keygen.KeyTypeUser,
			Name: "rotated", OrgID: org.ID, UserID: ptr(user.ID), TeamID: ptr(team.ID), CreatedBy: user.ID,
			TokensPerMinute: updatedKey.TokensPerMinute,
		})
		if err != nil {
			t.Fatalf("RotateKeyTx: %v", err)
		}
		if rotated.NewKey.TokensPerMinute != 250 {
			t.Errorf("rotated key TokensPerMinute = %d, want 250", rotated.NewKey.TokensPerMinute)
		}
	})
}

func TestMigration0026_DownThenUp(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "O", Slug: "m0026-updown", TokensPerMinute: 10})

		execInTx(t, d, readMigration0020(t, "0026_tokens_per_minute.down.sql"))
		for _, table := range []string{"organizations", "teams", "api_keys", "org_memberships"} {
			if columnExists(t, d, table, "tokens_per_minute") {
				t.Fatalf("column %s.tokens_per_minute still exists after the down migration", table)
			}
		}
		execInTx(t, d, readMigration0020(t, "0026_tokens_per_minute.up.sql"))
		got, err := d.GetOrg(context.Background(), org.ID)
		if err != nil {
			t.Fatalf("GetOrg after up migration: %v", err)
		}
		if got.TokensPerMinute != 0 {
			t.Errorf("org TokensPerMinute after down+up = %d, want 0", got.TokensPerMinute)
		}
	})
}
