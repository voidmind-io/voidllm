package db

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// piiRowContent is what a policy row holds about its content.
type piiRowContent struct {
	policy            string
	terms, author     *string
	version, snapshot int64
}

func readPIIRow(t *testing.T, d *DB, id string) piiRowContent {
	t.Helper()
	var r piiRowContent
	q := d.newQueryArgs()
	if err := d.sql.QueryRowContext(context.Background(),
		"SELECT policy, terms_encrypted, updated_by, version, (SELECT SUM(version) FROM pii_policies) FROM pii_policies WHERE id = "+q.bind(id),
		q.args...).Scan(&r.policy, &r.terms, &r.author, &r.version, &r.snapshot); err != nil {
		t.Fatalf("read row: %v", err)
	}
	return r
}

func TestPIIPolicyDeleteRemovesContent(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pii-content"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Team", Slug: "pii-content"})
		user, err := d.CreateUser(ctx, CreateUserParams{Email: "author@example.test", DisplayName: "A", AuthProvider: "local"})
		if err != nil {
			t.Fatalf("create user: %v", err)
		}
		put := func(scope, teamID string) *PIIPolicy {
			t.Helper()
			p, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{
				Scope: scope, OrgID: org.ID, TeamID: teamID, UpdatedBy: user.ID,
				Policy: piipolicy.Policy{Enabled: boolPtr(true), AlwaysMask: []piipolicy.Term{{Term: "Erika Mustermann", Type: piipolicy.TypeName}}},
			})
			if err != nil {
				t.Fatalf("put: %v", err)
			}
			return p
		}
		for name, del := range map[string]func(scope, teamID string) error{
			"delete": func(scope, teamID string) error {
				if scope == PIIScopeTeam {
					return d.DeleteTeamPIIPolicy(ctx, teamID, nil)
				}
				return d.DeleteOrgPIIPolicy(ctx, org.ID, nil)
			},
			"remove": func(scope, teamID string) error {
				removed, err := d.RemovePIIPolicy(ctx, piiTestKey(), scope, org.ID, teamID, nil)
				if err == nil && (removed.Previous == nil || len(removed.Previous.Policy.AlwaysMask) != 1 || removed.Previous.UpdatedBy != user.ID) {
					t.Errorf("remove must still return what it removed: %+v", removed.Previous)
				}
				return err
			},
		} {
			for scope, teamID := range map[string]string{PIIScopeOrg: "", PIIScopeTeam: team.ID} {
				p := put(scope, teamID)
				before := readPIIRow(t, d, p.ID)
				if err := del(scope, teamID); err != nil {
					t.Fatalf("%s %s: %v", name, scope, err)
				}
				got := readPIIRow(t, d, p.ID)
				if got.policy != "{}" || got.terms != nil || got.author != nil {
					t.Errorf("%s %s left content: %+v", name, scope, got)
				}
				if got.version != before.version+1 || got.snapshot != before.snapshot+1 {
					t.Errorf("%s %s: version %d -> %d, mark %d -> %d, want one more", name, scope, before.version, got.version, before.snapshot, got.snapshot)
				}
			}
		}

		// A row an earlier version deleted and left filled.
		p := put(PIIScopeOrg, "")
		q := d.newQueryArgs()
		if _, err := d.sql.ExecContext(ctx, "UPDATE pii_policies SET deleted_at = "+q.bind("2026-01-01T00:00:00Z")+" WHERE id = "+q.bind(p.ID), q.args...); err != nil {
			t.Fatalf("soft delete: %v", err)
		}
		live := put(PIIScopeTeam, team.ID)
		before := readPIIRow(t, d, p.ID)
		if err := d.EmptyDeletedPIIPolicies(ctx); err != nil {
			t.Fatalf("EmptyDeletedPIIPolicies: %v", err)
		}
		got := readPIIRow(t, d, p.ID)
		if got.policy != "{}" || got.terms != nil || got.author != nil || got.version != before.version || got.snapshot != before.snapshot {
			t.Errorf("old deleted row = %+v, before %+v", got, before)
		}
		if kept := readPIIRow(t, d, live.ID); kept.terms == nil || kept.author == nil {
			t.Errorf("a live policy was emptied: %+v", kept)
		}
	})
}

// TestPIIPolicyUnreadableRow checks that one unreadable row is reported as such
// and leaves every other policy loadable.
func TestPIIPolicyUnreadableRow(t *testing.T) {
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		broken := mustCreateOrg(t, d, CreateOrgParams{Name: "Broken", Slug: "pii-broken"})
		fine := mustCreateOrg(t, d, CreateOrgParams{Name: "Fine", Slug: "pii-fine"})
		ids := map[string]string{}
		for _, orgID := range []string{broken.ID, fine.ID} {
			p, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: orgID, Policy: piipolicy.Policy{Enabled: boolPtr(true)}})
			if err != nil {
				t.Fatalf("put: %v", err)
			}
			ids[orgID] = p.ID
		}
		q := d.newQueryArgs()
		if _, err := d.sql.ExecContext(ctx, "UPDATE pii_policies SET policy = "+q.bind(`{"enabled":"yes"}`)+" WHERE org_id = "+q.bind(broken.ID), q.args...); err != nil {
			t.Fatalf("break row: %v", err)
		}
		snap, err := d.LoadPIIPolicySnapshot(ctx, piiTestKey())
		if err != nil || len(snap.Entries) != 2 {
			t.Fatalf("snapshot = %+v, err %v", snap, err)
		}
		for _, e := range snap.Entries {
			if e.Unreadable != (e.OrgID == broken.ID) || e.ID != ids[e.OrgID] {
				t.Errorf("entry = %+v", e)
			}
		}
		p, err := d.GetOrgPIIPolicy(ctx, piiTestKey(), broken.ID)
		if !errors.Is(err, ErrPIIPolicyUnreadable) || p == nil || !p.Unreadable || p.ID != ids[broken.ID] || p.Version != 1 {
			t.Errorf("get = %+v, %v", p, err)
		}
	})
}

// TestPIIPolicyDamagedColumns checks that only NULL means no terms, and that a
// damaged version column fails the load instead of being guessed.
func TestPIIPolicyDamagedColumns(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Damaged", Slug: "damaged"})
		policy := piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: "Falke", Type: piipolicy.TypeCustom}}}
		put := func(expected int) error {
			p := PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: policy, ExpectedVersion: expected}
			if current, err := d.GetOrgPIIPolicy(ctx, piiTestKey(), org.ID); current != nil {
				p.ExpectedID = current.ID
			} else if !errors.Is(err, ErrNotFound) {
				return err
			}
			_, err := d.PutPIIPolicy(ctx, piiTestKey(), p)
			return err
		}
		damage := func(set string) {
			t.Helper()
			if _, err := d.sql.ExecContext(ctx, "UPDATE pii_policies SET "+set); err != nil {
				t.Fatalf("damage: %v", err)
			}
		}
		if err := put(0); err != nil {
			t.Fatalf("put: %v", err)
		}
		if err := put(1); err != nil {
			t.Fatalf("replace: %v", err)
		}
		row, err := d.GetOrgPIIPolicy(ctx, piiTestKey(), org.ID)
		if err != nil {
			t.Fatalf("get: %v", err)
		}

		// SQLite alone lets a number column hold text. Such a row fails the load,
		// named, and is not replaced: a revision would be used a second time.
		if _, postgres := d.dialect.(PostgresDialect); !postgres {
			damage("version = 'x'")
			if _, err := d.LoadPIIPolicySnapshot(ctx, piiTestKey()); err == nil || errors.Is(err, ErrPIIPolicyUnreadable) || !strings.Contains(err.Error(), row.ID) {
				t.Errorf("load with a damaged version: %v, want a failure that names %s", err, row.ID)
			}
			for expected := range 3 {
				p := PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: policy, ExpectedID: row.ID, ExpectedVersion: expected}
				if _, err := d.PutPIIPolicy(ctx, piiTestKey(), p); err == nil {
					t.Errorf("replaced a row with a damaged version, expecting %d", expected)
				}
			}
			var version string
			if err := d.sql.QueryRowContext(ctx, "SELECT version FROM pii_policies").Scan(&version); err != nil || version != "x" {
				t.Errorf("version = %q (%v), want it untouched", version, err)
			}
			damage("version = 2")
			if err := put(2); err != nil {
				t.Fatalf("replace the repaired row: %v", err)
			}
		}

		damage("terms_encrypted = ''")
		got, err := d.GetOrgPIIPolicy(ctx, piiTestKey(), org.ID)
		if !errors.Is(err, ErrPIIPolicyUnreadable) || got == nil {
			t.Errorf("empty terms column: %v, want an unreadable row", err)
		}
		damage("terms_encrypted = NULL")
		got, err = d.GetOrgPIIPolicy(ctx, piiTestKey(), org.ID)
		if err != nil || len(got.Policy.AlwaysMask) != 0 {
			t.Errorf("NULL terms column: %v, want a policy without terms", err)
		}
	})
}

// TestPutPIIPolicyBuiltWith checks that a write is committed only next to the
// policies it was checked against, also when both levels write at once.
func TestPutPIIPolicyBuiltWith(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Built", Slug: "built"})
		team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "built-t"})
		policy := piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: "Falke", Type: piipolicy.TypeCustom}}}

		for range 4 {
			params := []PutPIIPolicyParams{
				{Scope: PIIScopeOrg, OrgID: org.ID, Policy: policy, BuiltWith: &[]PIIPolicyRow{}},
				{Scope: PIIScopeTeam, OrgID: org.ID, TeamID: team.ID, Policy: policy, BuiltWith: &[]PIIPolicyRow{}},
			}
			errs := make([]error, len(params))
			var wg sync.WaitGroup
			for i, p := range params {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, errs[i] = d.PutPIIPolicy(ctx, piiTestKey(), p)
				}()
			}
			wg.Wait()
			won := 0
			if errs[1] == nil {
				won = 1
			}
			if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errs[1-won], ErrConflict) {
				t.Fatalf("errors %v and %v, want one write and one conflict", errs[0], errs[1])
			}
			if err := d.DeleteOrgPIIPolicy(ctx, org.ID, nil); err != nil && !errors.Is(err, ErrNotFound) {
				t.Fatalf("delete org: %v", err)
			}
			if err := d.DeleteTeamPIIPolicy(ctx, team.ID, nil); err != nil && !errors.Is(err, ErrNotFound) {
				t.Fatalf("delete team: %v", err)
			}
		}

		// A write checked against the stored row passes; a changed row does not.
		stored, err := d.PutPIIPolicy(ctx, piiTestKey(), PutPIIPolicyParams{Scope: PIIScopeOrg, OrgID: org.ID, Policy: policy})
		if err != nil {
			t.Fatalf("put org: %v", err)
		}
		params := PutPIIPolicyParams{Scope: PIIScopeTeam, OrgID: org.ID, TeamID: team.ID, Policy: policy,
			BuiltWith: &[]PIIPolicyRow{{ID: stored.ID, Version: stored.Version - 1}}}
		if _, err := d.PutPIIPolicy(ctx, piiTestKey(), params); !errors.Is(err, ErrConflict) {
			t.Errorf("stale organization row: %v, want ErrConflict", err)
		}
		params.BuiltWith = &[]PIIPolicyRow{{ID: stored.ID, Version: stored.Version}}
		if _, err := d.PutPIIPolicy(ctx, piiTestKey(), params); err != nil {
			t.Errorf("current organization row: %v", err)
		}
	})
}
