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

// TestValidateBudgetAlertURLWithAllowlist verifies alert destination
// validation honors the allowlist, and that http still needs AllowAll.
func TestValidateBudgetAlertURLWithAllowlist(t *testing.T) {
	policy := mcp.SSRFPolicy{
		AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("192.168.178.55/32")},
		AllowedHosts:    []string{".corp.internal"},
	}
	tests := []struct {
		name    string
		url     string
		policy  mcp.SSRFPolicy
		wantErr bool
	}{
		{"allowed IP over https", "https://192.168.178.55/hook", policy, false},
		{"allowed subdomain over https", "https://chat.corp.internal/hook", policy, false},
		{"other private IP", "https://192.168.178.56/hook", policy, true},
		{"empty allowlist", "https://192.168.178.55/hook", mcp.SSRFPolicy{}, true},
		{"allowed IP over http still refused", "http://192.168.178.55/hook", policy, true},
		{"metadata never", "https://169.254.169.254/hook", mcp.SSRFPolicy{AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16")}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := admin.ValidateBudgetAlertURL(tc.url, tc.policy)
			if (err != nil) != tc.wantErr {
				t.Errorf("error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
