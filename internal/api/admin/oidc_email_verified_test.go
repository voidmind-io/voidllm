// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"

	"github.com/voidmind-io/voidllm/internal/db"
)

func dropEmailVerified(claims jwt.MapClaims) { delete(claims, "email_verified") }

func closeBody(t *testing.T, resp *http.Response) {
	t.Helper()
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
}

func countRows(t *testing.T, database *db.DB, table string) int {
	t.Helper()
	var n int
	if err := database.SQL().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// A refused sign-in must leave no trace: no user and no session.
func TestOIDCCallback_MissingEmailVerifiedCreatesNothing(t *testing.T) {
	t.Parallel()

	database, keyCache, callback := newSSOAppWith(t, "TestOIDC_MissingEmailVerified",
		ssoSetup{claims: dropEmailVerified})

	resp := callback()
	defer closeBody(t, resp)

	if loc := resp.Header.Get("Location"); loc != "/login?error=exchange_failed" {
		t.Errorf("redirect = %q, want /login?error=exchange_failed", loc)
	}
	for _, ck := range resp.Cookies() {
		if ck.Name == "voidllm_oidc_token" {
			t.Error("a session cookie was set")
		}
	}
	for _, table := range []string{"users", "api_keys"} {
		if n := countRows(t, database, table); n != 0 {
			t.Errorf("%s has %d rows, want 0", table, n)
		}
	}
	if n := keyCache.Len(); n != 0 {
		t.Errorf("key cache holds %d entries, want 0", n)
	}
}

func TestOIDCCallback_AllowedMissingEmailVerifiedSignsIn(t *testing.T) {
	t.Parallel()

	database, keyCache, callback := newSSOAppWith(t, "TestOIDC_AllowedMissingEmailVerified",
		ssoSetup{claims: dropEmailVerified, allowMissingEmailVerified: true})

	resp := callback()
	defer closeBody(t, resp)

	if loc := resp.Header.Get("Location"); loc != "/auth/callback" {
		t.Fatalf("redirect = %q, want /auth/callback", loc)
	}
	var token string
	for _, ck := range resp.Cookies() {
		if ck.Name == "voidllm_oidc_token" {
			token = ck.Value
		}
	}
	if token == "" {
		t.Error("no session cookie")
	}
	for _, table := range []string{"users", "api_keys"} {
		if n := countRows(t, database, table); n != 1 {
			t.Errorf("%s has %d rows, want 1", table, n)
		}
	}
	if n := keyCache.Len(); n != 1 {
		t.Errorf("key cache holds %d entries, want 1", n)
	}
}

// The log tells the operator which setting applies, without naming the user.
func TestOIDCCallback_MissingEmailVerifiedLog(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	_, _, callback := newSSOAppWith(t, "TestOIDC_MissingEmailVerifiedLog",
		ssoSetup{claims: dropEmailVerified, log: &logs})

	resp := callback()
	defer closeBody(t, resp)

	got := logs.String()
	if !strings.Contains(got, "settings.sso.allow_missing_email_verified") {
		t.Errorf("the log does not name the setting: %s", got)
	}
	for _, private := range []string{"sso-user@example.com", "idp-subject-1"} {
		if strings.Contains(got, private) {
			t.Errorf("the log holds %q: %s", private, got)
		}
	}
}
