package mcp

import (
	"net"
	"net/url"
	"testing"
)

func TestDNSTimeoutIsATimeout(t *testing.T) {
	t.Parallel()

	err := &url.Error{Op: "Post", URL: "https://up.example/x", Err: &net.OpError{
		Op: "dial", Err: &net.DNSError{Name: "up.example", Err: "i/o timeout", IsTimeout: true},
	}}
	if got := TransportErrCategory(err); got != "timeout" {
		t.Errorf("category = %q, want timeout", got)
	}
	// The health checker reports a timeout for text that contains the word.
	want := "request to https://up.example failed: timeout"
	if got := redactRequestError(err.URL, err).Error(); got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
}
