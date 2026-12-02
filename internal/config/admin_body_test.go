package config_test

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func adminBodyYAML(proxyBody, adminBody string) string {
	y := "server:\n  proxy:\n    port: 8080\n"
	if proxyBody != "" {
		y += "    max_request_body: " + proxyBody + "\n"
	}
	if adminBody != "" {
		y += "  admin:\n    max_request_body: " + adminBody + "\n"
	}
	return y + `database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: aaaaaaaaaaaaaaaa
  usage:
    buffer_size: 100
`
}

// TestAdminMaxRequestBody covers the default, the cap at the proxy limit and
// rejection of invalid values.
func TestAdminMaxRequestBody(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		proxy   string
		admin   string
		want    int
		wantErr string
	}{
		{"default is 8 MiB", "", "", 8 * 1024 * 1024, ""},
		{"default capped at small proxy limit", "5242880", "", 5242880, ""},
		{"explicit value", "", "16777216", 16777216, ""},
		{"equal to proxy limit", "10485760", "10485760", 10485760, ""},
		{"above proxy limit", "10485760", "20971520", 0, "server.admin.max_request_body"},
		{"negative", "", "-1", 0, "server.admin.max_request_body"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", adminBodyYAML(tc.proxy, tc.admin)))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load() error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error: %v", err)
			}
			if got := cfg.Server.Admin.MaxRequestBody; got != tc.want {
				t.Errorf("admin max_request_body = %d, want %d", got, tc.want)
			}
		})
	}
}
