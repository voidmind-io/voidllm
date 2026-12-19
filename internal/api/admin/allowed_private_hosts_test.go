package admin_test

import (
	"net/netip"
	"testing"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// TestValidateMCPServerURLWithPolicy verifies that registering an MCP server
// on an internal address works only for what the allowlist covers.
func TestValidateMCPServerURLWithPolicy(t *testing.T) {
	policy := mcp.SSRFPolicy{
		AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("192.168.178.55/32"), netip.MustParsePrefix("169.254.0.0/16")},
		AllowedHosts:    []string{"nas.home", ".corp.internal"},
	}
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{"allowed IP", "http://192.168.178.55:8080/mcp", false},
		{"other private IP", "http://192.168.178.56/mcp", true},
		{"allowed name", "http://nas.home/mcp", false},
		{"allowed subdomain", "https://git.corp.internal/mcp", false},
		{"localhost not listed", "http://localhost:8080/mcp", true},
		{"metadata never", "http://169.254.169.254/", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := admin.ValidateMCPServerURLWithPolicy(tc.url, policy)
			if (err != nil) != tc.wantErr {
				t.Errorf("error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
