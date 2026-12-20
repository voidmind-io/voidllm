package admin

import (
	"context"
	"net/http"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

// ValidateMCPServerURL exposes validateMCPServerURL for black-box tests.
func ValidateMCPServerURL(rawURL string, allowPrivate bool) error {
	return validateMCPServerURL(context.Background(), noDNSResolver{}, rawURL, mcp.SSRFPolicy{AllowAll: allowPrivate})
}

// ValidateMCPServerURLWithPolicy exposes validateMCPServerURL with a full policy.
func ValidateMCPServerURLWithPolicy(rawURL string, policy mcp.SSRFPolicy) error {
	return validateMCPServerURL(context.Background(), noDNSResolver{}, rawURL, policy)
}

// noDNSResolver fails every lookup, so validation never reaches real DNS.
type noDNSResolver struct{}

// LookupHost always fails.
func (noDNSResolver) LookupHost(context.Context, string) ([]string, error) {
	return nil, context.Canceled
}

// IsPrivateHost exposes isPrivateHost for black-box tests.
var IsPrivateHost = isPrivateHost

// NewSSODiscoveryClientAllowPrivate exposes the SSO discovery client builder
// with the dial guard disabled so tests can reach local servers.
func NewSSODiscoveryClientAllowPrivate() *http.Client {
	return newSSODiscoveryClientWithGuard(mcp.SSRFPolicy{AllowAll: true})
}

// NewSSODiscoveryClient exposes the production SSO discovery client builder.
var NewSSODiscoveryClient = newSSODiscoveryClient

// ValidateBudgetAlertURL exposes validateBudgetAlertURL for black-box tests.
func ValidateBudgetAlertURL(raw string, policy mcp.SSRFPolicy) error {
	return validateBudgetAlertURL(context.Background(), noDNSResolver{}, raw, policy)
}
