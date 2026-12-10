package db

import (
	"context"
	"errors"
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
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r1")); err != nil {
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
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r2")); err != nil {
			t.Fatalf("second Upsert: %v", err)
		}
		list, err := d.ListMCPUserTokensByUser(ctx, f.user.ID)
		if err != nil || len(list) != 1 || *list[0].RefreshTokenEnc != "r2" {
			t.Fatalf("list = %+v, %v", list, err)
		}

		// The refresh applies only against the refresh token it was based on.
		stale := "r1"
		newRefresh := "r3"
		exp := FormatTimestamp(time.Now().Add(time.Hour))
		err = d.UpdateMCPUserTokenAfterRefresh(ctx, f.server.ID, f.user.ID, &stale, RefreshedMCPUserToken{AccessTokenEnc: "a2", RefreshTokenEnc: &newRefresh, ExpiresAt: &exp})
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("stale refresh: err = %v, want ErrNotFound", err)
		}
		current := "r2"
		if err := d.UpdateMCPUserTokenAfterRefresh(ctx, f.server.ID, f.user.ID, &current, RefreshedMCPUserToken{AccessTokenEnc: "a2", RefreshTokenEnc: &newRefresh, ExpiresAt: &exp}); err != nil {
			t.Fatalf("refresh: %v", err)
		}
		got, _ = d.GetMCPUserToken(ctx, f.server.ID, f.user.ID)
		if got.AccessTokenEnc != "a2" || *got.RefreshTokenEnc != "r3" || got.ExpiresAt == nil {
			t.Fatalf("after refresh: %+v", got)
		}

		if err := d.SetMCPUserTokenStatus(ctx, f.server.ID, f.user.ID, MCPUserTokenRefreshFailed); err != nil {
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

		if _, err := d.CreateMCPOAuthState(ctx, "hash-1", st, now.Add(10*time.Minute)); err != nil {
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

		if _, err := d.CreateMCPOAuthState(ctx, "hash-2", st, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if _, err := d.ConsumeMCPOAuthState(ctx, "hash-2", now.Add(2*time.Minute)); !errors.Is(err, ErrNotFound) {
			t.Errorf("expired state: err = %v, want ErrNotFound", err)
		}
		if _, err := d.CreateMCPOAuthState(ctx, "hash-2", st, now); !errors.Is(err, ErrConflict) {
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
		if err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: "https://as.example", ClientID: "c1", ClientSecretEnc: &secret}); err != nil {
			t.Fatal(err)
		}
		if err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: "https://as.example", ClientID: "c2"}); err != nil {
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
		if err := d.UpsertMCPUserToken(ctx, sampleToken(f, "r1")); err != nil {
			t.Fatal(err)
		}
		if err := d.UpsertMCPOAuthClient(ctx, MCPOAuthClient{ServerID: f.server.ID, Issuer: "https://as.example", ClientID: "c1"}); err != nil {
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
			if err := d.UpsertMCPUserToken(ctx, tok); err != nil {
				t.Fatal(err)
			}
		}
		mems, err := d.ListOrgMemberships(ctx, orgID, "", 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range mems {
			if m.UserID == f.owner.ID {
				if err := d.DeleteOrgMembership(ctx, m.ID); err != nil {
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
		if err := d.DeleteOrg(ctx, orgID); err != nil {
			t.Fatal(err)
		}
		if _, err := d.GetMCPUserToken(ctx, srv.ID, f.other.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("token survived the org: %v", err)
		}
	})
}
