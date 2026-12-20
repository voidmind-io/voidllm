package mcp_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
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

// errFakeDNS is returned by fakeResolver for unknown names.
var errFakeDNS = errors.New("fake dns failure")

// fakeResolver resolves names from a fixed table and fails for the rest.
type fakeResolver map[string][]string

// LookupNetIP implements the resolver interface of the SSRF transport.
func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	ips, ok := f[host]
	if !ok {
		return nil, errFakeDNS
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, s := range ips {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, nil
}

// TestSSRFSafeTransportProxy exercises the proxy-aware paths of the SSRF
// transport with an injected proxy selection function and resolver: hosts in
// NO_PROXY go straight out, everything else goes through a local forward
// proxy, and the target check runs before the proxy is contacted.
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
	resolver := fakeResolver{
		"api.example.com":   {"203.0.113.9"},
		"evil.example.com":  {"203.0.113.9", "10.1.2.3"},
		"meta.example.com":  {"169.254.169.254"},
		"nas.home":          {"192.168.1.5"},
		"nat64.example.com": {"64:ff9b::a9fe:a9fe"},
		"svc.corp.example":  {"10.9.9.9"},
		"localhost":         {"127.0.0.1"},
	}
	prefix := func(s string) []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix(s)} }

	tests := []struct {
		name       string
		policy     mcp.SSRFPolicy
		target     string
		wantErr    error
		wantAnyErr bool
		wantBody   string
		wantProxy  int64
		wantOrigin int64
	}{
		{name: "external IP goes through proxy", target: "http://203.0.113.10:8080/", wantBody: "via-proxy", wantProxy: 1},
		{name: "public name goes through proxy", target: "http://api.example.com/", wantBody: "via-proxy", wantProxy: 1},
		{name: "private literal rejected before proxy", target: "http://10.0.0.5/", wantErr: mcp.ErrDialInternalBlocked},
		{name: "loopback literal rejected before proxy", target: "http://127.0.0.1:9/", wantErr: mcp.ErrDialInternalBlocked},
		{name: "metadata literal rejected before proxy", target: "http://169.254.169.254/", wantErr: mcp.ErrDialMetadataBlocked},
		{name: "localhost name rejected before proxy", target: "http://localhost:9/", wantErr: mcp.ErrDialInternalBlocked},
		{name: "one internal address among many rejects", target: "http://evil.example.com/", wantErr: mcp.ErrDialInternalBlocked},
		{name: "metadata via name rejected", target: "http://meta.example.com/", wantErr: mcp.ErrDialMetadataBlocked},
		{name: "resolver error rejects", target: "http://unknown.example.com/", wantAnyErr: true},
		{name: "allowAll permits private via proxy", policy: mcp.SSRFPolicy{AllowAll: true}, target: "http://10.0.0.5/", wantBody: "via-proxy", wantProxy: 1},
		{name: "allowAll permits direct host", policy: mcp.SSRFPolicy{AllowAll: true}, target: origin.URL, wantBody: "direct", wantOrigin: 1},
		{name: "direct host keeps dial guard", target: origin.URL, wantErr: mcp.ErrDialInternalBlocked},

		{name: "allowlist IP via proxy", policy: mcp.SSRFPolicy{AllowedPrefixes: prefix("10.0.0.5/32")}, target: "http://10.0.0.5/", wantBody: "via-proxy", wantProxy: 1},
		{name: "allowlist IP does not cover neighbor", policy: mcp.SSRFPolicy{AllowedPrefixes: prefix("10.0.0.5/32")}, target: "http://10.0.0.6/", wantErr: mcp.ErrDialInternalBlocked},
		{name: "allowlist CIDR via proxy", policy: mcp.SSRFPolicy{AllowedPrefixes: prefix("10.0.0.0/8")}, target: "http://10.20.30.40/", wantBody: "via-proxy", wantProxy: 1},
		{name: "allowlist CIDR covers resolved name", policy: mcp.SSRFPolicy{AllowedPrefixes: prefix("10.0.0.0/8")}, target: "http://svc.corp.example/", wantBody: "via-proxy", wantProxy: 1},
		{name: "allowlisted name resolving to metadata rejected", policy: mcp.SSRFPolicy{AllowedHosts: []string{"meta.example.com"}}, target: "http://meta.example.com/", wantErr: mcp.ErrDialMetadataBlocked},
		{name: "allowlisted name with resolver failure rejected", policy: mcp.SSRFPolicy{AllowedHosts: []string{"unknown.example.com"}}, target: "http://unknown.example.com/", wantAnyErr: true},
		{name: "allowlisted name resolving to NAT64 metadata rejected", policy: mcp.SSRFPolicy{AllowedHosts: []string{"nat64.example.com"}}, target: "http://nat64.example.com/", wantErr: mcp.ErrDialMetadataBlocked},
		{name: "NAT64 metadata literal rejected", policy: mcp.SSRFPolicy{AllowedPrefixes: prefix("64:ff9b::/96")}, target: "http://[64:ff9b::a9fe:a9fe]/", wantErr: mcp.ErrDialMetadataBlocked},
		{name: "allowlist host name via proxy", policy: mcp.SSRFPolicy{AllowedHosts: []string{"nas.home"}}, target: "http://nas.home/", wantBody: "via-proxy", wantProxy: 1},
		{name: "allowlist .domain matches subdomain", policy: mcp.SSRFPolicy{AllowedHosts: []string{".corp.example"}}, target: "http://svc.corp.example/", wantBody: "via-proxy", wantProxy: 1},
		{name: "allowlist .domain does not match apex", policy: mcp.SSRFPolicy{AllowedHosts: []string{".corp.example"}}, target: "http://corp.example/", wantAnyErr: true},
		{name: "allowlist .domain does not match lookalike", policy: mcp.SSRFPolicy{AllowedHosts: []string{".corp.example"}}, target: "http://evilcorp.example/", wantAnyErr: true},
		{name: "allowlisted prefix never allows metadata", policy: mcp.SSRFPolicy{AllowedPrefixes: prefix("169.254.0.0/16")}, target: "http://169.254.169.254/", wantErr: mcp.ErrDialMetadataBlocked},
		{name: "allowlisted prefix never allows metadata via name", policy: mcp.SSRFPolicy{AllowedPrefixes: prefix("169.254.0.0/16")}, target: "http://meta.example.com/", wantErr: mcp.ErrDialMetadataBlocked},
		{name: "allowlisted prefix permits direct host", policy: mcp.SSRFPolicy{AllowedPrefixes: prefix("127.0.0.0/8")}, target: origin.URL, wantBody: "direct", wantOrigin: 1},
		{name: "allowlisted name permits direct host", policy: mcp.SSRFPolicy{AllowedHosts: []string{"localhost"}}, target: "http://localhost:" + originURL.Port() + "/", wantBody: "direct", wantOrigin: 1},
		{name: "other direct host still guarded", policy: mcp.SSRFPolicy{AllowedHosts: []string{"nas.home"}}, target: origin.URL, wantErr: mcp.ErrDialInternalBlocked},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			proxyHits.Store(0)
			originHits.Store(0)
			fn := proxyFn
			if tc.target == "http://localhost:"+originURL.Port()+"/" {
				fn = func(*http.Request) (*url.URL, error) { return nil, nil }
			}
			tc.policy.ProxyGuarded = true
			client := &http.Client{Transport: mcp.NewSSRFSafeTransportWithProxy(tc.policy, fn, resolver)}
			resp, err := client.Get(tc.target)
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
			case tc.wantAnyErr:
				if err == nil {
					_ = resp.Body.Close()
					t.Fatalf("request succeeded, want an error")
				}
			default:
				if err != nil {
					t.Fatalf("Get: %v", err)
				}
				defer func() { _ = resp.Body.Close() }()
				body, readErr := io.ReadAll(resp.Body)
				if readErr != nil {
					t.Fatalf("read body: %v", readErr)
				}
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

// TestSSRFSafeTransportProxyAddressNotExemptForDirect is the NO_PROXY
// intersection: the proxy address was used for a proxied request, and a later
// direct request to that very host:port must still hit the dial guard.
func TestSSRFSafeTransportProxyAddressNotExemptForDirect(t *testing.T) {
	proxySrv, proxyHits := countingServer(t, "via-proxy")
	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	proxyFn := func(req *http.Request) (*url.URL, error) {
		if req.URL.Host == proxyURL.Host {
			return nil, nil
		}
		return proxyURL, nil
	}
	client := &http.Client{Transport: mcp.NewSSRFSafeTransportWithProxy(mcp.SSRFPolicy{ProxyGuarded: true}, proxyFn, fakeResolver{})}

	resp, err := client.Get("http://203.0.113.10/")
	if err != nil {
		t.Fatalf("proxied request: %v", err)
	}
	_ = resp.Body.Close()
	if proxyHits.Load() != 1 {
		t.Fatalf("proxy hits after proxied request = %d, want 1", proxyHits.Load())
	}

	if resp, err := client.Get(proxySrv.URL); !errors.Is(err, mcp.ErrDialInternalBlocked) {
		if err == nil {
			_ = resp.Body.Close()
		}
		t.Fatalf("direct request to proxy address: error = %v, want ErrDialInternalBlocked", err)
	}
	if proxyHits.Load() != 1 {
		t.Errorf("proxy was reached by the direct request: hits = %d, want 1", proxyHits.Load())
	}
}

// TestSSRFSafeTransportConcurrentProxyAndDirect runs proxied and direct
// requests to the proxy address in parallel; the direct ones must all fail.
func TestSSRFSafeTransportConcurrentProxyAndDirect(t *testing.T) {
	proxySrv, proxyHits := countingServer(t, "via-proxy")
	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	proxyFn := func(req *http.Request) (*url.URL, error) {
		if req.URL.Host == proxyURL.Host {
			return nil, nil
		}
		return proxyURL, nil
	}
	client := &http.Client{Transport: mcp.NewSSRFSafeTransportWithProxy(mcp.SSRFPolicy{ProxyGuarded: true}, proxyFn, fakeResolver{})}

	const n = 20
	var blocked atomic.Int64
	done := make(chan struct{}, 2*n)
	for i := 0; i < n; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			if resp, err := client.Get("http://203.0.113.10/"); err == nil {
				_ = resp.Body.Close()
			}
		}()
		go func() {
			defer func() { done <- struct{}{} }()
			resp, err := client.Get(proxySrv.URL)
			if errors.Is(err, mcp.ErrDialInternalBlocked) {
				blocked.Add(1)
				return
			}
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
	}
	for i := 0; i < 2*n; i++ {
		<-done
	}
	if blocked.Load() != n {
		t.Errorf("blocked direct requests = %d, want %d", blocked.Load(), n)
	}
	if proxyHits.Load() != n {
		t.Errorf("proxy hits = %d, want %d (only the proxied requests)", proxyHits.Load(), n)
	}
}

// TestProxyDialAddr covers the proxy address the transport allows: IDNA ASCII
// host and net/http's default ports per scheme, with socks5h like socks5.
func TestProxyDialAddr(t *testing.T) {
	tests := []struct {
		proxy string
		want  string
	}{
		{"http://proxy.corp.example:3128", "proxy.corp.example:3128"},
		{"http://proxy.corp.example", "proxy.corp.example:80"},
		{"https://proxy.corp.example", "proxy.corp.example:443"},
		{"socks5://proxy.corp.example", "proxy.corp.example:1080"},
		{"socks5h://proxy.corp.example", "proxy.corp.example:1080"},
		{"socks5h://proxy.corp.example:9050", "proxy.corp.example:9050"},
		{"http://b\u00fccher.example:3128", "xn--bcher-kva.example:3128"},
		{"http://Proxy.Corp.Example:3128", "proxy.corp.example:3128"},
		{"http://[::1]:3128", "[::1]:3128"},
	}
	for _, tc := range tests {
		t.Run(tc.proxy, func(t *testing.T) {
			u, err := url.Parse(tc.proxy)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := mcp.ProxyDialAddr(u); got != tc.want {
				t.Errorf("ProxyDialAddr = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSSRFSafeTransportIgnoresProxyByDefault verifies that without
// ProxyGuarded the proxy selection is never consulted: the request goes out
// directly and meets the dial-time guard, the proxy sees nothing.
func TestSSRFSafeTransportIgnoresProxyByDefault(t *testing.T) {
	proxySrv, proxyHits := countingServer(t, "via-proxy")
	proxyURL, err := url.Parse(proxySrv.URL)
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	origin, originHits := countingServer(t, "direct")
	proxyFn := func(*http.Request) (*url.URL, error) { return proxyURL, nil }

	tests := []struct {
		name       string
		policy     mcp.SSRFPolicy
		wantErr    error
		wantOrigin int64
	}{
		{"zero policy hits the dial guard", mcp.SSRFPolicy{}, mcp.ErrDialInternalBlocked, 0},
		{"allowAll connects directly", mcp.SSRFPolicy{AllowAll: true}, nil, 1},
		{"allowlisted prefix connects directly", mcp.SSRFPolicy{AllowedPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}, nil, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			proxyHits.Store(0)
			originHits.Store(0)
			client := &http.Client{Transport: mcp.NewSSRFSafeTransportWithProxy(tc.policy, proxyFn, fakeResolver{})}
			resp, err := client.Get(origin.URL)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatalf("Get: %v", err)
				}
				_ = resp.Body.Close()
			}
			if proxyHits.Load() != 0 {
				t.Errorf("proxy was used: hits = %d", proxyHits.Load())
			}
			if originHits.Load() != tc.wantOrigin {
				t.Errorf("origin hits = %d, want %d", originHits.Load(), tc.wantOrigin)
			}
		})
	}
}

// TestSSRFSafeTransportDirectAllowedNameStillBlocksMetadata covers a name the
// policy allows on the direct path (as when it is in NO_PROXY): connecting to
// the metadata address, as a rebinding answer would, is refused at dial time.
// The metadata literal stands in for a name that resolves to it.
func TestSSRFSafeTransportDirectAllowedNameStillBlocksMetadata(t *testing.T) {
	client := &http.Client{Transport: mcp.NewSSRFSafeTransportWithProxy(
		mcp.SSRFPolicy{ProxyGuarded: true, AllowedHosts: []string{"169.254.169.254"}},
		func(*http.Request) (*url.URL, error) { return nil, nil }, fakeResolver{})}
	resp, err := client.Get("http://169.254.169.254/")
	if err == nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, mcp.ErrDialMetadataBlocked) {
		t.Fatalf("error = %v, want ErrDialMetadataBlocked", err)
	}
}
