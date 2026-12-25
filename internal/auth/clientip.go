package auth

import (
	"net/netip"
	"strings"

	"github.com/gofiber/fiber/v3"
)

// ClientIP returns the client address of the request in canonical form, as a
// string that is safe to keep after the handler returns. Fiber may return a
// string that aliases the request buffer when the address comes from a proxy
// header, and audit events and login throttle keys outlive the request. IPv6
// addresses are compressed and IPv4-mapped addresses are unmapped, so every
// spelling of one address shares one throttle bucket and audit identity. An
// unparsable value is returned as an independent copy.
func ClientIP(c fiber.Ctx) string {
	raw := c.IP()
	if addr, err := netip.ParseAddr(raw); err == nil {
		return addr.Unmap().WithZone("").String()
	}
	return strings.Clone(raw)
}
