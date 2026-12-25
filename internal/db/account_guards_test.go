package db

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// guardAdmin creates a system admin with a membership in each of orgIDs, or in
// an organization of their own when none is given.
func guardAdmin(t *testing.T, d *DB, email string, orgIDs ...string) *User {
	t.Helper()
	if len(orgIDs) == 0 {
		orgIDs = []string{mustCreateOrg(t, d, CreateOrgParams{Name: email, Slug: "home-" + email}).ID}
	}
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
		invited := func(tok *InviteToken) CreateUserParams {
			return CreateUserParams{Email: tok.Email, DisplayName: "new"}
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
			if _, err := d.RedeemInviteToken(ctx, tok.ID, rule, invited(tok)); !errors.Is(err, ErrNotFound) {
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
		if _, err := d.RedeemInviteToken(ctx, byAdmin.ID, allow, invited(byAdmin)); err != nil || seenIssuer != "system_admin" {
			t.Errorf("system admin issuer without membership in the org: err = %v, role = %q", err, seenIssuer)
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
		func() error {
			_, err := d.RedeemInviteToken(ctx, tok.ID, isSystemAdmin, CreateUserParams{Email: tok.Email, DisplayName: "new"})
			return err
		},
		func() error { return demote(ctx, d, a.ID) })
	if redeem != nil || demotion != nil {
		t.Errorf("redeem = %v, demotion = %v, want both to succeed in turn", redeem, demotion)
	}
}

// Only a system admin with an organization that is not deleted can sign in, so
// only such an admin counts, and nobody else is made one.
func TestSystemAdminNeedsAnOrg(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		only := guardAdmin(t, d, "only@live.example")
		gone := mustCreateOrg(t, d, CreateOrgParams{Name: "Gone", Slug: "live-gone"})
		legacy := mustCreateUser(t, d, CreateUserParams{Email: "legacy@live.example", DisplayName: "legacy", IsSystemAdmin: true})
		mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: gone.ID, UserID: legacy.ID, Role: "member"})
		if _, err := d.SQL().ExecContext(ctx, "UPDATE organizations SET deleted_at = CURRENT_TIMESTAMP WHERE slug = 'live-gone'"); err != nil {
			t.Fatalf("delete org: %v", err)
		}

		if err := demote(ctx, d, only.ID); !errors.Is(err, ErrLastSystemAdmin) {
			t.Errorf("demote the only admin with an org = %v, want ErrLastSystemAdmin", err)
		}
		if _, _, err := d.DeleteUserAndCleanup(ctx, only.ID); !errors.Is(err, ErrLastSystemAdmin) {
			t.Errorf("delete the only admin with an org = %v, want ErrLastSystemAdmin", err)
		}

		plain := mustCreateUser(t, d, CreateUserParams{Email: "plain@live.example", DisplayName: "plain"})
		promote := UpdateUserParams{IsSystemAdmin: boolPtr(true)}
		if _, err := d.UpdateUser(ctx, plain.ID, promote); !errors.Is(err, ErrNoOrganization) {
			t.Errorf("promote without an org = %v, want ErrNoOrganization", err)
		}
		if _, err := d.CreateUserWithMembership(ctx, CreateUserParams{Email: "new@live.example", DisplayName: "n"}, gone.ID, "member"); !errors.Is(err, ErrNotFound) {
			t.Errorf("CreateUserWithMembership in a deleted org = %v, want ErrNotFound", err)
		}
		if _, err := d.CreateInviteToken(ctx, CreateInviteTokenParams{
			TokenHash: "h", TokenHint: "h", OrgID: gone.ID, Email: "i@live.example",
			Role: "member", ExpiresAt: "2099-01-01T00:00:00Z", CreatedBy: only.ID,
		}); !errors.Is(err, ErrNotFound) {
			t.Errorf("CreateInviteToken in a deleted org = %v, want ErrNotFound", err)
		}
	})
}

func TestLastMembershipOfSystemAdminStays(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		home := mustCreateOrg(t, d, CreateOrgParams{Name: "Home", Slug: "member-home"})
		other := mustCreateOrg(t, d, CreateOrgParams{Name: "Other", Slug: "member-other"})
		admin := guardAdmin(t, d, "root@member.example", home.ID)
		first, err := d.ListOrgMemberships(ctx, home.ID, "", 10)
		if err != nil || len(first) != 1 {
			t.Fatalf("memberships = %v, %v", first, err)
		}
		if _, _, err := d.DeleteOrgMembership(ctx, first[0].ID); !errors.Is(err, ErrSoleOrgOfSystemAdmin) {
			t.Fatalf("remove the only membership = %v, want ErrSoleOrgOfSystemAdmin", err)
		}
		mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: other.ID, UserID: admin.ID, Role: "member"})
		if _, _, err := d.DeleteOrgMembership(ctx, first[0].ID); err != nil {
			t.Errorf("remove one of two memberships: %v", err)
		}
	})
}

// A new password and the other fields are written together with the end of the
// sessions, or not at all.
func TestApplyUserUpdateIsAtomic(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "atomic"})
		mustCreateUser(t, d, CreateUserParams{Email: "taken@atomic.example", DisplayName: "t"})
		u := mustCreateUser(t, d, CreateUserParams{Email: "u@atomic.example", DisplayName: "u", PasswordHash: ptr("old-hash")})
		if _, _, err := d.CreateSession(ctx, guardSession(org.ID, u.ID, "atomic-session"), "old-hash"); err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		state := func() (hash string, sessions int) {
			t.Helper()
			if err := d.SQL().QueryRowContext(ctx, "SELECT password_hash, (SELECT COUNT(*) FROM api_keys WHERE key_type = 'session_key') "+
				"FROM users WHERE email = 'u@atomic.example'").Scan(&hash, &sessions); err != nil {
				t.Fatalf("state: %v", err)
			}
			return hash, sessions
		}

		params := UpdateUserParams{Email: ptr("taken@atomic.example")}
		if _, err := d.ApplyUserUpdate(ctx, u.ID, params, &PasswordChange{Hash: "new-hash"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("ApplyUserUpdate with a taken email = %v, want ErrConflict", err)
		}
		if hash, sessions := state(); hash != "old-hash" || sessions != 1 {
			t.Errorf("after a refused update: hash = %q, sessions = %d", hash, sessions)
		}
		update, err := d.ApplyUserUpdate(ctx, u.ID, UpdateUserParams{}, &PasswordChange{Hash: "new-hash"})
		revoked := update.RevokedSessions
		if hash, sessions := state(); err != nil || len(revoked) != 1 || hash != "new-hash" || sessions != 0 {
			t.Errorf("after the change: err = %v, revoked = %d, hash = %q, sessions = %d", err, len(revoked), hash, sessions)
		}
	})
}

func guardSession(orgID, userID, hash string) CreateAPIKeyParams {
	return CreateAPIKeyParams{
		KeyHash: hash, KeyHint: "h", KeyType: "session_key", Name: hash,
		OrgID: orgID, UserID: &userID, CreatedBy: userID,
	}
}

// Deleting a user who is no system admin does not wait for the system admins.
func TestPostgresDeletingAUserLeavesSystemAdminsUnlocked(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	a := guardAdmin(t, d, "a@pg.example")
	u := mustCreateUser(t, d, CreateUserParams{Email: "u@pg.example", DisplayName: "u"})
	holder, err := d.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(ctx, "SELECT id FROM users WHERE id = $1 FOR UPDATE", a.ID); err != nil {
		t.Fatalf("lock admin: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if _, _, err := d.DeleteUserAndCleanup(short, u.ID); err != nil {
		t.Errorf("delete a normal user while an admin row is locked: %v", err)
	}
}

// A deletion that began before the user was promoted still meets the guard.
func TestPostgresPromotionDoesNotSlipPastDeletion(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pg-promote"})
	u := mustCreateUser(t, d, CreateUserParams{Email: "u@pg.example", DisplayName: "u", PasswordHash: ptr("old-hash")})
	mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: org.ID, UserID: u.ID, Role: "member"})
	if _, _, err := d.CreateSession(ctx, guardSession(org.ID, u.ID, "pg-promote-session"), "old-hash"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// The promotion holds the user row and stops at the session.
	promotion, deletion := runBlocked(t, ctx, d, "SELECT id FROM api_keys WHERE key_hash = 'pg-promote-session' FOR UPDATE",
		func() error {
			_, err := d.ApplyUserUpdate(ctx, u.ID, UpdateUserParams{IsSystemAdmin: boolPtr(true)}, &PasswordChange{Hash: "new-hash"})
			return err
		},
		func() error { _, _, err := d.DeleteUserAndCleanup(ctx, u.ID); return err })
	if promotion != nil || !errors.Is(deletion, ErrLastSystemAdmin) {
		t.Errorf("promotion = %v, deletion = %v, want nil and ErrLastSystemAdmin", promotion, deletion)
	}
}

// A sign-in that checked the old password waits for the password change and
// then stores nothing.
func TestPostgresSignInWaitsForPasswordChange(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pg-signin"})
	u := mustCreateUser(t, d, CreateUserParams{Email: "u@pg.example", DisplayName: "u", PasswordHash: ptr("old-hash")})
	if _, _, err := d.CreateSession(ctx, guardSession(org.ID, u.ID, "pg-old-session"), "old-hash"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	change, signIn := runBlocked(t, ctx, d, "SELECT id FROM api_keys WHERE key_hash = 'pg-old-session' FOR UPDATE",
		func() error {
			_, err := d.ApplyUserUpdate(ctx, u.ID, UpdateUserParams{}, &PasswordChange{Hash: "new-hash"})
			return err
		},
		func() error {
			_, _, err := d.CreateSession(ctx, guardSession(org.ID, u.ID, "pg-new-session"), "old-hash")
			return err
		})
	if change != nil || !errors.Is(signIn, ErrNotFound) {
		t.Errorf("change = %v, sign-in = %v, want nil and ErrNotFound", change, signIn)
	}
}

// promotionWorld is a member of one organization with a session, whose promotion
// with a new password stops at that session while it is held.
func promotionWorld(t *testing.T, ctx context.Context, d *DB) (org *Org, u *User, membershipID, hold string, promote func() error) {
	t.Helper()
	org = mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: "pg-promotion"})
	u = mustCreateUser(t, d, CreateUserParams{Email: "u@pg.example", DisplayName: "u", PasswordHash: ptr("old-hash")})
	membershipID = mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: org.ID, UserID: u.ID, Role: "member"}).ID
	if _, _, err := d.CreateSession(ctx, guardSession(org.ID, u.ID, "promotion-session"), "old-hash"); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	hold = "SELECT id FROM api_keys WHERE key_hash = 'promotion-session' FOR UPDATE"
	promote = func() error {
		_, err := d.ApplyUserUpdate(ctx, u.ID, UpdateUserParams{IsSystemAdmin: boolPtr(true)}, &PasswordChange{Hash: "new-hash"})
		return err
	}
	return org, u, membershipID, hold, promote
}

// The deletion of the only organization of a user who is being promoted waits
// for the promotion and then meets the guard.
func TestPostgresOrgDeletionWaitsForPromotion(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	org, _, _, hold, promote := promotionWorld(t, ctx, d)
	promotion, deletion := runBlocked(t, ctx, d, hold, promote,
		func() error { _, err := d.DeleteOrg(ctx, org.ID); return err })
	if promotion != nil || !errors.Is(deletion, ErrSoleOrgOfSystemAdmin) {
		t.Errorf("promotion = %v, deletion = %v, want nil and ErrSoleOrgOfSystemAdmin", promotion, deletion)
	}
}

// A promotion waits for the deletion of the only organization and is refused.
func TestPostgresPromotionWaitsForOrgDeletion(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	org, _, _, _, promote := promotionWorld(t, ctx, d)
	mustExec(t, d, "INSERT INTO org_sso_config (id, org_id) VALUES ('sso', ?)", org.ID)
	deletion, promotion := runBlocked(t, ctx, d, "SELECT id FROM org_sso_config FOR UPDATE",
		func() error { _, err := d.DeleteOrg(ctx, org.ID); return err }, promote)
	if deletion != nil || !errors.Is(promotion, ErrNoOrganization) {
		t.Errorf("deletion = %v, promotion = %v, want nil and ErrNoOrganization", deletion, promotion)
	}
}

// The removal of the only membership waits for a promotion and is then refused.
func TestPostgresMembershipRemovalWaitsForPromotion(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	_, _, membershipID, hold, promote := promotionWorld(t, ctx, d)
	promotion, removal := runBlocked(t, ctx, d, hold, promote,
		func() error { _, _, err := d.DeleteOrgMembership(ctx, membershipID); return err })
	if promotion != nil || !errors.Is(removal, ErrSoleOrgOfSystemAdmin) {
		t.Errorf("promotion = %v, removal = %v, want nil and ErrSoleOrgOfSystemAdmin", promotion, removal)
	}
}

// Two promotions of the same user take turns.
func TestPostgresSecondPromotionWaits(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	_, u, _, hold, promote := promotionWorld(t, ctx, d)
	first, second := runBlocked(t, ctx, d, hold, promote, func() error {
		_, err := d.UpdateUser(ctx, u.ID, UpdateUserParams{IsSystemAdmin: boolPtr(true)})
		return err
	})
	if first != nil || second != nil {
		t.Errorf("first = %v, second = %v, want both nil", first, second)
	}
}

// Promotions, deletions of organizations and removals of memberships of one user
// running at once do not deadlock and leave a system admin an organization.
func TestPostgresPromotionAgainstRemovals(t *testing.T) {
	t.Parallel()
	d, ctx := guardPostgresDB(t)
	guardAdmin(t, d, "root@mix.example")
	u := mustCreateUser(t, d, CreateUserParams{Email: "u@mix.example", DisplayName: "u"})
	for round := range 8 {
		var orgs []*Org
		var memberships []string
		for i := range 2 {
			org := mustCreateOrg(t, d, CreateOrgParams{Name: "Org", Slug: fmt.Sprintf("mix-%d-%d", round, i)})
			m := mustCreateMembership(t, d, CreateOrgMembershipParams{OrgID: org.ID, UserID: u.ID, Role: "member"})
			orgs, memberships = append(orgs, org), append(memberships, m.ID)
		}
		promote := func() error {
			_, err := d.UpdateUser(ctx, u.ID, UpdateUserParams{IsSystemAdmin: boolPtr(true)})
			return err
		}
		var wg sync.WaitGroup
		for _, op := range []func() error{
			promote,
			promote,
			func() error { _, err := d.DeleteOrg(ctx, orgs[0].ID); return err },
			func() error { _, _, err := d.DeleteOrgMembership(ctx, memberships[1]); return err },
		} {
			wg.Go(func() {
				if err := op(); err != nil && !errors.Is(err, ErrNoOrganization) && !errors.Is(err, ErrSoleOrgOfSystemAdmin) {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}
		wg.Wait()
		var stranded int
		if err := d.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE is_system_admin = 1 "+
			"AND deleted_at IS NULL AND NOT ("+usableSystemAdmin+")").Scan(&stranded); err != nil || stranded != 0 {
			t.Fatalf("round %d: system admins without an organization = %d, %v", round, stranded, err)
		}
		// Back to a user without any organization for the next round.
		if err := demote(ctx, d, u.ID); err != nil {
			t.Fatalf("round %d: demote: %v", round, err)
		}
		mustExec(t, d, "DELETE FROM org_memberships WHERE user_id = ?", u.ID)
	}
}
