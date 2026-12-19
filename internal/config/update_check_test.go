package config_test

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestUpdateCheckConfig covers the default, the YAML values, and the
// VOIDLLM_SETTINGS_UPDATE_CHECK fallback, which only applies when the YAML
// leaves the key unset and rejects values that are not booleans.
func TestUpdateCheckConfig(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		env     string
		want    bool
		wantErr string
	}{
		{"unset defaults to true", "", "", true, ""},
		{"yaml true", "  update_check: true\n", "", true, ""},
		{"yaml false", "  update_check: false\n", "", false, ""},
		{"env false", "", "false", false, ""},
		{"env 0", "", "0", false, ""},
		{"env true", "", "true", true, ""},
		{"yaml wins over env", "  update_check: true\n", "false", true, ""},
		{"yaml false wins over env", "  update_check: false\n", "true", false, ""},
		{"invalid env", "", "maybe", false, "VOIDLLM_SETTINGS_UPDATE_CHECK"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VOIDLLM_SETTINGS_UPDATE_CHECK", tc.env)
			content := "server:\n  proxy:\n    port: 8080\ndatabase:\n  driver: sqlite\n  dsn: voidllm.db\nsettings:\n  encryption_key: aaaaaaaaaaaaaaaa\n" + tc.yaml
			cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", content))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if got := cfg.Settings.UpdateCheckEnabled(); got != tc.want {
				t.Errorf("UpdateCheckEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}
