package db

import (
	"context"
	"errors"
	"testing"
)

// TestUpdateMCPServer_CredentialBinding verifies that stored credentials are
// bound to the url and oauth token url they were saved for, on every
// supported dialect.
func TestUpdateMCPServer_CredentialBinding(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		seed := func(alias string) *MCPServer {
			t.Helper()
			s, err := d.CreateMCPServer(ctx, CreateMCPServerParams{
				Name: alias, Alias: alias, URL: "https://a.example.com/mcp", AuthType: "oauth",
			})
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			s, err = d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{
				AuthTokenEnc:         ptr("tok"),
				OAuthTokenURL:        ptr("https://auth.example.com/token"),
				OAuthClientSecretEnc: ptr("sec"),
			})
			if err != nil {
				t.Fatalf("seed credentials: %v", err)
			}
			if s.AuthTokenEnc == nil || s.OAuthClientSecretEnc == nil {
				t.Fatal("seed did not store credentials")
			}
			return s
		}

		tests := []struct {
			name       string
			params     UpdateMCPServerParams
			wantToken  bool
			wantSecret bool
		}{
			{"name only keeps both", UpdateMCPServerParams{Name: ptr("n")}, true, true},
			{"same url keeps both", UpdateMCPServerParams{URL: ptr("https://a.example.com/mcp")}, true, true},
			{"new url clears both", UpdateMCPServerParams{URL: ptr("https://b.example.com/mcp")}, false, false},
			{"new url with new token keeps only the new token", UpdateMCPServerParams{URL: ptr("https://b.example.com/mcp"), AuthTokenEnc: ptr("tok2")}, true, false},
			{"new url with new secret keeps only the new secret", UpdateMCPServerParams{URL: ptr("https://b.example.com/mcp"), OAuthClientSecretEnc: ptr("sec2")}, false, true},
			{"same token url keeps both", UpdateMCPServerParams{OAuthTokenURL: ptr("https://auth.example.com/token")}, true, true},
			{"new token url clears only the secret", UpdateMCPServerParams{OAuthTokenURL: ptr("https://auth2.example.com/token")}, true, false},
			{"new token url with new secret keeps the secret", UpdateMCPServerParams{OAuthTokenURL: ptr("https://auth2.example.com/token"), OAuthClientSecretEnc: ptr("sec2")}, true, true},
			{"new url and same token url clears both", UpdateMCPServerParams{URL: ptr("https://b.example.com/mcp"), OAuthTokenURL: ptr("https://auth.example.com/token")}, false, false},
		}
		for i, tc := range tests {
			s := seed("bind-" + string(rune('a'+i)))
			got, err := d.UpdateMCPServer(ctx, s.ID, tc.params)
			if err != nil {
				t.Fatalf("%s: update: %v", tc.name, err)
			}
			if gotToken := got.AuthTokenEnc != nil && *got.AuthTokenEnc != ""; gotToken != tc.wantToken {
				t.Errorf("%s: token stored = %v, want %v", tc.name, gotToken, tc.wantToken)
			}
			if gotSecret := got.OAuthClientSecretEnc != nil && *got.OAuthClientSecretEnc != ""; gotSecret != tc.wantSecret {
				t.Errorf("%s: secret stored = %v, want %v", tc.name, gotSecret, tc.wantSecret)
			}
		}
	})
}

// TestUpdateMCPServer_CredentialWriteBoundToExpectedDestination simulates a
// destination change between the caller's read and its credential write: the
// write carries the destination it was prepared for and is rejected, with
// nothing written, once the row has moved on.
func TestUpdateMCPServer_CredentialWriteBoundToExpectedDestination(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		s, err := d.CreateMCPServer(ctx, CreateMCPServerParams{
			Name: "bound", Alias: "bound", URL: "https://a.example.com/mcp", AuthType: "oauth",
			OAuthTokenURL: "https://auth.example.com/token",
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}

		// The destination moves after the caller read the row.
		if _, err := d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{URL: ptr("https://b.example.com/mcp")}); err != nil {
			t.Fatalf("move url: %v", err)
		}

		_, err = d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{
			AuthTokenEnc: ptr("tok"),
			ExpectedURL:  ptr("https://a.example.com/mcp"),
		})
		if !errors.Is(err, ErrDestinationChanged) {
			t.Fatalf("stale url token write: error = %v, want ErrDestinationChanged", err)
		}
		_, err = d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{
			OAuthClientSecretEnc:  ptr("sec"),
			ExpectedURL:           ptr("https://b.example.com/mcp"),
			ExpectedOAuthTokenURL: ptr("https://old-auth.example.com/token"),
		})
		if !errors.Is(err, ErrDestinationChanged) {
			t.Fatalf("stale token url secret write: error = %v, want ErrDestinationChanged", err)
		}
		got, err := d.GetMCPServer(ctx, s.ID)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if got.AuthTokenEnc != nil || got.OAuthClientSecretEnc != nil {
			t.Fatal("a rejected credential write stored a value")
		}

		// Matching destination applies; unknown ids stay not found.
		if _, err := d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{
			AuthTokenEnc:          ptr("tok"),
			OAuthClientSecretEnc:  ptr("sec"),
			ExpectedURL:           ptr("https://b.example.com/mcp"),
			ExpectedOAuthTokenURL: ptr("https://auth.example.com/token"),
		}); err != nil {
			t.Fatalf("matching write: %v", err)
		}
		_, err = d.UpdateMCPServer(ctx, "missing-id", UpdateMCPServerParams{
			AuthTokenEnc: ptr("tok"), ExpectedURL: ptr("https://b.example.com/mcp"),
		})
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing server: error = %v, want ErrNotFound", err)
		}

		// A credential written together with its own new url needs no guard.
		if _, err := d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{
			URL: ptr("https://c.example.com/mcp"), AuthTokenEnc: ptr("tok3"), ExpectedURL: ptr("https://stale.example.com"),
		}); err != nil {
			t.Fatalf("credential with its own url: %v", err)
		}
	})
}

// TestUpdateMCPServer_AuthTypeChangeClearsCredentials verifies credentials
// that no longer fit the auth type are removed in the same statement.
func TestUpdateMCPServer_AuthTypeChangeClearsCredentials(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		tests := []struct {
			name       string
			authType   string
			wantToken  bool
			wantSecret bool
		}{
			{"to header keeps token, drops secret", "header", true, false},
			{"to bearer keeps token, drops secret", "bearer", true, false},
			{"to none drops both", "none", false, false},
			{"to oauth drops token, keeps secret", "oauth", false, true},
		}
		for i, tc := range tests {
			s, err := d.CreateMCPServer(ctx, CreateMCPServerParams{
				Name: tc.name, Alias: "authtype-" + string(rune('a'+i)), URL: "https://a.example.com", AuthType: "bearer",
				AuthTokenEnc: ptr("tok"), OAuthClientSecretEnc: ptr("sec"),
			})
			if err != nil {
				t.Fatalf("%s: create: %v", tc.name, err)
			}
			if s.AuthTokenEnc == nil || s.OAuthClientSecretEnc == nil {
				t.Fatalf("%s: create did not insert the credentials with the row", tc.name)
			}
			got, err := d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{AuthType: ptr(tc.authType)})
			if err != nil {
				t.Fatalf("%s: update: %v", tc.name, err)
			}
			if (got.AuthTokenEnc != nil) != tc.wantToken || (got.OAuthClientSecretEnc != nil) != tc.wantSecret {
				t.Errorf("%s: token=%v secret=%v, want token=%v secret=%v", tc.name,
					got.AuthTokenEnc != nil, got.OAuthClientSecretEnc != nil, tc.wantToken, tc.wantSecret)
			}
		}
	})
}

// TestMCPServer_NullOAuthColumnsScan verifies rows whose nullable OAuth text
// columns hold NULL are read as empty strings by every read and by update.
func TestMCPServer_NullOAuthColumnsScan(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		s, err := d.CreateMCPServer(ctx, CreateMCPServerParams{
			Name: "nulls", Alias: "nulls", URL: "https://a.example.com/mcp", AuthType: "none",
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		if _, err := d.SQL().ExecContext(ctx,
			"UPDATE mcp_servers SET oauth_token_url = NULL, oauth_client_id = NULL, oauth_scopes = NULL WHERE id = "+d.dialect.Placeholder(1), s.ID); err != nil {
			t.Fatalf("null out columns: %v", err)
		}

		got, err := d.GetMCPServer(ctx, s.ID)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if got.OAuthTokenURL != "" || got.OAuthClientID != "" || got.OAuthScopes != "" {
			t.Errorf("get: oauth fields = %q/%q/%q, want empty", got.OAuthTokenURL, got.OAuthClientID, got.OAuthScopes)
		}
		if _, err := d.GetMCPServerByAlias(ctx, "nulls"); err != nil {
			t.Errorf("get by alias: %v", err)
		}
		list, err := d.ListMCPServers(ctx)
		if err != nil || len(list) == 0 {
			t.Errorf("list: %v (%d rows)", err, len(list))
		}
		if _, err := d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{Name: ptr("renamed")}); err != nil {
			t.Errorf("update: %v", err)
		}
	})
}

// TestUpdateMCPServer_CredentialWriteBoundToExpectedAuthType verifies a
// credential write prepared for one auth type is rejected, with nothing
// written, once the row has another.
func TestUpdateMCPServer_CredentialWriteBoundToExpectedAuthType(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		s, err := d.CreateMCPServer(ctx, CreateMCPServerParams{
			Name: "typed", Alias: "typed", URL: "https://a.example.com/mcp", AuthType: "bearer",
		})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		if _, err := d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{AuthType: ptr("none")}); err != nil {
			t.Fatalf("change auth type: %v", err)
		}
		_, err = d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{
			AuthTokenEnc:     ptr("tok"),
			ExpectedURL:      ptr("https://a.example.com/mcp"),
			ExpectedAuthType: ptr("bearer"),
		})
		if !errors.Is(err, ErrDestinationChanged) {
			t.Fatalf("stale auth type write: error = %v, want ErrDestinationChanged", err)
		}
		got, err := d.GetMCPServer(ctx, s.ID)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		if got.AuthTokenEnc != nil {
			t.Fatal("a rejected credential write stored a value")
		}
		if _, err := d.UpdateMCPServer(ctx, s.ID, UpdateMCPServerParams{
			AuthTokenEnc: ptr("tok"), ExpectedAuthType: ptr("none"),
		}); err != nil {
			t.Fatalf("matching auth type: %v", err)
		}
	})
}
