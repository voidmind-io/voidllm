package admin

import (
	"context"
	"net/http"
)

// ValidateMCPServerURL exposes validateMCPServerURL for black-box tests.
func ValidateMCPServerURL(rawURL string, allowPrivate bool) error {
	return validateMCPServerURL(context.Background(), noDNSResolver{}, rawURL, allowPrivate)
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
	return newSSODiscoveryClientWithGuard(true)
}

// NewSSODiscoveryClient exposes the production SSO discovery client builder.
var NewSSODiscoveryClient = newSSODiscoveryClient
