package config_test

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestPublicURLConfig covers the optional server.public_url: unset is valid,
// a bare https origin is accepted, everything else is rejected.
func TestPublicURLConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		url     string
		wantErr string
	}{
		{"unset", "", ""},
		{"https origin", "https://llm.example.com", ""},
		{"https with port", "https://llm.example.com:8443", ""},
		{"trailing slash", "https://llm.example.com/", "must not end with a slash"},
		{"http", "http://llm.example.com", "must use https"},
		{"path", "https://llm.example.com/base", "bare origin"},
		{"query", "https://llm.example.com?x=1", "bare origin"},
		{"fragment", "https://llm.example.com#x", "bare origin"},
		{"credentials", "https://user:pw@llm.example.com", "credentials"},
		{"no host", "https://:8443", "must include a host"},
		{"relative", "llm.example.com", "must use https"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := ""
			if tc.url != "" {
				server = "  public_url: \"" + tc.url + "\"\n"
			}
			cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", trustedProxiesYAML(server)))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load error = %v, want it to contain %q", err, tc.wantErr)
				}
				if strings.Contains(err.Error(), "pw@") {
					t.Errorf("error leaks the URL credentials: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Server.PublicURL != tc.url {
				t.Errorf("PublicURL = %q, want %q", cfg.Server.PublicURL, tc.url)
			}
		})
	}
}
