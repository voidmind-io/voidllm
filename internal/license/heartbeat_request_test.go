package license

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TestHeartbeatRequestBytes pins the request on the wire: without Kind and
// ParentInstanceID, as VoidLLM configures it, neither field is sent.
func TestHeartbeatRequestBytes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cfg      HeartbeatConfig
		wantBody string
	}{
		{
			name:     "voidllm",
			cfg:      HeartbeatConfig{InstanceID: "inst", Version: "1.2.3"},
			wantBody: `{"key":"k","instance_id":"inst"}`,
		},
		{
			name: "helper without a parent yet",
			cfg: HeartbeatConfig{InstanceID: "inst", Version: "1.2.3", Kind: "ner-helper",
				ParentInstanceID: func() string { return "" }},
			wantBody: `{"key":"k","instance_id":"inst","kind":"ner-helper"}`,
		},
		{
			name: "helper with a parent",
			cfg: HeartbeatConfig{InstanceID: "inst", Version: "1.2.3", Kind: "ner-helper",
				ParentInstanceID: func() string { return "parent" }},
			wantBody: `{"key":"k","instance_id":"inst","kind":"ner-helper","parent_instance_id":"parent"}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var body, agent string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read body: %v", err)
				}
				body, agent = string(b), r.UserAgent()
				if _, err := io.WriteString(w, `{"status":"active"}`); err != nil {
					t.Errorf("write response: %v", err)
				}
			}))
			defer srv.Close()

			cfg := tt.cfg
			cfg.ServerURL = srv.URL
			if _, err := sendVerifyRequest(context.Background(), "k", cfg); err != nil {
				t.Fatalf("sendVerifyRequest: %v", err)
			}
			if body != tt.wantBody {
				t.Errorf("body = %s, want %s", body, tt.wantBody)
			}
			if agent != "VoidLLM/1.2.3" {
				t.Errorf("User-Agent = %q, want VoidLLM/1.2.3", agent)
			}
		})
	}
}

// TestHeartbeatProductAndBinding covers what a helper program configures: its
// own name in the User-Agent and a refreshed trial key bound elsewhere.
func TestHeartbeatProductAndBinding(t *testing.T) {
	pub, priv := newTestKeypair(t)
	withTestPublicKey(t, pub)
	fresh := signTestJWT(t, priv, LicenseClaims{
		RegisteredClaims: jwt.RegisteredClaims{Issuer: "voidllm.ai", ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
		Trial:            true,
		InstanceID:       "someone-else",
	})
	var agent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent = r.UserAgent()
		if err := json.NewEncoder(w).Encode(verifyResponse{Status: "active", Key: fresh}); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()

	for _, ignore := range []bool{false, true} {
		holder := NewHolder(communityLicense{})
		got := runHeartbeat(context.Background(), holder, "old", HeartbeatConfig{
			ServerURL: srv.URL, Log: discardLogger(), InstanceID: "me",
			Product: "VoidLLM-NER", Version: "1", IgnoreTrialBinding: ignore,
		})
		if (got == fresh) != ignore || (holder.Load().Edition() == EditionEnterprise) != ignore {
			t.Errorf("IgnoreTrialBinding %v: key accepted = %v", ignore, got == fresh)
		}
		if agent != "VoidLLM-NER/1" {
			t.Errorf("User-Agent = %q", agent)
		}
	}
}

func TestInspectKey(t *testing.T) {
	pub, priv := newTestKeypair(t)
	withTestPublicKey(t, pub)
	expired := time.Now().Add(-time.Hour).Truncate(time.Second)
	claims := LicenseClaims{RegisteredClaims: jwt.RegisteredClaims{ID: "lic", Issuer: "voidllm.ai", ExpiresAt: jwt.NewNumericDate(expired)}}

	info, err := InspectKey(signTestJWT(t, priv, claims))
	if err != nil || info.ID != "lic" || !info.ExpiresAt.Equal(expired) {
		t.Errorf("InspectKey = %+v, %v", info, err)
	}
	noExpiry, foreign := claims, claims
	noExpiry.ExpiresAt, foreign.Issuer = nil, "else"
	_, otherPriv := newTestKeypair(t)
	for name, key := range map[string]string{
		"empty":         "",
		"no expiry":     signTestJWT(t, priv, noExpiry),
		"wrong issuer":  signTestJWT(t, priv, foreign),
		"wrong signing": signTestJWT(t, otherPriv, claims),
	} {
		if _, err := InspectKey(key); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
