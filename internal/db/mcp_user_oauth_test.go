package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type oauthFixture struct {
	user   *User
	server *MCPServer
}

func newOAuthFixture(t *testing.T, d *DB) oauthFixture {
	t.Helper()
	f := newPersonalFixture(t, d)
	p := defaultMCPParams("oauth-srv")
	p.AuthType = "oauth_user"
	p.OAuthIssuer = "https://as.example"
	p.OAuthTokenURL = "https://as.example/token"
	p.OAuthClientID = "client-1"
	p.OAuthResource = "https://rs.example/mcp"
	orgID := f.org.ID
	p.OrgID = &orgID
	return oauthFixture{user: f.owner, server: mustCreateMCPServer(t, d, p)}
}

func sampleToken(f oauthFixture, refresh string) MCPUserToken {
	enc := refresh
	return MCPUserToken{
		ServerID: f.server.ID, UserID: f.user.ID, AccessTokenEnc: "access-enc", RefreshTokenEnc: &enc,
		Scopes: "a b", Binding: f.server.OAuthUserBinding(),
	}
}

func TestMCPUserToken_UpsertGetAndRefreshCompareAndSet(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)

		if _, err := d.GetMCPUserToken(ctx, f.server.ID, f.user.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get before upsert: %v", err)
		}
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r1"), f.server.OAuthGeneration); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		got, err := d.GetMCPUserToken(ctx, f.server.ID, f.user.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != MCPUserTokenConnected || got.Binding != f.server.OAuthUserBinding() || got.AccessTokenEnc != "access-enc" {
			t.Fatalf("unexpected row: %+v", got)
		}
		// A second upsert replaces the first.
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r2"), f.server.OAuthGeneration); err != nil {
			t.Fatalf("second Upsert: %v", err)
		}
		list, err := d.ListMCPUserTokensByUser(ctx, f.user.ID)
		if err != nil || len(list) != 1 || *list[0].RefreshTokenEnc != "r2" {
			t.Fatalf("list = %+v, %v", list, err)
		}

		// A refresh is fenced by row id, version and lease owner: it applies
		// only for the holder of the lease at the version it was based on.
		got, _ = d.GetMCPUserToken(ctx, f.server.ID, f.user.ID)
		if got.Version != 1 {
			t.Fatalf("version after two upserts = %d, want 1", got.Version)
		}
		newRefresh := "r3"
		exp := FormatTimestamp(time.Now().Add(time.Hour))
		refreshed := RefreshedMCPUserToken{AccessTokenEnc: "a2", RefreshTokenEnc: &newRefresh, ExpiresAt: &exp}
		now := time.Now()
		if ok, err := d.ClaimMCPUserTokenRefreshLease(ctx, got.ID, got.Version, "me", now, now.Add(time.Minute)); err != nil || !ok {
			t.Fatalf("claim = %v, %v", ok, err)
		}
		if err := d.UpdateMCPUserTokenAfterRefresh(ctx, got.ID, got.Version-1, "me", refreshed); !errors.Is(err, ErrNotFound) {
			t.Fatalf("stale version: err = %v, want ErrNotFound", err)
		}
		if err := d.UpdateMCPUserTokenAfterRefresh(ctx, got.ID, got.Version, "someone-else", refreshed); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a writer that does not hold the lease: err = %v, want ErrNotFound", err)
		}
		if err := d.UpdateMCPUserTokenAfterRefresh(ctx, "another-row-id", got.Version, "me", refreshed); !errors.Is(err, ErrNotFound) {
			t.Fatalf("another row id: err = %v, want ErrNotFound", err)
		}
		if err := d.UpdateMCPUserTokenAfterRefresh(ctx, got.ID, got.Version, "me", refreshed); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		got, _ = d.GetMCPUserToken(ctx, f.server.ID, f.user.ID)
		if got.AccessTokenEnc != "a2" || *got.RefreshTokenEnc != "r3" || got.ExpiresAt == nil || got.Version != 2 {
			t.Fatalf("after refresh: %+v", got)
		}

		// A stale or lease-less writer cannot mark a newer state failed.
		if err := d.SetMCPUserTokenStatusFenced(ctx, got.ID, got.Version, "me", MCPUserTokenRefreshFailed); !errors.Is(err, ErrNotFound) {
			t.Fatalf("status write after the lease was released: err = %v, want ErrNotFound", err)
		}
		if ok, _ := d.ClaimMCPUserTokenRefreshLease(ctx, got.ID, got.Version, "me2", now, now.Add(time.Minute)); !ok {
			t.Fatal("second claim failed")
		}
		if err := d.SetMCPUserTokenStatusFenced(ctx, got.ID, 1, "me2", MCPUserTokenRefreshFailed); !errors.Is(err, ErrNotFound) {
			t.Fatalf("stale status write: err = %v, want ErrNotFound", err)
		}
		if err := d.SetMCPUserTokenStatusFenced(ctx, got.ID, got.Version, "me2", MCPUserTokenRefreshFailed); err != nil {
			t.Fatal(err)
		}
		got, _ = d.GetMCPUserToken(ctx, f.server.ID, f.user.ID)
		if got.Status != MCPUserTokenRefreshFailed {
			t.Errorf("status = %q", got.Status)
		}
		if existed, err := d.DeleteMCPUserToken(ctx, f.server.ID, f.user.ID); err != nil || !existed {
			t.Fatalf("Delete = %v, %v", existed, err)
		}
		if existed, _ := d.DeleteMCPUserToken(ctx, f.server.ID, f.user.ID); existed {
			t.Error("second Delete reported a row")
		}
	})
}

func TestMCPOAuthState_SingleUseExpiryAndPurge(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		now := time.Now()
		st := MCPOAuthState{ServerID: f.server.ID, UserID: f.user.ID, OrgID: *f.server.OrgID, CodeVerifierEnc: "v", RedirectPath: "/x"}

		if _, err := d.CreateMCPOAuthState(ctx, "hash-1", st, now.Add(10*time.Minute), 0); err != nil {
			t.Fatal(err)
		}
		got, err := d.ConsumeMCPOAuthState(ctx, "hash-1", now)
		if err != nil || got.UserID != f.user.ID || got.CodeVerifierEnc != "v" || got.RedirectPath != "/x" {
			t.Fatalf("Consume = %+v, %v", got, err)
		}
		if _, err := d.ConsumeMCPOAuthState(ctx, "hash-1", now); !errors.Is(err, ErrNotFound) {
			t.Errorf("second Consume: err = %v, want ErrNotFound", err)
		}
		if _, err := d.ConsumeMCPOAuthState(ctx, "missing", now); !errors.Is(err, ErrNotFound) {
			t.Errorf("unknown state: err = %v, want ErrNotFound", err)
		}

		if _, err := d.CreateMCPOAuthState(ctx, "hash-2", st, now.Add(time.Minute), 0); err != nil {
			t.Fatal(err)
		}
		if _, err := d.ConsumeMCPOAuthState(ctx, "hash-2", now.Add(2*time.Minute)); !errors.Is(err, ErrNotFound) {
			t.Errorf("expired state: err = %v, want ErrNotFound", err)
		}
		if _, err := d.CreateMCPOAuthState(ctx, "hash-2", st, now, 0); !errors.Is(err, ErrConflict) {
			t.Errorf("duplicate hash: err = %v, want ErrConflict", err)
		}

		n, err := d.PurgeMCPOAuthStates(ctx, now.Add(time.Hour))
		if err != nil || n != 2 {
			t.Errorf("Purge = %d, %v, want 2", n, err)
		}
	})
}

func TestMCPOAuthClient_UpsertAndGet(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		if _, err := d.GetMCPOAuthClient(ctx, f.server.ID, "https://as.example"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Get before upsert: %v", err)
		}
		secret := "enc-secret"
		if _, err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: "https://as.example", ClientID: "c1", ClientSecretEnc: &secret}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: "https://as.example", ClientID: "c2"}); err != nil {
			t.Fatal(err)
		}
		got, err := d.GetMCPOAuthClient(ctx, f.server.ID, "https://as.example")
		if err != nil || got.ClientID != "c2" || got.ClientSecretEnc != nil {
			t.Fatalf("Get = %+v, %v", got, err)
		}
	})
}

func TestUpdateMCPServer_BindingChangeDeletesOAuthState(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r1"), f.server.OAuthGeneration); err != nil {
			t.Fatal(err)
		}
		if _, err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: "https://as.example", ClientID: "c1"}); err != nil {
			t.Fatal(err)
		}
		name := "renamed"
		if _, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{Name: &name}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GetMCPUserToken(ctx, f.server.ID, f.user.ID); err != nil {
			t.Fatalf("token lost on rename: %v", err)
		}
		resource := "https://rs.example/other"
		if _, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{OAuthResource: &resource}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GetMCPUserToken(ctx, f.server.ID, f.user.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("token survived a resource change: %v", err)
		}
		if _, err := d.GetMCPOAuthClient(ctx, f.server.ID, "https://as.example"); !errors.Is(err, ErrNotFound) {
			t.Errorf("registered client survived a resource change: %v", err)
		}
	})
}

func TestMCPUserToken_RemovedWithMembershipUserAndOrg(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newPersonalFixture(t, d)
		orgID := f.org.ID
		p := defaultMCPParams("shared-oauth")
		p.AuthType = "oauth_user"
		p.OrgID = &orgID
		srv := mustCreateMCPServer(t, d, p)
		for _, u := range []*User{f.owner, f.other} {
			tok := MCPUserToken{ServerID: srv.ID, UserID: u.ID, AccessTokenEnc: "a", Binding: srv.OAuthUserBinding()}
			if err := d.UpsertMCPUserToken(ctx, tok, srv.OAuthGeneration); err != nil {
				t.Fatal(err)
			}
		}
		mems, err := d.ListOrgMemberships(ctx, orgID, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range mems {
			if m.UserID == f.owner.ID {
				if _, _, err := d.DeleteOrgMembership(ctx, m.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
		if _, err := d.GetMCPUserToken(ctx, srv.ID, f.owner.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("token survived the membership: %v", err)
		}
		if _, err := d.GetMCPUserToken(ctx, srv.ID, f.other.ID); err != nil {
			t.Errorf("another member's token was removed: %v", err)
		}
		if _, err := d.DeleteOrg(ctx, orgID); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GetMCPUserToken(ctx, srv.ID, f.other.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("token survived the org: %v", err)
		}
	})
}

func TestMCPUserToken_RefreshLease(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r1"), f.server.OAuthGeneration); err != nil {
			t.Fatal(err)
		}
		row, _ := d.GetMCPUserToken(ctx, f.server.ID, f.user.ID)
		now := time.Now()
		claim := func(id, owner string, version int64, at time.Time) bool {
			ok, err := d.ClaimMCPUserTokenRefreshLease(ctx, id, version, owner, at, at.Add(30*time.Second))
			if err != nil {
				t.Fatal(err)
			}
			return ok
		}
		if !claim(row.ID, "a", 0, now) {
			t.Fatal("first claim failed")
		}
		if claim(row.ID, "b", 0, now.Add(time.Second)) {
			t.Error("a second owner claimed a held lease")
		}
		if claim(row.ID, "a", 5, now.Add(time.Second)) {
			t.Error("a claim with a stale version succeeded")
		}
		if err := d.ReleaseMCPUserTokenRefreshLease(ctx, row.ID, "b"); err != nil {
			t.Fatal(err)
		}
		if claim(row.ID, "b", 0, now.Add(time.Second)) {
			t.Error("a release by a non-owner freed the lease")
		}
		if !claim(row.ID, "b", 0, now.Add(time.Minute)) {
			t.Error("an expired lease was not taken over")
		}
		// The holder that was taken over can neither write nor release.
		if err := d.UpdateMCPUserTokenAfterRefresh(ctx, row.ID, 0, "a", RefreshedMCPUserToken{AccessTokenEnc: "late"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("a write by the overtaken holder: err = %v, want ErrNotFound", err)
		}
		if err := d.ReleaseMCPUserTokenRefreshLease(ctx, row.ID, "a"); err != nil {
			t.Fatal(err)
		}
		if claim(row.ID, "c", 0, now.Add(time.Minute+time.Second)) {
			t.Error("the overtaken holder's release freed the new holder's lease")
		}
		if err := d.ReleaseMCPUserTokenRefreshLease(ctx, row.ID, "b"); err != nil {
			t.Fatal(err)
		}
		if !claim(row.ID, "c", 0, now.Add(time.Minute)) {
			t.Error("a released lease was not claimable")
		}
		// A new grant clears the lease.
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r2"), f.server.OAuthGeneration); err != nil {
			t.Fatal(err)
		}
		got, _ := d.GetMCPUserToken(ctx, f.server.ID, f.user.ID)
		if !claim(got.ID, "d", got.Version, now.Add(time.Minute)) {
			t.Error("a reconnect did not clear the lease")
		}

		// A delete followed by a reconnect is a new row: nothing based on the
		// old one, whatever its version, applies to it.
		if _, err := d.DeleteMCPUserToken(ctx, f.server.ID, f.user.ID); err != nil {
			t.Fatal(err)
		}
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r3"), f.server.OAuthGeneration); err != nil {
			t.Fatal(err)
		}
		fresh, _ := d.GetMCPUserToken(ctx, f.server.ID, f.user.ID)
		if fresh.ID == got.ID {
			t.Fatal("a recreated grant kept the row id")
		}
		if err := d.UpdateMCPUserTokenAfterRefresh(ctx, got.ID, fresh.Version, "d", RefreshedMCPUserToken{AccessTokenEnc: "old"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("a refresh of the deleted grant reached the new one: %v", err)
		}
		if err := d.SetMCPUserTokenStatusFenced(ctx, got.ID, fresh.Version, "d", MCPUserTokenRefreshFailed); !errors.Is(err, ErrNotFound) {
			t.Errorf("a failure of the deleted grant reached the new one: %v", err)
		}
	})
}

func TestUpsertMCPUserToken_RefusesAChangedGeneration(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		resource := "https://rs.example/changed"
		if _, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{OAuthResource: &resource}); err != nil {
			t.Fatal(err)
		}
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r1"), f.server.OAuthGeneration); !errors.Is(err, ErrOAuthGenerationChanged) {
			t.Fatalf("err = %v, want ErrOAuthGenerationChanged", err)
		}
		if _, err := d.GetMCPUserToken(ctx, f.server.ID, f.user.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("a grant was written under a stale generation: %v", err)
		}
		// A new client secret advances the generation without removing tokens.
		cur, _ := d.GetMCPServer(ctx, f.server.ID)
		tok := sampleToken(f, "r1")
		tok.Binding = cur.OAuthUserBinding()
		if err := d.UpsertMCPUserToken(ctx, tok, cur.OAuthGeneration); err != nil {
			t.Fatal(err)
		}
		secret := "enc-secret"
		updated, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{OAuthClientSecretEnc: &secret, ExpectedURL: &cur.URL, ExpectedAuthType: &cur.AuthType, ExpectedOAuthTokenURL: &cur.OAuthTokenURL})
		if err != nil {
			t.Fatal(err)
		}
		if updated.OAuthGeneration != cur.OAuthGeneration+1 {
			t.Errorf("generation = %d, want %d", updated.OAuthGeneration, cur.OAuthGeneration+1)
		}
		if _, err := d.GetMCPUserToken(ctx, f.server.ID, f.user.ID); err != nil {
			t.Errorf("a client secret change removed the tokens: %v", err)
		}
		if err := d.UpsertMCPUserToken(ctx, tok, cur.OAuthGeneration); !errors.Is(err, ErrOAuthGenerationChanged) {
			t.Errorf("a grant pinned to the old secret was stored: %v", err)
		}
	})
}

func TestMCPOAuthStates_ConcurrentUserDeletionDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newPersonalFixture(t, d)
		orgID := f.org.ID
		p := defaultMCPParams("racing")
		p.AuthType = "oauth_user"
		p.OrgID = &orgID
		srv := mustCreateMCPServer(t, d, p)
		for i := 0; i < 20; i++ {
			u := mustCreateUser(t, d, CreateUserParams{Email: fmt.Sprintf("racer%d@example.com", i), DisplayName: "R", PasswordHash: testPasswordHash(t), AuthProvider: "local"})
			if _, err := d.CreateOrgMembership(ctx, CreateOrgMembershipParams{OrgID: orgID, UserID: u.ID, Role: "member"}); err != nil {
				t.Fatal(err)
			}
			errs := make(chan error, 3)
			go func() {
				_, err := d.CreateMCPOAuthState(ctx, fmt.Sprintf("h-%d", i), MCPOAuthState{ServerID: srv.ID, UserID: u.ID, OrgID: orgID, CodeVerifierEnc: "v"}, time.Now().Add(time.Minute), srv.OAuthGeneration)
				if errors.Is(err, ErrNotFound) {
					err = nil // the user was deleted first: refused, as it should be
				}
				errs <- err
			}()
			go func() {
				err := d.UpsertMCPUserToken(ctx, MCPUserToken{ServerID: srv.ID, UserID: u.ID, AccessTokenEnc: "a", Binding: srv.OAuthUserBinding()}, srv.OAuthGeneration)
				if errors.Is(err, ErrNotFound) {
					err = nil
				}
				errs <- err
			}()
			go func() { errs <- d.DeleteUser(ctx, u.ID) }()
			for k := 0; k < 3; k++ {
				if err := <-errs; err != nil {
					t.Fatalf("iteration %d: %v", i, err)
				}
			}
			var states, tokens int
			_ = d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_oauth_states WHERE user_id = "+d.dialect.Placeholder(1), u.ID).Scan(&states)
			_ = d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_user_tokens WHERE user_id = "+d.dialect.Placeholder(1), u.ID).Scan(&tokens)
			if states != 0 || tokens != 0 {
				t.Fatalf("iteration %d: %d states and %d tokens remain for a deleted user", i, states, tokens)
			}
		}
	})
}

func TestCreateMCPOAuthState_RefusesStaleGeneration(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		st := MCPOAuthState{ServerID: f.server.ID, UserID: f.user.ID, OrgID: *f.server.OrgID, CodeVerifierEnc: "v"}
		resource := "https://rs.example/changed"
		updated, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{OAuthResource: &resource})
		if err != nil {
			t.Fatal(err)
		}
		if updated.OAuthGeneration != f.server.OAuthGeneration+1 {
			t.Fatalf("generation = %d, want %d", updated.OAuthGeneration, f.server.OAuthGeneration+1)
		}
		if _, err := d.CreateMCPOAuthState(ctx, "h-old", st, time.Now().Add(time.Minute), f.server.OAuthGeneration); !errors.Is(err, ErrOAuthGenerationChanged) {
			t.Errorf("stale generation: err = %v, want ErrOAuthGenerationChanged", err)
		}
		if _, err := d.CreateMCPOAuthState(ctx, "h-new", st, time.Now().Add(time.Minute), updated.OAuthGeneration); err != nil {
			t.Errorf("current generation: %v", err)
		}
	})
}

func TestUpdateMCPServer_KeepOAuthClientsExemption(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		if _, err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: "https://as.example", ClientID: "dcr-1"}); err != nil {
			t.Fatal(err)
		}
		id := "dcr-1"
		if _, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{OAuthClientID: &id, KeepOAuthClients: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GetMCPOAuthClient(ctx, f.server.ID, "https://as.example"); err != nil {
			t.Errorf("the exempted registration was deleted: %v", err)
		}
	})
}

func TestRollBackMCPOAuthClient(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		issuer := "https://as.example"
		previous := MCPOAuthClient{ServerID: f.server.ID, Issuer: issuer, ClientID: "old-client", RedirectURI: "https://v.example/cb"}
		if _, err := d.UpsertMCPOAuthClient(ctx, previous); err != nil {
			t.Fatal(err)
		}
		previous, _ = func() (MCPOAuthClient, error) {
			c, err := d.GetMCPOAuthClient(ctx, f.server.ID, issuer)
			return *c, err
		}()
		// A new registration replaces the row.
		createdID, err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: issuer, ClientID: "new-client", RedirectURI: "https://v.example/cb2"})
		if err != nil {
			t.Fatal(err)
		}
		// The roll back target is the pair the write itself returned, not a
		// lookup by server and issuer.
		created := &MCPOAuthClient{ID: createdID, ServerID: f.server.ID, ClientID: "new-client"}
		if createdID != previous.ID {
			t.Fatalf("the replacing upsert returned row %s, want the replaced row %s", createdID, previous.ID)
		}

		// Another row id, or another client id, is not the registration this
		// request made: nothing is deleted.
		if err := d.RollBackMCPOAuthClient(ctx, MCPOAuthClient{ID: "another-id", ClientID: created.ClientID}, &previous); err != nil {
			t.Fatal(err)
		}
		if err := d.RollBackMCPOAuthClient(ctx, MCPOAuthClient{ID: created.ID, ClientID: "someone-elses"}, &previous); err != nil {
			t.Fatal(err)
		}
		if got, err := d.GetMCPOAuthClient(ctx, f.server.ID, issuer); err != nil || got.ClientID != "new-client" {
			t.Fatalf("a roll back of something else changed the row: %+v, %v", got, err)
		}

		// A registration a server has installed is in use and stays.
		inUse := "new-client"
		if _, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{OAuthClientID: &inUse, KeepOAuthClients: true}); err != nil {
			t.Fatal(err)
		}
		if err := d.RollBackMCPOAuthClient(ctx, *created, &previous); err != nil {
			t.Fatal(err)
		}
		if got, err := d.GetMCPOAuthClient(ctx, f.server.ID, issuer); err != nil || got.ClientID != "new-client" {
			t.Fatalf("a registration in use was rolled back: %+v, %v", got, err)
		}

		// Not installed: it goes, and the one it replaced comes back.
		other := "something-else"
		if _, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{OAuthClientID: &other, KeepOAuthClients: true}); err != nil {
			t.Fatal(err)
		}
		if err := d.RollBackMCPOAuthClient(ctx, *created, &previous); err != nil {
			t.Fatal(err)
		}
		got, err := d.GetMCPOAuthClient(ctx, f.server.ID, issuer)
		if err != nil || got.ClientID != "old-client" || got.ID != previous.ID {
			t.Fatalf("after the roll back: %+v, %v; want the replaced registration back", got, err)
		}
	})
}

func TestMCPCleanupPaths_ConcurrentMembershipRemovalsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newPersonalFixture(t, d)
		orgID := f.org.ID
		shared := defaultMCPParams("shared-racing")
		shared.AuthType = "oauth_user"
		shared.OrgID = &orgID
		sharedSrv := mustCreateMCPServer(t, d, shared)
		for round := 0; round < 12; round++ {
			var users []*User
			var memberships []string
			for i := 0; i < 4; i++ {
				u := mustCreateUser(t, d, CreateUserParams{Email: fmt.Sprintf("m%d-%d@example.com", round, i), DisplayName: "M", PasswordHash: testPasswordHash(t), AuthProvider: "local"})
				m, err := d.CreateOrgMembership(ctx, CreateOrgMembershipParams{OrgID: orgID, UserID: u.ID, Role: "member"})
				if err != nil {
					t.Fatal(err)
				}
				users, memberships = append(users, u), append(memberships, m.ID)
				mine := defaultMCPParams(fmt.Sprintf("mine-%d-%d", round, i))
				mine.OrgID = &orgID
				mine.OwnerUserID = &u.ID
				mustCreateMCPServer(t, d, mine)
				if err := d.UpsertMCPUserToken(ctx, MCPUserToken{ServerID: sharedSrv.ID, UserID: u.ID, AccessTokenEnc: "a", Binding: sharedSrv.OAuthUserBinding()}, sharedSrv.OAuthGeneration); err != nil {
					t.Fatal(err)
				}
			}
			errs := make(chan error, len(memberships))
			for _, id := range memberships {
				go func() { _, _, err := d.DeleteOrgMembership(ctx, id); errs <- err }()
			}
			for range memberships {
				if err := <-errs; err != nil {
					t.Fatalf("round %d: %v", round, err)
				}
			}
			for _, u := range users {
				var n int
				_ = d.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_user_tokens WHERE user_id = "+d.dialect.Placeholder(1), u.ID).Scan(&n)
				if n != 0 {
					t.Fatalf("round %d: %d tokens remain for a removed member", round, n)
				}
			}
		}
	})
}

func TestRollBackMCPOAuthClient_ConcurrentWithBindingUpdatesDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		issuer := "https://as.example"
		for round := 0; round < 25; round++ {
			clientID := fmt.Sprintf("client-%d", round)
			rowID, err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: issuer, ClientID: clientID, RedirectURI: "https://v.example/cb"})
			if err != nil {
				t.Fatal(err)
			}
			created := MCPOAuthClient{ID: rowID, ServerID: f.server.ID, ClientID: clientID}
			resource := fmt.Sprintf("https://rs.example/r%d", round)
			errs := make(chan error, 3)
			go func() { errs <- d.RollBackMCPOAuthClient(ctx, created, nil) }()
			go func() {
				_, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{OAuthResource: &resource})
				errs <- err
			}()
			go func() {
				_, err := d.UpdateMCPServer(ctx, f.server.ID, UpdateMCPServerParams{OAuthClientID: &clientID, KeepOAuthClients: true})
				errs <- err
			}()
			for k := 0; k < 3; k++ {
				if err := <-errs; err != nil {
					t.Fatalf("round %d: %v", round, err)
				}
			}
		}
	})
}

// TestRollBackMCPOAuthClient_TakesTheServerLockBeforeTheClientRow replays the
// order of a binding update (server row first, then the clients it purges)
// against a roll back that starts while the update holds the server: with the
// documented order the roll back waits for the server and nothing deadlocks.
func TestRollBackMCPOAuthClient_TakesTheServerLockBeforeTheClientRow(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		rowID, err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: "https://as.example", ClientID: "c", RedirectURI: "https://v.example/cb"})
		if err != nil {
			t.Fatal(err)
		}
		p := d.dialect.Placeholder
		locked, proceed := make(chan struct{}), make(chan struct{})
		updateDone := make(chan error, 1)
		go func() {
			updateDone <- d.WithTx(ctx, func(q Querier) error {
				query := "SELECT 1 FROM mcp_servers WHERE id = " + p(1)
				if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
					query += " FOR UPDATE"
				}
				var one int
				if err := q.QueryRowContext(ctx, query, f.server.ID).Scan(&one); err != nil {
					return err
				}
				close(locked)
				<-proceed
				_, err := q.ExecContext(ctx, "DELETE FROM mcp_oauth_clients WHERE server_id = "+p(1), f.server.ID)
				return err
			})
		}()
		<-locked
		rollbackDone := make(chan error, 1)
		go func() {
			rollbackDone <- d.RollBackMCPOAuthClient(ctx, MCPOAuthClient{ID: rowID, ServerID: f.server.ID, ClientID: "c"}, nil)
		}()
		time.Sleep(300 * time.Millisecond) // the roll back has taken whatever it takes first
		close(proceed)
		for _, ch := range []chan error{updateDone, rollbackDone} {
			select {
			case err := <-ch:
				if err != nil {
					t.Fatalf("%v (a deadlock means the roll back took the client row before the server)", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("timed out: the transactions are stuck")
			}
		}
	})
}

func TestUpdateMCPServer_RequireMakesTheUpdateConditional(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		f := newOAuthFixture(t, d)
		cur, err := d.GetMCPServer(ctx, f.server.ID)
		if err != nil {
			t.Fatal(err)
		}
		scopes := "read"
		fromDiscovery := true
		update := func(req UpdateRequirement) error {
			_, err := d.UpdateMCPServer(ctx, cur.ID, UpdateMCPServerParams{OAuthScopes: &scopes, OAuthScopesFromDiscovery: &fromDiscovery, Require: &req})
			return err
		}
		base := UpdateRequirement{OAuthGeneration: cur.OAuthGeneration, AuthType: cur.AuthType, URL: cur.URL}
		for name, req := range map[string]UpdateRequirement{
			"generation": {OAuthGeneration: base.OAuthGeneration + 1, AuthType: base.AuthType, URL: base.URL},
			"auth type":  {OAuthGeneration: base.OAuthGeneration, AuthType: "oauth", URL: base.URL},
			"url":        {OAuthGeneration: base.OAuthGeneration, AuthType: base.AuthType, URL: "https://elsewhere.example/mcp"},
		} {
			if err := update(req); !errors.Is(err, ErrServerChanged) {
				t.Errorf("a different %s: err = %v, want ErrServerChanged", name, err)
			}
		}
		if got, _ := d.GetMCPServer(ctx, cur.ID); got.OAuthScopes != cur.OAuthScopes || got.OAuthScopesFromDiscovery {
			t.Fatalf("a refused update wrote: %+v", got)
		}
		if err := update(base); err != nil {
			t.Fatalf("matching requirement: %v", err)
		}
		if got, _ := d.GetMCPServer(ctx, cur.ID); got.OAuthScopes != "read" || !got.OAuthScopesFromDiscovery {
			t.Errorf("the matching update did not apply: %+v", got)
		}
	})
}
