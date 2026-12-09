package config_test

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func trustedProxiesYAML(server string) string {
	return "server:\n  proxy:\n    port: 8080\n" + server + `database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: aaaaaaaaaaaaaaaa
  usage:
    buffer_size: 100
`
}

// TestTrustedProxiesConfig covers defaults, accepted entries and rejection of
// invalid entries and header names.
func TestTrustedProxiesConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		server     string
		wantHeader string
		wantErr    string
	}{
		{"unset keeps default behaviour", "", "", ""},
		{"keywords", "  trusted_proxies: [private, loopback, linklocal]\n", "X-Forwarded-For", ""},
		{"ip and cidr", "  trusted_proxies: [\"10.0.0.1\", \"192.168.0.0/16\", \"fd00::/8\", \"::1\"]\n", "X-Forwarded-For", ""},
		{"custom header", "  trusted_proxies: [private]\n  proxy_header: X-Real-IP\n", "X-Real-IP", ""},
		{"header without proxies is ignored", "  proxy_header: X-Real-IP\n", "X-Real-IP", ""},
		{"invalid cidr", "  trusted_proxies: [\"10.0.0.0/33\"]\n", "", "server.trusted_proxies[0]: invalid CIDR"},
		{"invalid ip", "  trusted_proxies: [\"300.1.1.1\"]\n", "", "server.trusted_proxies[0]"},
		{"ipv6 zone", "  trusted_proxies: [\"fe80::1%eth0\"]\n", "", "server.trusted_proxies[0]"},
		{"ipv6 zone cidr", "  trusted_proxies: [\"fe80::%eth0/64\"]\n", "", "invalid CIDR"},
		{"host name", "  trusted_proxies: [\"proxy.internal\"]\n", "", "server.trusted_proxies[0]"},
		{"unknown keyword", "  trusted_proxies: [internal]\n", "", "private, loopback, linklocal"},
		{"empty entry", "  trusted_proxies: [\"\"]\n", "", "must not be empty"},
		{"blank header", "  trusted_proxies: [private]\n  proxy_header: \"  \"\n", "", "server.proxy_header"},
		{"header with slash", "  trusted_proxies: [private]\n  proxy_header: \"X/Y\"\n", "", "server.proxy_header"},
		{"header with colon", "  trusted_proxies: [private]\n  proxy_header: \"X-Forwarded-For:\"\n", "", "server.proxy_header"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", trustedProxiesYAML(tc.server)))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Load error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Server.ProxyHeader != tc.wantHeader {
				t.Errorf("ProxyHeader = %q, want %q", cfg.Server.ProxyHeader, tc.wantHeader)
			}
		})
	}
}

// TestParseTrustedProxies verifies the keyword and address split.
func TestParseTrustedProxies(t *testing.T) {
	t.Parallel()
	set, err := config.ParseTrustedProxies([]string{"Private", "loopback", "10.1.2.3", "172.16.0.0/12"})
	if err != nil {
		t.Fatalf("ParseTrustedProxies: %v", err)
	}
	if !set.Private || !set.Loopback || set.LinkLocal {
		t.Errorf("keyword flags = %+v", set)
	}
	if len(set.Addresses) != 2 || set.Addresses[0] != "10.1.2.3" || set.Addresses[1] != "172.16.0.0/12" {
		t.Errorf("Addresses = %v", set.Addresses)
	}
}

// TestIsHeaderToken checks the RFC 9110 token rule for proxy_header.
func TestIsHeaderToken(t *testing.T) {
	t.Parallel()
	valid := []string{"X-Forwarded-For", "X-Real-IP", "Forwarded", "CF-Connecting-IP", "a_b.c~d"}
	invalid := []string{"", " ", "X Real", "X-Real:", "X,Y", "X;Y", "X\tY", "X/Y", "Ünï", "X(Y)", "X\"Y\""}
	for _, s := range valid {
		if !config.IsHeaderToken(s) {
			t.Errorf("IsHeaderToken(%q) = false, want true", s)
		}
	}
	for _, s := range invalid {
		if config.IsHeaderToken(s) {
			t.Errorf("IsHeaderToken(%q) = true, want false", s)
		}
	}
}
