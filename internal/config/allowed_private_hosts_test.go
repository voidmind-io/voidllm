package config_test

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestParseAllowedPrivateHosts covers the accepted entry forms and the
// rejected ones, in particular anything that would allow the metadata address.
func TestParseAllowedPrivateHosts(t *testing.T) {
	tests := []struct {
		name         string
		entries      []string
		wantPrefixes []string
		wantHosts    []string
		wantErr      string
	}{
		{"empty list", nil, nil, nil, ""},
		{"ip", []string{"192.168.178.55"}, []string{"192.168.178.55/32"}, nil, ""},
		{"ipv6", []string{"fd00::1"}, []string{"fd00::1/128"}, nil, ""},
		{"cidr is masked", []string{"10.1.2.3/8"}, []string{"10.0.0.0/8"}, nil, ""},
		{"host name lower-cased", []string{"NAS.Home"}, nil, []string{"nas.home"}, ""},
		{"domain suffix", []string{".corp.internal"}, nil, []string{".corp.internal"}, ""},
		{"mixed", []string{"192.168.1.0/24", "mcp.local", ".corp.internal"}, []string{"192.168.1.0/24"}, []string{"mcp.local", ".corp.internal"}, ""},
		{"mapped cidr converted", []string{"::ffff:10.20.0.0/112"}, []string{"10.20.0.0/16"}, nil, ""},
		{"mapped host cidr", []string{"::ffff:192.168.1.5/128"}, []string{"192.168.1.5/32"}, nil, ""},
		{"mapped cidr wider than ipv4", []string{"::ffff:0.0.0.0/80"}, nil, nil, "wider than IPv4"},
		{"mapped cidr covering metadata", []string{"::ffff:169.254.0.0/112"}, nil, nil, "metadata"},
		{"metadata ip", []string{"169.254.169.254"}, nil, nil, "metadata"},
		{"metadata mapped", []string{"::ffff:169.254.169.254"}, nil, nil, "metadata"},
		{"cidr covering metadata", []string{"169.254.0.0/16"}, nil, nil, "metadata"},
		{"everything", []string{"0.0.0.0/0"}, nil, nil, "metadata"},
		{"empty entry", []string{" "}, nil, nil, "must not be empty"},
		{"bad cidr", []string{"10.0.0.0/33"}, nil, nil, "valid CIDR"},
		{"wildcard", []string{"*"}, nil, nil, "valid IP"},
		{"url", []string{"http://nas.home"}, nil, nil, "valid CIDR"},
		{"host with port", []string{"nas.home:8080"}, nil, nil, "valid IP"},
		{"double dot", []string{"a..b"}, nil, nil, "valid IP"},
		{"lone dot", []string{"."}, nil, nil, "valid IP"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prefixes, hosts, err := config.ParseAllowedPrivateHosts(tc.entries)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseAllowedPrivateHosts: %v", err)
			}
			var gotPrefixes []string
			for _, p := range prefixes {
				gotPrefixes = append(gotPrefixes, p.String())
			}
			if strings.Join(gotPrefixes, ",") != strings.Join(tc.wantPrefixes, ",") {
				t.Errorf("prefixes = %v, want %v", gotPrefixes, tc.wantPrefixes)
			}
			if strings.Join(hosts, ",") != strings.Join(tc.wantHosts, ",") {
				t.Errorf("hosts = %v, want %v", hosts, tc.wantHosts)
			}
		})
	}
}

// TestAllowedPrivateHostsValidatedOnLoad verifies that an invalid entry in the
// YAML makes Load fail.
func TestAllowedPrivateHostsValidatedOnLoad(t *testing.T) {
	base := "server:\n  proxy:\n    port: 8080\ndatabase:\n  driver: sqlite\n  dsn: voidllm.db\nsettings:\n  encryption_key: aaaaaaaaaaaaaaaa\n  network:\n    allowed_private_hosts:\n"
	if _, _, err := config.Load(writeTemp(t, "ok.yaml", base+"      - 192.168.178.55\n      - .corp.internal\n")); err != nil {
		t.Fatalf("valid list rejected: %v", err)
	}
	_, _, err := config.Load(writeTemp(t, "bad.yaml", base+"      - 169.254.169.254\n"))
	if err == nil || !strings.Contains(err.Error(), "metadata") {
		t.Fatalf("Load error = %v, want metadata rejection", err)
	}
}
