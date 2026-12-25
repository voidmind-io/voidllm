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
	claims := licensetest.NewEnterpriseClaims(nil)
	claims.ID, claims.MaxTeams = "paid", 7
	renewal := licensetest.SignTestJWT(t, priv, claims)

	tests := []struct {
		name               string
		stored, configured string
		want               bool
	}{
		{"two paid licenses", paid, other, true},
		{"a renewal of the same license", renewal, paid, false},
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
				license.Verify(tt.stored, false), tt.configured, "i")
			want := 0
			if tt.want {
				want = 1
			}
			if got := strings.Count(logs.String(), "the configured key is not used"); got != want {
				t.Errorf("warnings = %d, want %d", got, want)
			}
			for _, key := range []string{paid, other, trial} {
				if strings.Contains(logs.String(), key[strings.LastIndex(key, ".")+1:]) {
					t.Error("a license key was logged")
				}
			}
		})
	}
}
