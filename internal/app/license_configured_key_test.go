package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
)

func TestWarnUnusedConfiguredKey(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	sign := func(id string, trial bool) string {
		claims := licensetest.NewEnterpriseClaims(nil)
		claims.ID, claims.Trial = id, trial
		return licensetest.SignTestJWT(t, priv, claims)
	}
	paid, other, trial := sign("paid", false), sign("other", false), sign("trial", true)

	tests := []struct {
		name               string
		stored, configured string
		want               bool
	}{
		{"two paid keys", paid, other, true},
		{"the same key", paid, paid, false},
		{"nothing configured", paid, "", false},
		{"configured is no key", paid, "not-a-key", false},
		{"configured is a trial", paid, trial, false},
		{"stored is a trial", trial, paid, false},
		{"stored is not usable", "not-a-key", paid, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			warnUnusedConfiguredKey(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)),
				license.Verify(tt.stored, false), tt.stored, tt.configured, "i")
			if got := strings.Contains(logs.String(), "the configured key is not used"); got != tt.want {
				t.Errorf("warned = %v, want %v", got, tt.want)
			}
			for _, key := range []string{paid, other, trial} {
				if strings.Contains(logs.String(), key[strings.LastIndex(key, ".")+1:]) {
					t.Error("a license key was logged")
				}
			}
		})
	}
}
