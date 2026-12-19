package mcp_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

// countingServer returns a test server that answers every request with body
// and counts the requests it receives.
func countingServer(t *testing.T, body string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// TestSSRFSafeTransportProxy exercises the proxy-aware paths of the SSRF
// transport with an injected proxy selection function: targets in direct
// (NO_PROXY style) go straight out, everything else goes through a local
// forward proxy, and the target guard runs before the proxy is contacted.
func TestSSRFSafeTransportProxy(t *testing.T) {
	proxySrv, proxyHits := countingServer(t, "via-proxy")
	origin, originHits := countingServer(t, "direct")
	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	originURL, err := url.Parse(origin.URL)
	if err != nil {
		t.Fatalf("parse origin url: %v", err)
	}

	// Everything except the local origin is proxied, like NO_PROXY=<origin>.
	proxyFn := func(req *http.Request) (*url.URL, error) {
		if req.URL.Host == originURL.Host {
			return nil, nil
		}
		return proxyURL, nil
	}

	tests := []struct {
		name         string
		allowPrivate bool
		target       string
		wantErr      error
		wantBody     string
		wantProxy    int64
		wantOrigin   int64
	}{
		{"external host goes through proxy", false, "http://203.0.113.10:8080/", nil, "via-proxy", 1, 0},
		{"external host goes through proxy on public port", false, "http://198.51.100.7/", nil, "via-proxy", 1, 0},
		{"private literal rejected before proxy", false, "http://10.0.0.5/", mcp.ErrDialInternalBlocked, "", 0, 0},
		{"loopback literal rejected before proxy", false, "http://127.0.0.1:9/", mcp.ErrDialInternalBlocked, "", 0, 0},
		{"metadata literal rejected before proxy", false, "http://169.254.169.254/", mcp.ErrDialMetadataBlocked, "", 0, 0},
		{"localhost name rejected before proxy", false, "http://localhost:9/", mcp.ErrDialInternalBlocked, "", 0, 0},
		{"allowPrivate permits private target via proxy", true, "http://10.0.0.5/", nil, "via-proxy", 1, 0},
		{"allowPrivate permits direct host", true, origin.URL, nil, "direct", 0, 1},
		{"direct host keeps dial guard", false, origin.URL, mcp.ErrDialInternalBlocked, "", 0, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			proxyHits.Store(0)
			originHits.Store(0)
			client := &http.Client{Transport: mcp.NewSSRFSafeTransportWithProxy(tc.allowPrivate, proxyFn)}
			resp, err := client.Get(tc.target)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatalf("Get: %v", err)
				}
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				if !strings.Contains(string(body), tc.wantBody) {
					t.Errorf("body = %q, want %q", body, tc.wantBody)
				}
			}
			if got := proxyHits.Load(); got != tc.wantProxy {
				t.Errorf("proxy hits = %d, want %d", got, tc.wantProxy)
			}
			if got := originHits.Load(); got != tc.wantOrigin {
				t.Errorf("origin hits = %d, want %d", got, tc.wantOrigin)
			}
		})
	}
}

// TestSSRFSafeTransportProxyExemptionIsScoped verifies that only the proxy
// address chosen for a request is exempt from the dial guard: the same
// loopback address stays blocked for a transport whose proxy function never
// selected it.
func TestSSRFSafeTransportProxyExemptionIsScoped(t *testing.T) {
	srv, hits := countingServer(t, "x")
	client := &http.Client{Transport: mcp.NewSSRFSafeTransportWithProxy(false, func(*http.Request) (*url.URL, error) {
		return nil, nil
	})}
	_, err := client.Get(srv.URL)
	if !errors.Is(err, mcp.ErrDialInternalBlocked) {
		t.Fatalf("error = %v, want ErrDialInternalBlocked", err)
	}
	if hits.Load() != 0 {
		t.Errorf("server was contacted despite the dial guard")
	}
}
