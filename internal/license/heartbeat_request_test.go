// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
		got, _ := runHeartbeat(context.Background(), holder, "old", HeartbeatConfig{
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

// TestHeartbeatKeepsEndedTrialEnded covers VoidLLM: after a restart the
// license is community, the key is still presented and the server answers with
// a key of the same trial. It must not come back.
func TestHeartbeatKeepsEndedTrialEnded(t *testing.T) {
	pub, priv := newTestKeypair(t)
	withTestPublicKey(t, pub)
	sign := func(id string, trial bool) string {
		return signTestJWT(t, priv, LicenseClaims{
			RegisteredClaims: jwt.RegisteredClaims{ID: id, Issuer: "voidllm.ai", ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
			Trial:            trial,
		})
	}
	db := &fakeSettings{m: map[string]string{endedTrialsSetting: `["ended"]`}}
	for name, tc := range map[string]struct {
		fresh    string
		accepted bool
	}{
		"same trial":          {sign("ended", true), false},
		"another trial":       {sign("other", true), true},
		"converted to a plan": {sign("ended", false), true},
	} {
		db.m["heartbeat_last_sent"] = ""
		delete(db.m, "license_jwt")
		srv := mockVerifyServer(t, verifyResponse{Status: "active", Key: tc.fresh})
		holder := newCommunityHolder()
		got, _ := runHeartbeat(context.Background(), holder, "old", HeartbeatConfig{ServerURL: srv.URL, Log: discardLogger(), DB: db})
		accepted := holder.Load().Edition() == EditionEnterprise
		if accepted != tc.accepted || (got == tc.fresh) != tc.accepted || (db.m["license_jwt"] != "") != tc.accepted {
			t.Errorf("%s: accepted = %v, want %v", name, accepted, tc.accepted)
		}
	}
}

// TestHeartbeatErrorLogging pins what is logged when the server refuses: the
// status and a fixed reason, never the server's text.
func TestHeartbeatErrorLogging(t *testing.T) {
	t.Parallel()
	for code, reason := range map[int]string{200: "server_reported_error", 400: "key_rejected", 404: "license_unknown", 429: "rate_limited", 502: "server_error", 418: "unexpected_status"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			if _, err := io.WriteString(w, `{"status":"error","message":"free text of the server"}`); err != nil {
				t.Error(err)
			}
		}))
		var logs bytes.Buffer
		runHeartbeat(context.Background(), newCommunityHolder(), "k", HeartbeatConfig{ServerURL: srv.URL, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
		srv.Close()
		line := logs.String()
		if strings.Contains(line, "free text") || !strings.Contains(line, `"reason":"`+reason+`"`) || !strings.Contains(line, `"http_status":`+strconv.Itoa(code)) {
			t.Errorf("%d: log = %s", code, line)
		}
	}
}
