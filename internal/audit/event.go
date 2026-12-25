// Package audit provides async audit logging for admin API mutations.
// Events are collected in a buffered channel and flushed to the database in
// batches, following the same pattern as the usage logger. The proxy hot path
// is never touched — audit logging is admin-only.
package audit

import (
	"net/netip"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
)

// Event represents a single auditable action performed via the Admin API.
type Event struct {
	// ID is the UUIDv7 identifier assigned during flush. Callers do not set this.
	ID string
	// Timestamp is when the action occurred. Callers must set this to time.Now().UTC().
	Timestamp time.Time
	// OrgID is the organization that was changed, which need not be the one of
	// the actor. It is empty when the change belongs to no organization; only
	// system admins can read such events.
	OrgID string
	// ActorID is the user or service account ID that performed the action.
	ActorID string
	// ActorType describes the kind of actor: "user", "service_account", or "system".
	ActorType string
	// ActorKeyID is the api_keys.id of the key used for the action. Empty for
	// non-key-authenticated actions such as internal system events.
	ActorKeyID string
	// Action is the verb describing what occurred: "create", "update", "delete",
	// "revoke", "activate", "deactivate", "login", or "logout".
	Action string
	// ResourceType identifies the kind of resource affected: "org", "team",
	// "user", "key", "model", "service_account", "invite", "membership",
	// "model_access", "model_alias", "pii_policy", or "session".
	ResourceType string
	// ResourceID is the identifier of the affected resource. Empty for
	// collection-level actions such as create (the new ID is not yet known
	// at request time) or login.
	ResourceID string
	// Description is a human-readable summary of the action.
	Description string
	// IPAddress is the client IP address extracted from the request.
	IPAddress string
	// StatusCode is the HTTP status code returned by the handler.
	StatusCode int
	// RequestID is the per-request trace ID set by the request ID middleware.
	// It correlates the audit record with the proxy access log and usage record.
	RequestID string
}

// detach replaces every string of e with an independent copy. Fiber returns
// parameters and headers as views of the request buffer, which is reused for a
// later request, while an event is written long after the handler returned.
// Logger.Log calls it for every producer, so no event can alias a request.
func (e *Event) detach() {
	for _, s := range []*string{
		&e.ID, &e.OrgID, &e.ActorID, &e.ActorType, &e.ActorKeyID, &e.Action,
		&e.ResourceType, &e.ResourceID, &e.Description, &e.IPAddress, &e.RequestID,
	} {
		*s = strings.Clone(*s)
	}
}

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
