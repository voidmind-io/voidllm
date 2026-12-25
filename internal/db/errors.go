// Package db provides database access primitives, dialect abstraction,
// transaction helpers, and the embedded migration runner for VoidLLM.
package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ErrNotFound is returned when a requested record does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when an insert or update violates a uniqueness constraint.
var ErrConflict = errors.New("conflict")

// ErrDestinationChanged is returned when a write was prepared for a destination
// that the row no longer has: the url and, for OAuth secrets, token url of an
// MCP server, or the provider, base url and region of a model or deployment
// (see DestinationGuard). Nothing is written; the caller should reload and retry.
var ErrDestinationChanged = errors.New("server destination changed")

// ErrServerChanged is returned by UpdateMCPServer when the update was
// conditional on the server's generation, auth type and url and the row no
// longer has them. Nothing is written.
var ErrServerChanged = errors.New("server changed")

// ErrLastTeamAdmin is returned when a team membership change would leave a team
// without any team_admin. Nothing is written.
var ErrLastTeamAdmin = errors.New("last team admin")

// ErrLastSystemAdmin is returned when a change would leave no system admin who
// can sign in: not deleted and member of an organization that is not deleted.
// Nothing is written.
var ErrLastSystemAdmin = errors.New("last system admin")

// ErrSoleOrgOfSystemAdmin is returned by DeleteOrg and DeleteOrgMembership when
// a system admin would be left without an organization, and so could no longer
// sign in. Nothing is written.
var ErrSoleOrgOfSystemAdmin = errors.New("only organization of a system admin")

// ErrNoOrganization is returned when a user who is to become system admin
// belongs to no organization that is not deleted. Nothing is written.
var ErrNoOrganization = errors.New("no organization")

// ErrSystemAdminsChanged ends a transaction in which the system admin flag or
// the organizations of the user changed between the first look and the lock. The
// transaction is run again, and the error is returned when that keeps happening.
// Nothing is written.
var ErrSystemAdminsChanged = errors.New("system admins changed")

// ErrNoPassword is returned when a user has no password hash (SSO-only account).
var ErrNoPassword = errors.New("no password")

// ErrForeignKey is returned when an insert or update violates a foreign key constraint.
// It indicates that a referenced record (e.g. organization) does not exist.
var ErrForeignKey = errors.New("foreign key violation")

// ErrReservedValue is returned when a caller-supplied value for a unique
// column (model/deployment name, user email, organization/team slug) contains
// the reserved soft-delete tombstone marker. Such values are rejected before
// any SQL is executed so a live row can never collide with, or be mistaken
// for, a tombstoned one. See tombstone.go and #172.
var ErrReservedValue = errors.New("reserved value")

// ErrInvalidProtocolVersion is returned by CreateMCPServer and
// UpdateMCPServer when a caller-supplied protocol_version value is neither
// "auto"/empty nor one of mcp.SupportedVersions(). Migration
// 0019_mcp_protocol_version.up.sql stores this column as unconstrained TEXT
// specifically because validating the allowed set lives in Go instead of a
// CHECK constraint — this is that validation's home in the write path,
// alongside the equivalent checks internal/api/admin's Admin API handlers and
// internal/config's YAML loader already perform on their own inputs before
// ever reaching here. It exists as defense in depth, not as those callers'
// only line of defense: any caller that writes to mcp_servers through a path
// this package does not already validate at (a future direct DB caller, a
// bug in one of the existing validators) still cannot persist a value the
// rest of VoidLLM does not know how to interpret.
var ErrInvalidProtocolVersion = errors.New("invalid protocol_version")

// ErrInvalidOwner is returned by CreateMCPServer when a personal server names
// an owner that does not exist, is soft-deleted, is not a member of the
// server's org, or when the server also carries a team. mcp_servers.owner_user_id
// has no foreign key (see migration 0028), so this is where referential
// integrity of the owner is enforced.
var ErrInvalidOwner = errors.New("invalid mcp server owner")

// ErrPersonalServersDisabled is returned by CreateMCPServer when a personal
// server is created in an org that has switched personal MCP servers off. The
// flag is read inside the creating transaction.
var ErrPersonalServersDisabled = errors.New("personal mcp servers disabled")

// ErrInvalidTimestamp is returned when a stored expires_at value cannot be
// parsed as RFC3339. The underlying time.ParseError is deliberately not
// wrapped: its Error() message embeds the raw input value, which would
// otherwise leak into logs via the key cache loader's skipErrors.
var ErrInvalidTimestamp = errors.New("invalid timestamp")

// translateError maps low-level driver errors to domain sentinels.
// sql.ErrNoRows becomes ErrNotFound, UNIQUE constraint violations become ErrConflict,
// FOREIGN KEY constraint violations become ErrForeignKey,
// and all other errors are returned unchanged. Both sentinel and original error
// are preserved in the chain so callers can use errors.Is on either.
func translateError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	msg := err.Error()
	if strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "duplicate key value violates unique constraint") {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	if strings.Contains(msg, "FOREIGN KEY constraint failed") ||
		strings.Contains(msg, "violates foreign key constraint") {
		return fmt.Errorf("%w: %w", ErrForeignKey, err)
	}
	return err
}

// ErrMembershipChanged is returned by DeleteOrgMembership when the member kept
// joining teams while the removal ran. Nothing is written and the call can be
// repeated.
var ErrMembershipChanged = errors.New("team memberships changed")
