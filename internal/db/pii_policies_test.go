package db

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

func piiTestKey() []byte { return []byte("0123456789abcdef0123456789abcdef") }

func boolPtr(b bool) *bool { return &b }

func TestPIIPolicyCRUD(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := piiTestKey()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-org"})
		other := mustCreateOrg(t, d, CreateOrgParams{Name: "Other", Slug: "pii-other"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Team", Slug: "pii-team"})

		if _, err := d.GetOrgPIIPolicy(ctx, key, org.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get before Put: err = %v, want ErrNotFound", err)
		}
		if err := d.DeleteOrgPIIPolicy(ctx, org.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Delete without policy: err = %v, want ErrNotFound", err)
		}

		pol := piipolicy.Policy{
			Enabled:    boolPtr(true),
			AlwaysMask: []piipolicy.Term{{Term: "Projekt Falke", Type: piipolicy.TypeCustom}},
			NeverMask:  []string{"Schneider"},
		}
		got, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: pol})
		if err != nil {
			t.Fatalf("Put: %v", err)
		}
		if got.Version != 1 || got.Scope != PIIScopeOrg || got.TeamID != "" {
			t.Errorf("created = %+v", got)
		}
		if len(got.Policy.AlwaysMask) != 1 || got.Policy.AlwaysMask[0].Term != "Projekt Falke" || got.Policy.NeverMask[0] != "Schneider" {
			t.Errorf("terms did not round trip: %+v", got.Policy)
		}
		if got.Policy.Enabled == nil || !*got.Policy.Enabled {
			t.Errorf("enabled lost: %+v", got.Policy)
		}

		pol.AlwaysMask = append(pol.AlwaysMask, piipolicy.Term{Term: "Bremen", Type: piipolicy.TypeLocation})
		upd, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: pol})
		if err != nil {
			t.Fatalf("second Put: %v", err)
		}
		if upd.ID != got.ID || upd.Version != 2 || len(upd.Policy.AlwaysMask) != 2 {
			t.Errorf("updated = %+v", upd)
		}

		tp, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeTeam, OrgID: org.ID, TeamID: team.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}})
		if err != nil {
			t.Fatalf("team Put: %v", err)
		}
		if tp.TeamID != team.ID || tp.Version != 1 || len(tp.Policy.AlwaysMask) != 0 {
			t.Errorf("team policy = %+v", tp)
		}
		if _, err := d.GetOrgPIIPolicy(ctx, key, other.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("other org must have no policy: %v", err)
		}
		if g, err := d.GetTeamPIIPolicy(ctx, key, team.ID); err != nil || g.ID != tp.ID {
			t.Errorf("GetTeam = %+v, %v", g, err)
		}

		all, err := d.LoadAllPIIPolicies(ctx, key)
		if err != nil || len(all) != 2 {
			t.Fatalf("LoadAll = %d policies, err %v", len(all), err)
		}

		if err := d.DeleteOrgPIIPolicy(ctx, org.ID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, err := d.GetOrgPIIPolicy(ctx, key, org.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("Get after Delete: %v", err)
		}
		again, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}})
		if err != nil {
			t.Fatalf("Put after Delete: %v", err)
		}
		if again.ID == got.ID || again.Version != 1 {
			t.Errorf("recreated policy must be a new row: %+v", again)
		}
		all, err = d.LoadAllPIIPolicies(ctx, key)
		if err != nil || len(all) != 2 {
			t.Errorf("LoadAll after recreate = %d, err %v", len(all), err)
		}
	})
}

// TestPIIPolicyStoredWithoutTerms reads the raw columns: the policy JSON has no
// terms and the term column is ciphertext that holds no plaintext term.
func TestPIIPolicyStoredWithoutTerms(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := piiTestKey()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-raw"})
		_, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{
			Scope: PIIScopeOrg, OrgID: org.ID,
			Policy: piipolicy.Policy{
				Enabled:    boolPtr(true),
				AlwaysMask: []piipolicy.Term{{Term: "Geheimprojekt", Type: piipolicy.TypeCustom}},
				NeverMask:  []string{"Kuechenchef"},
			},
		})
		if err != nil {
			t.Fatalf("Put: %v", err)
		}
		var settings string
		var enc *string
		q := d.newQueryArgs()
		row := d.sql.QueryRowContext(ctx, "SELECT policy, terms_encrypted FROM pii_policies WHERE org_id = "+q.bind(org.ID), q.args...)
		if err := row.Scan(&settings, &enc); err != nil {
			t.Fatalf("scan: %v", err)
		}
		for _, secret := range []string{"Geheimprojekt", "Kuechenchef", "always_mask", "never_mask"} {
			if strings.Contains(settings, secret) {
				t.Errorf("policy column contains %q: %s", secret, settings)
			}
		}
		if enc == nil || *enc == "" {
			t.Fatal("terms_encrypted is empty")
		}
		for _, secret := range []string{"Geheimprojekt", "Kuechenchef"} {
			if strings.Contains(*enc, secret) {
				t.Errorf("terms_encrypted contains plaintext %q", secret)
			}
		}

		if _, err := d.GetOrgPIIPolicy(ctx, []byte("ffffffffffffffffffffffffffffffff"), org.ID); err == nil {
			t.Error("reading with the wrong key must fail")
		}
		if _, err := d.LoadAllPIIPolicies(ctx, []byte("ffffffffffffffffffffffffffffffff")); err == nil {
			t.Error("LoadAll with the wrong key must fail")
		}
	})
}

func TestPIIPolicyNoTermsStoresNull(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-null"})
		if _, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}}); err != nil {
			t.Fatalf("Put: %v", err)
		}
		var enc *string
		q := d.newQueryArgs()
		if err := d.sql.QueryRowContext(ctx, "SELECT terms_encrypted FROM pii_policies WHERE org_id = "+q.bind(org.ID), q.args...).Scan(&enc); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if enc != nil {
			t.Errorf("terms_encrypted = %q, want NULL", *enc)
		}
		// Dropping the terms of an existing policy clears the column.
		if _, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: "x", Type: "NAME"}}}}); err != nil {
			t.Fatalf("Put with terms: %v", err)
		}
		if _, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{}}); err != nil {
			t.Fatalf("Put without terms: %v", err)
		}
		q = d.newQueryArgs()
		if err := d.sql.QueryRowContext(ctx, "SELECT terms_encrypted FROM pii_policies WHERE org_id = "+q.bind(org.ID), q.args...).Scan(&enc); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if enc != nil {
			t.Error("terms_encrypted must be NULL after the terms were removed")
		}
	})
}

func TestPIIPolicyScopeChecks(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-scope"})
		cases := []PutPIIPolicyParams{
			{Scope: PIIScopeOrg, OrgID: org.ID, TeamID: "t"},
			{Scope: PIIScopeTeam, OrgID: org.ID},
			{Scope: "global", OrgID: org.ID},
		}
		for _, p := range cases {
			if _, err := d.PutPIIPolicy(ctx, piiTestKey(), p); err == nil {
				t.Errorf("Put(%+v) must fail", p)
			}
		}
		if _, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: "missing"}); !errors.Is(err, ErrForeignKey) {
			t.Errorf("unknown org: err = %v, want ErrForeignKey", err)
		}
	})
}

// TestLoadAllPIIPoliciesSkipsDeletedOwners checks that a policy of a deleted
// team does not reach the cache.
func TestLoadAllPIIPoliciesSkipsDeletedOwners(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := piiTestKey()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-del"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Team", Slug: "pii-del-team"})
		if _, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeTeam, OrgID: org.ID, TeamID: team.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}}); err != nil {
			t.Fatalf("Put: %v", err)
		}
		if err := d.DeleteTeam(ctx, team.ID); err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		all, err := d.LoadAllPIIPolicies(ctx, key)
		if err != nil || len(all) != 0 {
			t.Errorf("LoadAll = %d, err %v; a deleted team's policy must not load", len(all), err)
		}
	})
}

func TestMigration0036_DownThenUp(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		for _, table := range []string{"pii_policies", "pii_usage_hourly"} {
			if !columnExists(t, d, table, "org_id") {
				t.Fatalf("table %s missing after the up migration", table)
			}
		}
		execInTx(t, d, readMigration0020(t, "0036_pii_governance.down.sql"))
		for _, table := range []string{"pii_policies", "pii_usage_hourly"} {
			if columnExists(t, d, table, "org_id") {
				t.Fatalf("table %s still exists after the down migration", table)
			}
		}
		execInTx(t, d, readMigration0020(t, "0036_pii_governance.up.sql"))
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-m0036"})
		if _, err := d.PutPIIPolicy(context.Background(), piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}}); err != nil {
			t.Fatalf("Put after down and up: %v", err)
		}
	})
}

// TestPutPIIPolicyConcurrentSoftDeleteIsConflict simulates a soft delete that
// lands between the select and the update: the update then touches no row and
// the write must report ErrConflict, not succeed silently. SQLite only: the
// trigger makes the update skip the row, as a concurrent delete would.
func TestPutPIIPolicyConcurrentSoftDeleteIsConflict(t *testing.T) {
	t.Parallel()
	d := openMigratedDB(t)
	ctx := context.Background()
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-race"})
	if _, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if _, err := d.sql.ExecContext(ctx, "CREATE TRIGGER skip_pii_update BEFORE UPDATE ON pii_policies BEGIN SELECT RAISE(IGNORE); END"); err != nil {
		t.Fatalf("trigger: %v", err)
	}
	_, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{Enabled: boolPtr(false)}})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("err = %v, want ErrConflict", err)
	}
}
