package userauth

import (
	"context"
	"net/netip"
	"net/url"
	"time"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

const (
	// metadataCheckTTL is how long a reachability result is reused.
	metadataCheckTTL = 60 * time.Second
	// metadataLookupTimeout bounds the DNS lookup of one check.
	metadataLookupTimeout = 3 * time.Second
)

// HostResolver resolves a host name to its addresses. *net.Resolver satisfies
// it; tests substitute a fake so they never reach real DNS.
type HostResolver interface {
	// LookupHost returns the addresses host resolves to.
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// nonPublicPrefixes are ranges that are never reachable from the public
// internet and that the general blocked-address classification does not cover:
// "this network", IETF protocol assignments, the documentation ranges,
// benchmarking (IPv4 and 2001:2::/48), the reserved class E block (which
// includes broadcast), and the IPv6 documentation ranges 2001:db8::/32 and
// 3fff::/20.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("3fff::/20"),
}

// isPublicAddr reports whether addr is a globally routable unicast address.
// IPv4-mapped IPv6 forms are judged as the IPv4 address they carry. Loopback,
// private (RFC 1918 and ULA), link-local, shared address space (100.64.0.0/10),
// multicast, unspecified, reserved, documentation and benchmarking addresses
// are not public.
func isPublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.WithZone("").Unmap()
	if mcp.IsBlockedAddr(addr) || !addr.IsGlobalUnicast() || addr.IsMulticast() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// ClientMetadataPublic reports whether the client metadata document is
// reachable from the public internet, judged by where the host of
// ClientMetadataURL resolves. The rule is deliberately conservative: when any
// resolved address is not a globally routable unicast address the document
// counts as not public, and so does a host that does not resolve. The result
// is cached for a short time and computed lazily, so an unresolvable name
// never blocks startup and is checked again later. Concurrent refreshes share
// one lookup.
func (s *Service) ClientMetadataPublic(ctx context.Context) bool {
	if !s.Enabled() {
		return false
	}
	s.metaMu.Lock()
	if s.now().Before(s.metaUntil) {
		public := s.metaPublic
		s.metaMu.Unlock()
		return public
	}
	s.metaMu.Unlock()

	result, _, _ := s.metaFlight.Do("client-metadata", func() (any, error) {
		// The lookup is shared by every caller waiting on it and its result is
		// cached for all of them, so it must not end with the request of the
		// caller that happened to start it. The timeout still bounds it.
		public := hostIsPublic(context.WithoutCancel(ctx), s.resolver, s.ClientMetadataURL())
		s.metaMu.Lock()
		s.metaPublic = public
		s.metaUntil = s.now().Add(metadataCheckTTL)
		s.metaMu.Unlock()
		return public, nil
	})
	public, _ := result.(bool)
	return public
}

// hostIsPublic reports whether the host of rawURL resolves only to public
// addresses.
func hostIsPublic(ctx context.Context, resolver HostResolver, rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := u.Hostname()
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		return isPublicAddr(addr)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, metadataLookupTimeout)
	defer cancel()
	addrs, err := resolver.LookupHost(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		addr, parseErr := netip.ParseAddr(a)
		if parseErr != nil || !isPublicAddr(addr) {
			return false
		}
	}
	return true
}
