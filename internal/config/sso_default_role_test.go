package config_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestSSODefaultRole checks that the retired team_admin value still loads, is
// mapped to member and is reported by a startup warning, while unknown values
// are rejected once SSO is enabled.
func TestSSODefaultRole(t *testing.T) {
	// Not parallel: the test swaps the default slog logger to capture the warning.
	tests := []struct {
		name     string
		sso      string
		wantRole string
		wantWarn bool
		wantErr  bool
	}{
		{"unset defaults to member", "  sso:\n    enabled: false\n", "member", false, false},
		{"member", "  sso:\n    enabled: true\n    issuer: https://idp.example.com\n    client_id: id\n    client_secret: secret\n    redirect_url: https://app.example.com/cb\n    default_role: member\n", "member", false, false},
		{"team_admin maps to member with a warning", "  sso:\n    enabled: true\n    issuer: https://idp.example.com\n    client_id: id\n    client_secret: secret\n    redirect_url: https://app.example.com/cb\n    default_role: team_admin\n", "member", true, false},
		{"team_admin with sso disabled still maps", "  sso:\n    enabled: false\n    default_role: team_admin\n", "member", true, false},
		{"org_admin is rejected in YAML", "  sso:\n    enabled: true\n    issuer: https://idp.example.com\n    client_id: id\n    client_secret: secret\n    redirect_url: https://app.example.com/cb\n    default_role: org_admin\n", "", false, true},
		{"unknown role is rejected", "  sso:\n    enabled: true\n    issuer: https://idp.example.com\n    client_id: id\n    client_secret: secret\n    redirect_url: https://app.example.com/cb\n    default_role: owner\n", "", false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			content := "server:\n  proxy:\n    port: 8080\ndatabase:\n  driver: sqlite\n  dsn: voidllm.db\nsettings:\n  encryption_key: aaaaaaaaaaaaaaaa\n" + tc.sso
			cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", content))
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "settings.sso.default_role must be 'member'; legacy 'team_admin' is mapped to member; set org_admin per org via the SSO API") {
					t.Fatalf("Load error = %v, want the sso.default_role message", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Settings.SSO.DefaultRole != tc.wantRole {
				t.Errorf("DefaultRole = %q, want %q", cfg.Settings.SSO.DefaultRole, tc.wantRole)
			}
			if warned := strings.Contains(logs.String(), "no longer an organization role"); warned != tc.wantWarn {
				t.Errorf("warning logged = %v, want %v; logs: %s", warned, tc.wantWarn, logs.String())
			}
		})
	}
}
