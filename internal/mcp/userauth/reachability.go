package userauth

import (
	"context"
	"net"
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

// ClientMetadataPublic reports whether the client metadata document is
// reachable from the public internet, judged by where the host of
// ClientMetadataURL resolves: a host that does not resolve, or that resolves to
// any loopback, private, link-local, shared (CGNAT) or otherwise non-public
// address, is not public. The result is cached for a short time and computed
// lazily, so an unresolvable name never blocks startup and is checked again
// later.
func (s *Service) ClientMetadataPublic(ctx context.Context) bool {
	if !s.Enabled() {
		return false
	}
	now := s.now()
	s.metaMu.Lock()
	if now.Before(s.metaUntil) {
		public := s.metaPublic
		s.metaMu.Unlock()
		return public
	}
	s.metaMu.Unlock()

	public := hostIsPublic(ctx, s.resolver, s.ClientMetadataURL())
	s.metaMu.Lock()
	s.metaPublic = public
	s.metaUntil = now.Add(metadataCheckTTL)
	s.metaMu.Unlock()
	return public
}

// hostIsPublic reports whether the host of rawURL resolves only to addresses
// that outbound requests from the public internet could reach.
func hostIsPublic(ctx context.Context, resolver HostResolver, rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := u.Hostname()
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil {
		return !mcp.IsBlockedAddr(addr)
	}
	lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), metadataLookupTimeout)
	defer cancel()
	addrs, err := resolver.LookupHost(lookupCtx, host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil || mcp.IsBlockedIP(ip) {
			return false
		}
	}
	return true
}
