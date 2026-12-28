// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package sso_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/sso"
)

const testNonce = "nonce-1"

// newMockIdP starts an OIDC identity provider. The authorization code sent to
// its token endpoint names the entry of tokens whose claims the ID token gets on
// top of the standard ones.
func newMockIdP(t *testing.T, tokens map[string]jwt.MapClaims) *httptest.Server {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	var srv *httptest.Server
	mux := http.NewServeMux()
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(v); err != nil {
			t.Errorf("encode response: %v", err)
		}
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                                srv.URL,
			"authorization_endpoint":                srv.URL + "/auth",
			"token_endpoint":                        srv.URL + "/token",
			"jwks_uri":                              srv.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "k1",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		claims := jwt.MapClaims{
			"iss": srv.URL, "aud": "client-id", "sub": "subject-1", "nonce": testNonce,
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
		}
		for name, value := range tokens[r.PostFormValue("code")] {
			claims[name] = value
		}
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
		tok.Header["kid"] = "k1"
		signed, err := tok.SignedString(key)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{
			"access_token": "at", "token_type": "Bearer", "expires_in": 3600, "id_token": signed,
		})
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestExchange_EmailVerified(t *testing.T) {
	t.Parallel()

	const email = "user@example.com"
	type outcome int
	const (
		accepted outcome = iota
		missing
		unverified
	)
	cases := []struct {
		name      string
		claims    jwt.MapClaims
		off, on   outcome
		wantEmail string
	}{
		{"true", jwt.MapClaims{"email": email, "email_verified": true}, accepted, accepted, email},
		{"absent", jwt.MapClaims{"email": email}, missing, accepted, email},
		{"false", jwt.MapClaims{"email": email, "email_verified": false}, unverified, unverified, ""},
		{"string true", jwt.MapClaims{"email": email, "email_verified": "true"}, unverified, unverified, ""},
		{"string false", jwt.MapClaims{"email": email, "email_verified": "false"}, unverified, unverified, ""},
		{"empty string", jwt.MapClaims{"email": email, "email_verified": ""}, unverified, unverified, ""},
		{"null", jwt.MapClaims{"email": email, "email_verified": nil}, unverified, unverified, ""},
		{"number", jwt.MapClaims{"email": email, "email_verified": 1}, unverified, unverified, ""},
		{"object", jwt.MapClaims{"email": email, "email_verified": map[string]any{}}, unverified, unverified, ""},
		{"no email", jwt.MapClaims{}, accepted, accepted, ""},
	}

	tokens := map[string]jwt.MapClaims{}
	for _, c := range cases {
		tokens[c.name] = c.claims
	}
	idp := newMockIdP(t, tokens)

	for _, allow := range []bool{false, true} {
		provider, err := sso.NewProvider(context.Background(), config.SSOConfig{
			Issuer: idp.URL, ClientID: "client-id", ClientSecret: "secret",
			RedirectURL:               "https://voidllm.example.com/cb",
			AllowMissingEmailVerified: allow,
		})
		if err != nil {
			t.Fatalf("NewProvider: %v", err)
		}
		for _, c := range cases {
			want, setting := c.off, "off"
			if allow {
				want, setting = c.on, "on"
			}
			t.Run(c.name+" setting "+setting, func(t *testing.T) {
				t.Parallel()
				got, err := provider.Exchange(context.Background(), c.name, testNonce)
				if want == accepted {
					if err != nil {
						t.Fatalf("Exchange: %v", err)
					}
					if got.Email != c.wantEmail || got.Subject != "subject-1" {
						t.Errorf("claims = %+v, want email %q and subject-1", got, c.wantEmail)
					}
					return
				}
				if err == nil {
					t.Fatal("Exchange accepted the token")
				}
				if got != nil {
					t.Errorf("claims = %+v, want nil", got)
				}
				if errors.Is(err, sso.ErrEmailVerifiedMissing) != (want == missing) {
					t.Errorf("error = %v", err)
				}
				if want == unverified && err.Error() != "sso: email not verified by identity provider" {
					t.Errorf("error = %q, want the unverified email refusal", err)
				}
				if want == missing && !strings.Contains(err.Error(), "settings.sso.allow_missing_email_verified") {
					t.Errorf("error %q does not name the setting", err)
				}
				for _, private := range []string{email, "subject-1", "eyJ"} {
					if strings.Contains(err.Error(), private) {
						t.Errorf("error %q holds %q", err, private)
					}
				}
			})
		}
	}
}
