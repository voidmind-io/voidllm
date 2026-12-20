package mcp

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/idna"
)

// SSRFPolicy describes which internal destinations an SSRF-safe transport may
// reach. The zero value allows none: loopback, private, link-local and the
// other blocked ranges are refused.
//
// The cloud metadata address is never reachable, with one exception: AllowAll
// disables every check, as the settings that set it always did.
type SSRFPolicy struct {
	// AllowAll disables all checks (settings.mcp.allow_private_urls and
	// settings.budget_alerts.allow_private_destinations).
	AllowAll bool
	// AllowedPrefixes lists addresses and CIDR ranges that may be reached even
	// though they are internal.
	AllowedPrefixes []netip.Prefix
	// ProxyGuarded routes requests through the outbound proxy
	// (HTTPS_PROXY, HTTP_PROXY, NO_PROXY) when set. Off by default: a proxy
	// resolves the target itself, so the address actually connected to cannot be
	// verified, and these destinations connect directly with the dial-time
	// guard instead (settings.network.proxy_guarded_destinations).
	ProxyGuarded bool
	// AllowedHosts lists host names that may be reached even though they
	// resolve to internal addresses. An entry is an exact name or, with a
	// leading dot, any subdomain of that name. Names are lower case.
	AllowedHosts []string
}

// AllowsHost reports whether host, as returned by url.URL.Hostname, is allowed
// by the policy without further address checks: AllowAll, an IP literal inside
// AllowedPrefixes (never the metadata address), or a name on AllowedHosts.
func (p SSRFPolicy) AllowsHost(host string) bool {
	if p.AllowAll {
		return true
	}
	if addr, err := netip.ParseAddr(zoneFree(host)); err == nil {
		return p.allowsAddr(addr)
	}
	return p.allowsName(host)
}

// allowsAddr reports whether addr lies inside an allowed prefix. The cloud
// metadata address is never allowed.
func (p SSRFPolicy) allowsAddr(addr netip.Addr) bool {
	addr = addr.WithZone("").Unmap()
	if addr == cloudMetadataAddr {
		return false
	}
	for _, prefix := range p.AllowedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// allowsName reports whether the host name matches an AllowedHosts entry.
func (p SSRFPolicy) allowsName(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" {
		return false
	}
	for _, entry := range p.AllowedHosts {
		if strings.HasPrefix(entry, ".") {
			if strings.HasSuffix(host, entry) {
				return true
			}
			continue
		}
		if host == entry {
			return true
		}
	}
	return false
}

// zoneFree strips an IPv6 zone from host.
func zoneFree(host string) string {
	addr, _, _ := strings.Cut(host, "%")
	return addr
}

// checkAddr applies the policy to one resolved address, refusing the metadata
// address always and other internal addresses unless allowed.
func (p SSRFPolicy) checkAddr(addr netip.Addr) error {
	if p.allowsAddr(addr) {
		return nil
	}
	return checkDialAddress(addr.String())
}

// dialControl returns the dialer Control that enforces the policy on every
// resolved address a direct connection is about to use.
func (p SSRFPolicy) dialControl() func(string, string, syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			host = address
		}
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return ErrDialInternalBlocked
		}
		return p.checkAddr(addr)
	}
}

// metadataOnlyControl is the dialer Control for hosts the policy allows by
// name: every address except the metadata service is permitted.
func metadataOnlyControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		host = address
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return ErrDialInternalBlocked
	}
	if addr.WithZone("").Unmap() == cloudMetadataAddr {
		return ErrDialMetadataBlocked
	}
	return nil
}

// TransportOption adjusts every http.Transport an SSRFTransport uses.
type TransportOption func(*http.Transport)

// WithDisableKeepAlives disables connection reuse.
func WithDisableKeepAlives() TransportOption {
	return func(t *http.Transport) { t.DisableKeepAlives = true }
}

// WithIdleConnTimeout sets how long idle connections are kept.
func WithIdleConnTimeout(d time.Duration) TransportOption {
	return func(t *http.Transport) { t.IdleConnTimeout = d }
}

// hostResolver resolves a host name to IP addresses.
type hostResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// SSRFTransport is an http.RoundTripper that refuses requests to internal
// destinations according to its SSRFPolicy. It ignores the proxy environment
// unless policy.ProxyGuarded is set, in which case it honors HTTPS_PROXY,
// HTTP_PROXY and NO_PROXY. It decides per request and keeps no state that one request
// could use to relax the checks of another:
//
//   - A request no proxy applies to is sent on the direct transport, whose
//     dialer checks every resolved address at dial time. Hosts the policy
//     allows by name use a second transport whose dialer only refuses the
//     metadata address.
//   - A request a proxy applies to is first checked against the policy: an IP
//     literal directly, a host name by resolving it (every address must pass,
//     or the name must be allowed; a resolver error refuses the request). It
//     is then sent on a transport that can dial exactly the proxy address and
//     nothing else.
//
// The proxy resolves the target again, so DNS rebinding through a proxy is not
// fully excluded, which is why the proxy is opt-in for these destinations.
type SSRFTransport struct {
	policy   SSRFPolicy
	proxyFn  func(*http.Request) (*url.URL, error)
	resolver hostResolver
	opts     []TransportOption

	direct      *http.Transport
	allowedHost *http.Transport

	mu      sync.Mutex
	proxied map[string]*http.Transport
}

// NewSSRFSafeTransport returns an SSRFTransport enforcing policy. Connections
// to internal addresses are refused at dial time, which defends against DNS
// rebinding even if a name resolved to a public address at registration time,
// and the guard fails closed: a dial target that is not a parseable IP is
// refused. With policy.AllowAll the transport is unrestricted (for self-hosted
// deployments on private networks).
//
// The transport also bounds the dial, TLS handshake, and response-header wait
// phases — see ssrfDialTimeout's doc for why these three, and only these
// three, are set here rather than on the body-read phase.
func NewSSRFSafeTransport(policy SSRFPolicy, opts ...TransportOption) *SSRFTransport {
	return newSSRFTransport(policy, http.ProxyFromEnvironment, net.DefaultResolver, opts...)
}

// newSSRFTransport builds the transport behind NewSSRFSafeTransport with an
// injectable proxy selection function and resolver, so tests need neither the
// process environment (which http.ProxyFromEnvironment reads only once) nor
// real DNS.
func newSSRFTransport(policy SSRFPolicy, proxyFn func(*http.Request) (*url.URL, error), resolver hostResolver, opts ...TransportOption) *SSRFTransport {
	if !policy.ProxyGuarded {
		proxyFn = func(*http.Request) (*url.URL, error) { return nil, nil }
	}
	s := &SSRFTransport{
		policy:   policy,
		proxyFn:  proxyFn,
		resolver: resolver,
		opts:     opts,
		proxied:  make(map[string]*http.Transport),
	}
	if policy.AllowAll {
		s.direct = s.newTransport(proxyFn, nil)
		return s
	}
	s.direct = s.newTransport(nil, policy.dialControl())
	if len(policy.AllowedHosts) > 0 {
		s.allowedHost = s.newTransport(nil, metadataOnlyControl)
	}
	return s
}

// newTransport builds one http.Transport with the shared timeouts and options.
// A nil control leaves the dialer unrestricted.
func (s *SSRFTransport) newTransport(proxyFn func(*http.Request) (*url.URL, error), control func(string, string, syscall.RawConn) error) *http.Transport {
	dialer := &net.Dialer{Timeout: ssrfDialTimeout, Control: control}
	t := &http.Transport{
		Proxy:                 proxyFn,
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   ssrfTLSHandshakeTimeout,
		ResponseHeaderTimeout: ssrfResponseHeaderTimeout,
	}
	for _, opt := range s.opts {
		opt(t)
	}
	return t
}

// RoundTrip implements http.RoundTripper.
func (s *SSRFTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if s.policy.AllowAll {
		return s.direct.RoundTrip(req)
	}
	proxyURL, err := s.proxyFn(req)
	if err != nil {
		return nil, err
	}
	host := req.URL.Hostname()
	if proxyURL == nil {
		if s.allowedHost != nil && s.policy.allowsName(host) {
			return s.allowedHost.RoundTrip(req)
		}
		return s.direct.RoundTrip(req)
	}
	if err := s.checkProxiedTarget(req.Context(), host); err != nil {
		return nil, err
	}
	return s.proxyTransport(proxyURL).RoundTrip(req)
}

// CloseIdleConnections closes idle connections on every transport in use.
func (s *SSRFTransport) CloseIdleConnections() {
	s.direct.CloseIdleConnections()
	if s.allowedHost != nil {
		s.allowedHost.CloseIdleConnections()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.proxied {
		t.CloseIdleConnections()
	}
}

// checkProxiedTarget applies the policy to a request target that will be
// reached through a proxy. A resolver error refuses the request (fail closed).
func (s *SSRFTransport) checkProxiedTarget(ctx context.Context, host string) error {
	if addr, err := netip.ParseAddr(zoneFree(host)); err == nil {
		return s.policy.checkAddr(addr)
	}
	allowedName := s.policy.allowsName(host)
	addrs, err := s.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		if allowedName {
			// The proxy resolves the name itself; an allowlisted name is
			// trusted to be internal, only metadata is refused below.
			return nil
		}
		return fmt.Errorf("resolve proxied target: %w", err)
	}
	if allowedName {
		for _, a := range addrs {
			if a.WithZone("").Unmap() == cloudMetadataAddr {
				return ErrDialMetadataBlocked
			}
		}
		return nil
	}
	if len(addrs) == 0 {
		return ErrDialInternalBlocked
	}
	for _, a := range addrs {
		if err := s.policy.checkAddr(a); err != nil {
			return err
		}
	}
	return nil
}

// proxyTransport returns the transport for proxyURL: a fixed proxy and a
// dialer that can reach exactly that proxy's address. It is shared only by
// requests that selected the same proxy URL.
func (s *SSRFTransport) proxyTransport(proxyURL *url.URL) *http.Transport {
	key := proxyURL.String()
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.proxied[key]; ok {
		return t
	}
	want := proxyDialAddr(proxyURL)
	dialer := &net.Dialer{Timeout: ssrfDialTimeout, Control: metadataOnlyControl}
	t := &http.Transport{
		Proxy: http.ProxyURL(proxyURL),
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !strings.EqualFold(addr, want) {
				return nil, ErrDialInternalBlocked
			}
			return dialer.DialContext(ctx, network, addr)
		},
		TLSHandshakeTimeout:   ssrfTLSHandshakeTimeout,
		ResponseHeaderTimeout: ssrfResponseHeaderTimeout,
	}
	for _, opt := range s.opts {
		opt(t)
	}
	s.proxied[key] = t
	return t
}

// proxyDialAddr returns the host:port net/http dials for proxyURL: the host in
// IDNA ASCII form, and an explicit port or the scheme's default (http 80,
// https 443, socks5 and socks5h 1080).
func proxyDialAddr(proxyURL *url.URL) string {
	host := proxyURL.Hostname()
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	port := proxyURL.Port()
	if port == "" {
		switch proxyURL.Scheme {
		case "http", "":
			port = "80"
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		}
	}
	return net.JoinHostPort(host, port)
}
