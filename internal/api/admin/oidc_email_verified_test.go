package admin_test

import (
	"context"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// A refused sign-in must leave no trace: no user and no session.
func TestOIDCCallback_MissingEmailVerifiedCreatesNothing(t *testing.T) {
	t.Parallel()

	database, keyCache, callback := newSSOApp(t, "TestOIDC_MissingEmailVerified",
		func(claims jwt.MapClaims) { delete(claims, "email_verified") })

	resp := callback()
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()

	if loc := resp.Header.Get("Location"); loc != "/login?error=exchange_failed" {
		t.Errorf("redirect = %q, want /login?error=exchange_failed", loc)
	}
	for _, ck := range resp.Cookies() {
		if ck.Name == "voidllm_oidc_token" {
			t.Error("a session cookie was set")
		}
	}
	for _, table := range []string{"users", "api_keys"} {
		var n int
		if err := database.SQL().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s has %d rows, want 0", table, n)
		}
	}
	if n := keyCache.Len(); n != 0 {
		t.Errorf("key cache holds %d entries, want 0", n)
	}
}
