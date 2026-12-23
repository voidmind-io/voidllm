package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// On PostgreSQL a policy write waits for another write of the same
// organization that it must not overlap. One connection holds the lock, the
// test proves through pg_blocking_pids that the write waits for exactly that
// connection, changes the policy and commits. SQLite has one writer at a time.
func TestPostgresPIIPolicyWritesAreSerialized(t *testing.T) {
	t.Parallel()
	dsn := postgresTestDSN()
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN is not set")
	}
	key := piiTestKey()
	policy := piipolicy.Policy{Enabled: boolPtr(true)}
	// One schema for all cases, each with its own organization: migrating one
	// takes longer than the cases themselves. The cases run one after another,
	// so the pool always has a connection for the holder, the write and the
	// query that watches them.
	d := openMigratedPostgresDB(t, dsn)

	type scope struct {
		d             *DB
		orgID, teamID string
		// row is the policy the write under test works on.
		row *PIIPolicy
	}
	teamParams := func(s scope) PutPIIPolicyParams {
		return PutPIIPolicyParams{Scope: PIIScopeTeam, OrgID: s.orgID, TeamID: s.teamID, Policy: policy, OrgRead: &PIIOrgRead{}}
	}

	for i, tc := range []struct {
		name string
		// The scope of the policy the holder changes and the write works on.
		held string
		// exclusive is the lock mode of the holder: an organization write.
		exclusive bool
		write     func(ctx context.Context, s scope) error
	}{
		{"team write waits for an organization write", PIIScopeOrg, true, func(ctx context.Context, s scope) error {
			params := teamParams(s)
			if _, err := s.d.PutPIIPolicy(ctx, key, params); err != nil {
				return err
			}
			return wantVersion(params.OrgRead.Policy, s.row.Version+1)
		}},
		{"team removal waits for an organization write", PIIScopeOrg, true, func(ctx context.Context, s scope) error {
			if _, err := s.d.PutPIIPolicy(ctx, key, teamParams(s)); err != nil {
				return err
			}
			removed, err := s.d.RemovePIIPolicy(ctx, key, PIIScopeTeam, s.orgID, s.teamID, nil)
			if err != nil {
				return err
			}
			return wantVersion(removed.Org.Policy, s.row.Version+1)
		}},
		{"organization write waits for a team write", PIIScopeOrg, false, func(ctx context.Context, s scope) error {
			_, err := s.d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{
				Scope: PIIScopeOrg, OrgID: s.orgID, Policy: policy, ExpectedID: s.row.ID, ExpectedVersion: s.row.Version + 1,
			})
			return err
		}},
		{"organization delete waits for a team write", PIIScopeOrg, false, func(ctx context.Context, s scope) error {
			return s.d.DeleteOrgPIIPolicy(ctx, s.orgID, nil)
		}},
		{"removal records the row a concurrent replacement left", PIIScopeOrg, true, func(ctx context.Context, s scope) error {
			removed, err := s.d.RemovePIIPolicy(ctx, key, PIIScopeOrg, s.orgID, "", nil)
			if err != nil {
				return err
			}
			return wantVersion(removed.Previous, s.row.Version+1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: fmt.Sprintf("pii-lock-org-%d", i)})
			team := mustCreateTeam(t, d, CreateTeamParams{OrgID: org.ID, Name: "Team", Slug: "pii-lock-team"})
			row, err := d.PutPIIPolicy(ctx, key, PutPIIPolicyParams{Scope: tc.held, OrgID: org.ID, Policy: policy})
			if err != nil {
				t.Fatalf("put: %v", err)
			}
			s := scope{d: d, orgID: org.ID, teamID: team.ID, row: row}

			done := make(chan error, 1)
			err = d.WithTx(ctx, func(tx Querier) error {
				if err := d.lockPIIOrg(ctx, tx, org.ID, tc.exclusive); err != nil {
					return err
				}
				var holder int
				if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder); err != nil {
					return err
				}
				go func() { done <- tc.write(ctx, s) }()
				if err := awaitBlockedBy(ctx, d, holder, done); err != nil {
					return err
				}
				_, err := tx.ExecContext(ctx, "UPDATE pii_policies SET version = version + 1 WHERE id = $1", row.ID)
				return err
			})
			if err != nil {
				t.Fatalf("holding transaction: %v", err)
			}
			if err := <-done; err != nil {
				t.Errorf("write: %v", err)
			}
		})
	}
}

// awaitBlockedBy returns once a connection waits for a lock of the connection
// holder. It fails when the write under test returns first, which means it did
// not wait, or when ctx ends.
func awaitBlockedBy(ctx context.Context, d *DB, holder int, done <-chan error) error {
	for {
		select {
		case err := <-done:
			return fmt.Errorf("the write did not wait for the lock: %v", err)
		default:
		}
		var waiting int
		err := d.sql.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))", holder).Scan(&waiting)
		if err != nil {
			return fmt.Errorf("blocked connections: %w", err)
		}
		if waiting > 0 {
			return nil
		}
	}
}

// wantVersion fails unless p is a policy at version.
func wantVersion(p *PIIPolicy, version int) error {
	if p == nil || p.Version != version {
		return fmt.Errorf("policy = %+v, want version %d", p, version)
	}
	return nil
}
