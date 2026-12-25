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
		if err := d.DeleteOrgPIIPolicy(ctx, org.ID, nil); !errors.Is(err, ErrNotFound) {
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
		upd, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: pol, ExpectedVersion: got.Version, ExpectedID: got.ID})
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

		snap, err := d.LoadPIIPolicySnapshot(ctx, key)
		all := snap.Entries
		if err != nil || len(all) != 2 {
			t.Fatalf("LoadAll = %d policies, err %v", len(all), err)
		}

		if err := d.DeleteOrgPIIPolicy(ctx, org.ID, nil); err != nil {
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
		snap, err = d.LoadPIIPolicySnapshot(ctx, key)
		all = snap.Entries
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
		snap, err := d.LoadPIIPolicySnapshot(ctx, []byte("ffffffffffffffffffffffffffffffff"))
		if err != nil || len(snap.Entries) != 1 || !snap.Entries[0].Unreadable || len(snap.Entries[0].Policy.AlwaysMask) != 0 {
			t.Errorf("load with the wrong key: entries %d, err %v, want one unreadable entry without terms", len(snap.Entries), err)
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
		if _, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, ExpectedVersion: 1, ExpectedID: liveID(t, d, org.ID), Policy: piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: "x", Type: "NAME"}}}}); err != nil {
			t.Fatalf("Put with terms: %v", err)
		}
		if _, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, ExpectedVersion: 2, ExpectedID: liveID(t, d, org.ID), Policy: piipolicy.Policy{}}); err != nil {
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
		if _, err := d.DeleteTeam(ctx, team.ID); err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		snap, err := d.LoadPIIPolicySnapshot(ctx, key)
		all := snap.Entries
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
	_, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, ExpectedVersion: 1, ExpectedID: liveID(t, d, org.ID), Policy: piipolicy.Policy{Enabled: boolPtr(false)}})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("err = %v, want ErrConflict", err)
	}
}

// TestPutPIIPolicyOptimisticVersion: two writers validate against version 1;
// the second to write loses with ErrConflict instead of overwriting.
func TestPutPIIPolicyOptimisticVersion(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := piiTestKey()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-opt"})
		put := func(expected int, enabled bool) (*PIIPolicy, error) {
			id := ""
			if expected != 0 {
				id = liveID(t, d, org.ID)
			}
			return d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{
				Scope: PIIScopeOrg, OrgID: org.ID, ExpectedVersion: expected, ExpectedID: id, Policy: piipolicy.Policy{Enabled: boolPtr(enabled)},
			})
		}
		if _, err := put(1, true); !errors.Is(err, ErrConflict) {
			t.Fatalf("a write that expects a version of a policy that does not exist: err = %v, want ErrConflict", err)
		}
		v1, err := put(0, true)
		if err != nil || v1.Version != 1 {
			t.Fatalf("create: %+v %v", v1, err)
		}
		if _, err := put(0, false); !errors.Is(err, ErrConflict) {
			t.Fatalf("create over an existing policy: err = %v, want ErrConflict", err)
		}
		// Both writers validated against v1.
		v2, err := put(1, false)
		if err != nil || v2.Version != 2 {
			t.Fatalf("first writer: %+v %v", v2, err)
		}
		if _, err := put(1, true); !errors.Is(err, ErrConflict) {
			t.Fatalf("second writer: err = %v, want ErrConflict", err)
		}
		got, err := d.GetOrgPIIPolicy(ctx, key, org.ID)
		if err != nil || got.Version != 2 || *got.Policy.Enabled {
			t.Errorf("the first writer's policy must stay: %+v %v", got, err)
		}
		// A delete bumps the version, so a stale writer cannot revive it.
		if err := d.DeleteOrgPIIPolicy(ctx, org.ID, nil); err != nil {
			t.Fatalf("delete: %v", err)
		}
		if _, err := put(2, true); !errors.Is(err, ErrConflict) {
			t.Errorf("write after delete with the old version: err = %v, want ErrConflict", err)
		}
		snap, err := d.LoadPIIPolicySnapshot(ctx, key)
		if err != nil || snap.Version != 3 || len(snap.Entries) != 0 {
			t.Errorf("snapshot = %+v %v, want mark 3 and no entries", snap, err)
		}
	})
}

// liveID returns the id of the live org policy, "" when there is none.
func liveID(t *testing.T, d *DB, orgID string) string {
	t.Helper()
	p, err := d.GetOrgPIIPolicy(context.Background(), piiTestKey(), orgID)
	if errors.Is(err, ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatalf("GetOrgPIIPolicy: %v", err)
	}
	return p.ID
}

// TestPutPIIPolicyDeleteRecreateConflicts: a writer validated against row A
// (version 1); A is deleted and B is created (also version 1). The writer's
// PUT must not match B.
func TestPutPIIPolicyDeleteRecreateConflicts(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := piiTestKey()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-recreate"})
		a, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}})
		if err != nil || a.Version != 1 {
			t.Fatalf("create A: %+v %v", a, err)
		}
		if err := d.DeleteOrgPIIPolicy(ctx, org.ID, nil); err != nil {
			t.Fatalf("delete: %v", err)
		}
		b, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true), NER: &piipolicy.NERPolicy{MinScore: floatPtr(0.3)}}})
		if err != nil || b.Version != 1 || b.ID == a.ID {
			t.Fatalf("create B: %+v %v", b, err)
		}
		_, err = d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{
			Scope: PIIScopeOrg, OrgID: org.ID, ExpectedID: a.ID, ExpectedVersion: 1, Policy: piipolicy.Policy{},
		})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("a write validated against A must not apply to B: err = %v", err)
		}
		got, err := d.GetOrgPIIPolicy(ctx, key, org.ID)
		if err != nil || got.ID != b.ID || got.Policy.NER == nil {
			t.Errorf("B must be untouched: %+v %v", got, err)
		}
		// A writer that saw no policy conflicts with a live row.
		if _, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{}}); !errors.Is(err, ErrConflict) {
			t.Errorf("a writer that saw none: err = %v, want ErrConflict", err)
		}
	})
}

func floatPtr(f float64) *float64 { return &f }

func TestDeletePIIPolicyExpectedRow(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Acme", Slug: "acme-delete-expected"})
		put := func(prev *PIIPolicy) *PIIPolicy {
			t.Helper()
			params := PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID}
			if prev != nil {
				params.ExpectedID, params.ExpectedVersion = prev.ID, prev.Version
			}
			p, err := d.PutPIIPolicy(ctx, piiTestKey(), params)
			if err != nil {
				t.Fatalf("put: %v", err)
			}
			return p
		}
		first := put(nil)
		second := put(first)
		stale := []PIIPolicyRow{
			{ID: first.ID, Version: first.Version},
			{ID: "other", Version: second.Version},
		}
		for _, row := range stale {
			if err := d.DeleteOrgPIIPolicy(ctx, org.ID, &row); !errors.Is(err, ErrConflict) {
				t.Fatalf("delete %+v: err = %v, want ErrConflict", row, err)
			}
		}
		live, err := d.GetOrgPIIPolicy(ctx, piiTestKey(), org.ID)
		if err != nil || live.ID != second.ID || live.Version != second.Version {
			t.Fatalf("row changed: %+v, %v", live, err)
		}
		row := PIIPolicyRow{ID: second.ID, Version: second.Version}
		if err := d.DeleteOrgPIIPolicy(ctx, org.ID, &row); err != nil {
			t.Fatalf("delete expected row: %v", err)
		}
		if err := d.DeleteOrgPIIPolicy(ctx, org.ID, &row); !errors.Is(err, ErrConflict) {
			t.Fatalf("delete gone row: err = %v, want ErrConflict", err)
		}
	})
}

// A team write returns the organization policy its transaction saw, and an
// organization policy that cannot be read does not fail it.
func TestPIIPolicyTeamWriteReadsOrgPolicy(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := piiTestKey()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-read-org"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Team", Slug: "pii-read-team"})
		params := PutPIIPolicyParams{Scope: PIIScopeTeam, OrgID: org.ID, TeamID: team.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}}
		put := func() (*PIIOrgRead, *PIIPolicy) {
			t.Helper()
			params.OrgRead = &PIIOrgRead{}
			got, err := d.PutPIIPolicy(ctx, key, params)
			if err != nil {
				t.Fatalf("PutPIIPolicy: %v", err)
			}
			params.ExpectedID, params.ExpectedVersion = got.ID, got.Version
			return params.OrgRead, got
		}

		if read, _ := put(); read.Policy != nil || read.Err != nil {
			t.Errorf("without an org policy: %+v", read)
		}
		orgPolicy, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}})
		if err != nil {
			t.Fatalf("put org policy: %v", err)
		}
		if read, _ := put(); read.Err != nil || read.Policy == nil || read.Policy.ID != orgPolicy.ID {
			t.Errorf("with an org policy: %+v", read)
		}

		if _, err := d.sql.ExecContext(ctx, "UPDATE pii_policies SET terms_encrypted = 'broken' WHERE scope = 'org'"); err != nil {
			t.Fatalf("break org policy: %v", err)
		}
		read, stored := put()
		if read.Policy != nil || !errors.Is(read.Err, ErrPIIPolicyUnreadable) {
			t.Errorf("unreadable org policy: %+v", read)
		}
		row := &PIIPolicyRow{ID: stored.ID, Version: stored.Version}
		removed, err := d.RemovePIIPolicy(ctx, key, PIIScopeTeam, org.ID, team.ID, row)
		if err != nil || !errors.Is(removed.Org.Err, ErrPIIPolicyUnreadable) ||
			removed.Previous == nil || removed.Previous.ID != row.ID || removed.Previous.Version != row.Version {
			t.Errorf("remove = %+v, %v", removed, err)
		}
		if _, err := d.RemovePIIPolicy(ctx, key, PIIScopeTeam, org.ID, team.ID, row); !errors.Is(err, ErrConflict) {
			t.Errorf("second delete: %v, want ErrConflict", err)
		}
		if _, err := d.RemovePIIPolicy(ctx, key, PIIScopeTeam, org.ID, team.ID, nil); !errors.Is(err, ErrNotFound) {
			t.Errorf("delete without a policy: %v, want ErrNotFound", err)
		}
		// An unreadable policy is removed all the same.
		unreadable, err := d.RemovePIIPolicy(ctx, key, PIIScopeOrg, org.ID, "", nil)
		if err != nil || unreadable.Previous != nil {
			t.Errorf("remove unreadable = %+v, %v", unreadable, err)
		}
		if _, err := d.GetOrgPIIPolicy(ctx, key, org.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("after removal: %v, want ErrNotFound", err)
		}
	})
}
