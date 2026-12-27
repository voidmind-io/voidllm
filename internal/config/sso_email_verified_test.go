package config_test

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestSSOAllowMissingEmailVerified(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		sso  string
		want bool
	}{
		"unset": {"", false},
		"false": {"  sso:\n    allow_missing_email_verified: false\n", false},
		"true":  {"  sso:\n    allow_missing_email_verified: true\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			content := "server:\n  proxy:\n    port: 8080\ndatabase:\n  driver: sqlite\n  dsn: voidllm.db\nsettings:\n  encryption_key: aaaaaaaaaaaaaaaa\n" + c.sso
			cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", content))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.Settings.SSO.AllowMissingEmailVerified; got != c.want {
				t.Errorf("AllowMissingEmailVerified = %v, want %v", got, c.want)
			}
		})
	}
}
