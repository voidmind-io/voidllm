package db

import (
	"context"
	"errors"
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
