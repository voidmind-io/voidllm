package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func guardAdmin(t *testing.T, d *DB, email string, orgIDs ...string) *User {
	t.Helper()
	u := mustCreateUser(t, d, CreateUserParams{Email: email, DisplayName: email, IsSystemAdmin: true})
	for _, orgID := range orgIDs {
		mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: orgID, UserID: u.ID, Role: "org_admin"})
	}
	return u
}

func activeSystemAdmins(t *testing.T, d *DB) int {
	t.Helper()
	var n int
	if err := d.sql.QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM users WHERE is_system_admin = 1 AND deleted_at IS NULL").Scan(&n); err != nil {
		t.Fatalf("count system admins: %v", err)
	}
	return n
}

func demote(ctx context.Context, d *DB, id string) error {
	_, err := d.UpdateUser(ctx, id, UpdateUserParams{IsSystemAdmin: boolPtr(false)})
	return err
}

func TestLastSystemAdminStays(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		only := guardAdmin(t, d, "only@guard.example")
		gone := guardAdmin(t, d, "gone@guard.example")
		if err := d.DeleteUser(ctx, gone.ID); err != nil {
			t.Fatalf("delete second admin: %v", err)
		}

		// A deleted system admin does not count.
		if err := demote(ctx, d, only.ID); !errors.Is(err, ErrLastSystemAdmin) {
			t.Errorf("demote last = %v, want ErrLastSystemAdmin", err)
		}
		if err := d.DeleteUser(ctx, only.ID); !errors.Is(err, ErrLastSystemAdmin) {
			t.Errorf("DeleteUser last = %v, want ErrLastSystemAdmin", err)
		}
		if _, _, err := d.DeleteUserAndCleanup(ctx, only.ID); !errors.Is(err, ErrLastSystemAdmin) {
			t.Errorf("DeleteUserAndCleanup last = %v, want ErrLastSystemAdmin", err)
		}
		if n := activeSystemAdmins(t, d); n != 1 {
			t.Fatalf("system admins = %d, want 1", n)
		}

		// Keeping the flag and other changes stay possible.
		if _, err := d.UpdateUser(ctx, only.ID, UpdateUserParams{IsSystemAdmin: boolPtr(true)}); err != nil {
			t.Errorf("set the flag again: %v", err)
		}
		// A user who is no system admin is not affected.
		plain := mustCreateUser(t, d, CreateUserParams{Email: "plain@guard.example", DisplayName: "plain"})
		if err := demote(ctx, d, plain.ID); err != nil {
			t.Errorf("demote a non-admin: %v", err)
		}
		if _, _, err := d.DeleteUserAndCleanup(ctx, plain.ID); err != nil {
			t.Errorf("delete a non-admin: %v", err)
		}
	})
}

// Two admins who demote or delete each other at the same time never both get
// through.
func TestLastSystemAdminStaysUnderConcurrency(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		a := guardAdmin(t, d, "a@race.example")
		b := guardAdmin(t, d, "b@race.example")

		race := func(first, second func() error) {
			t.Helper()
			var wg sync.WaitGroup
			errs := make([]error, 2)
			for i, op := range []func() error{first, second} {
				wg.Go(func() { errs[i] = op() })
			}
			wg.Wait()
			refused := 0
			for _, err := range errs {
				switch {
				case errors.Is(err, ErrLastSystemAdmin):
					refused++
				case err != nil:
					t.Fatalf("unexpected error: %v", err)
				}
			}
			if refused != 1 || activeSystemAdmins(t, d) != 1 {
				t.Fatalf("refused = %d, system admins = %d, want 1 and 1", refused, activeSystemAdmins(t, d))
			}
		}
		restore := func() {
			t.Helper()
			for _, id := range []string{a.ID, b.ID} {
				if _, err := d.UpdateUser(ctx, id, UpdateUserParams{IsSystemAdmin: boolPtr(true)}); err != nil {
					t.Fatalf("restore: %v", err)
				}
			}
		}
		for range 10 {
			race(func() error { return demote(ctx, d, a.ID) }, func() error { return demote(ctx, d, b.ID) })
			restore()
		}
		race(func() error { return demote(ctx, d, a.ID) },
			func() error { _, _, err := d.DeleteUserAndCleanup(ctx, b.ID); return err })
	})
}

func TestDeleteOrgKeepsSystemAdminsAnOrg(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		home := mustCreateOrg(t, d, CreateOrgParams{Name: "Home", Slug: "guard-home"})
		other := mustCreateOrg(t, d, CreateOrgParams{Name: "Other", Slug: "guard-other"})
		admin := guardAdmin(t, d, "root@org.example", home.ID)

		if _, err := d.DeleteOrg(ctx, home.ID); !errors.Is(err, ErrSoleOrgOfSystemAdmin) {
			t.Fatalf("DeleteOrg of the only org = %v, want ErrSoleOrgOfSystemAdmin", err)
		}
		if _, err := d.GetOrg(ctx, home.ID); err != nil {
			t.Fatalf("the refused deletion changed the org: %v", err)
		}
		mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: other.ID, UserID: admin.ID, Role: "org_admin"})
		if _, err := d.DeleteOrg(ctx, home.ID); err != nil {
			t.Fatalf("DeleteOrg with a second membership: %v", err)
		}
		// The membership in the deleted org no longer counts, neither for the
		// next deletion nor for where the admin signs in.
		if _, err := d.DeleteOrg(ctx, other.ID); !errors.Is(err, ErrSoleOrgOfSystemAdmin) {
			t.Errorf("DeleteOrg of the remaining org = %v, want ErrSoleOrgOfSystemAdmin", err)
		}
		role, orgID, err := d.ResolveUserRole(ctx, admin.ID)
		if err != nil || role != "system_admin" || orgID != other.ID {
			t.Errorf("ResolveUserRole = %q %q %v, want system_admin in %s", role, orgID, err, other.ID)
		}
	})
}

func TestResolveUserRoleSkipsDeletedOrg(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		old := mustCreateOrg(t, d, CreateOrgParams{Name: "Old", Slug: "resolve-old"})
		u := mustCreateUser(t, d, CreateUserParams{Email: "u@resolve.example", DisplayName: "u"})
		mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: old.ID, UserID: u.ID, Role: "member"})
		if _, err := d.DeleteOrg(ctx, old.ID); err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}
		if _, _, err := d.ResolveUserRole(ctx, u.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("ResolveUserRole with a deleted org only = %v, want ErrNotFound", err)
		}
		next := mustCreateOrg(t, d, CreateOrgParams{Name: "Next", Slug: "resolve-next"})
		mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: next.ID, UserID: u.ID, Role: "org_admin"})
		role, orgID, err := d.ResolveUserRole(ctx, u.ID)
		if err != nil || role != "org_admin" || orgID != next.ID {
			t.Errorf("ResolveUserRole = %q %q %v, want org_admin in %s", role, orgID, err, next.ID)
		}
	})
}

// The conditions of an invite are read from the database; the rule about roles
// is the caller's.
func TestInviteTokenConditions(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "invite-rule"})
		keeper := guardAdmin(t, d, "keeper@invite.example")
		issuer := mustCreateUser(t, d, CreateUserParams{Email: "issuer@invite.example", DisplayName: "issuer"})

		var seenIssuer, seenInvite string
		allow := func(issuerRole, inviteRole string) bool {
			seenIssuer, seenInvite = issuerRole, inviteRole
			return true
		}
		invite := func(n, createdBy string) *InviteToken {
			t.Helper()
			tok, err := d.CreateInviteToken(ctx, CreateInviteTokenParams{
				TokenHash: "hash-" + n, TokenHint: "h", OrgID: org.ID, Email: n + "@invite.example",
				Role: "member", ExpiresAt: "2099-01-01T00:00:00Z", CreatedBy: createdBy,
			})
			if err != nil {
				t.Fatalf("CreateInviteToken: %v", err)
			}
			return tok
		}
		redeemed := func(tok *InviteToken) bool {
			t.Helper()
			got, err := d.GetInviteTokenByHash(ctx, tok.TokenHash)
			if err != nil {
				t.Fatalf("GetInviteTokenByHash: %v", err)
			}
			return got.RedeemedAt != nil
		}
		refused := func(tok *InviteToken, rule InviteRule, why string) {
			t.Helper()
			before := redeemed(tok)
			if err := d.CheckInviteToken(ctx, tok.ID, rule); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: CheckInviteToken = %v, want ErrNotFound", why, err)
			}
			if err := d.RedeemInviteToken(ctx, tok.ID, rule); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: RedeemInviteToken = %v, want ErrNotFound", why, err)
			}
			if redeemed(tok) != before {
				t.Errorf("%s: a refused redemption changed the token", why)
			}
		}

		byMember := invite("a", issuer.ID)
		refused(byMember, allow, "issuer without membership")
		mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: org.ID, UserID: issuer.ID, Role: "org_admin"})
		if err := d.CheckInviteToken(ctx, byMember.ID, allow); err != nil || seenIssuer != "org_admin" || seenInvite != "member" {
			t.Errorf("org admin issuer: err = %v, roles = %q %q", err, seenIssuer, seenInvite)
		}
		refused(byMember, func(string, string) bool { return false }, "rule says no")

		byAdmin := invite("b", keeper.ID)
		if err := d.RedeemInviteToken(ctx, byAdmin.ID, allow); err != nil || seenIssuer != "system_admin" {
			t.Errorf("system admin issuer without membership: err = %v, role = %q", err, seenIssuer)
		}
		refused(byAdmin, allow, "redeemed already")

		if _, _, err := d.DeleteUserAndCleanup(ctx, issuer.ID); err != nil {
			t.Fatalf("delete issuer: %v", err)
		}
		refused(byMember, allow, "issuer deleted")

		orphan := invite("c", keeper.ID)
		if _, err := d.DeleteOrg(ctx, org.ID); err != nil {
			t.Fatalf("DeleteOrg: %v", err)
		}
		refused(orphan, allow, "org deleted")
	})
}

// guardPostgresDB returns a fresh PostgreSQL database, or skips the test.
func guardPostgresDB(t *testing.T) (*DB, context.Context) {
	t.Helper()
	dsn := postgresTestDSN()
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN is not set")
	}
	d := openMigratedPostgresDB(t, dsn)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return d, ctx
}

// On PostgreSQL the guards exclude each other in a defined order: the second
// transaction waits for the first and then sees what it committed.
func TestPostgresSecondDemotionWaits(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	a := guardAdmin(t, d, "a@pg.example")
	b := guardAdmin(t, d, "b@pg.example")
	first, second := runBlocked(t, ctx, d, "SELECT id FROM users WHERE id = '"+a.ID+"' FOR UPDATE",
		func() error { return demote(ctx, d, b.ID) },
		func() error { return demote(ctx, d, a.ID) })
	if first != nil || !errors.Is(second, ErrLastSystemAdmin) {
		t.Errorf("first = %v, second = %v, want nil and ErrLastSystemAdmin", first, second)
	}
}

// Two deletions of the two organizations of one system admin take turns.
func TestPostgresSecondOrgDeletionWaits(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	one := mustCreateOrg(t, d, CreateOrgParams{Name: "One", Slug: "pg-one"})
	two := mustCreateOrg(t, d, CreateOrgParams{Name: "Two", Slug: "pg-two"})
	a := guardAdmin(t, d, "a@pg.example", one.ID, two.ID)
	first, second := runBlocked(t, ctx, d, "SELECT id FROM users WHERE id = '"+a.ID+"' FOR UPDATE",
		func() error { _, err := d.DeleteOrg(ctx, one.ID); return err },
		func() error { _, err := d.DeleteOrg(ctx, two.ID); return err })
	if first != nil || !errors.Is(second, ErrSoleOrgOfSystemAdmin) {
		t.Errorf("first = %v, second = %v, want nil and ErrSoleOrgOfSystemAdmin", first, second)
	}
}

// A demotion of the issuer waits for a redemption that has passed its check.
func TestPostgresIssuerDemotionWaitsForRedemption(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pg-invite"})
	a := guardAdmin(t, d, "a@pg.example")
	guardAdmin(t, d, "b@pg.example")
	tok, err := d.CreateInviteToken(ctx, CreateInviteTokenParams{
		TokenHash: "h", TokenHint: "h", OrgID: org.ID, Email: "new@pg.example",
		Role: "org_admin", ExpiresAt: "2099-01-01T00:00:00Z", CreatedBy: a.ID,
	})
	if err != nil {
		t.Fatalf("CreateInviteToken: %v", err)
	}
	isSystemAdmin := func(issuerRole, _ string) bool { return issuerRole == "system_admin" }
	redeem, demotion := runBlocked(t, ctx, d, "SELECT id FROM invite_tokens WHERE id = '"+tok.ID+"' FOR UPDATE",
		func() error { return d.RedeemInviteToken(ctx, tok.ID, isSystemAdmin) },
		func() error { return demote(ctx, d, a.ID) })
	if redeem != nil || demotion != nil {
		t.Errorf("redeem = %v, demotion = %v, want both to succeed in turn", redeem, demotion)
	}
}
