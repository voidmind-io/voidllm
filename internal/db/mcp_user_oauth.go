package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
)

// Lock order. Every transaction that takes row locks on PostgreSQL takes them in
// one global order, so none of them can deadlock with another:
//
//	organizations -> teams -> users -> org_memberships -> team_memberships ->
//	mcp_servers -> mcp_user_tokens / mcp_oauth_states / mcp_oauth_clients / mcp_server_tools
//
// Writers that must not outlive a deletion lock what the deletion changes, FOR
// SHARE: creating an MCP server its org, team and (personal server) the owner's
// user and membership; starting a sign-in and storing a grant the server's org
// and the org the sign-in was started from (in id order), for a team server the
// team, then the user, the org and team memberships, and the server FOR UPDATE.
// Writing an SSO configuration locks the org; writing a PII policy the org and,
// for a team policy, the team. Cached tools and registered clients are written
// under the server row lock, only while the server is live.
//
// A deletion changes the org, team or user row first, then locks in one
// statement, in id order, every server it touches, those of the pending states
// it deletes included, then soft-deletes servers, and only then deletes what
// depends on them. Removing an org membership takes the member's teams, then
// the user FOR SHARE, then deletes the membership, so that it waits for a user
// deletion instead of blocking it half way. A binding update locks the server
// FOR UPDATE and then purges tokens, states and clients. Refresh writes touch
// only the token row. No team is locked once an org membership is deleted: a
// removal that finds a team joined since it took its team locks starts over.

// MCP user token statuses stored in mcp_user_tokens.status.
const (
	// MCPUserTokenConnected marks a token set that is usable.
	MCPUserTokenConnected = "connected"
	// MCPUserTokenRefreshFailed marks a token set whose refresh failed; the
	// user has to connect again.
	MCPUserTokenRefreshFailed = "refresh_failed"
)

// MCPUserToken is the encrypted token set one user holds for one MCP server
// that uses per-user OAuth.
type MCPUserToken struct {
	ID       string
	ServerID string
	UserID   string
	// AccessTokenEnc and RefreshTokenEnc are AES-256-GCM encrypted with the AAD
	// built by the caller. RefreshTokenEnc is nil when the authorization server
	// issued no refresh token.
	AccessTokenEnc  string
	RefreshTokenEnc *string
	TokenType       string
	Scopes          string
	// ExpiresAt is the canonical access token expiry; nil when the token
	// response carried none.
	ExpiresAt *string
	// Binding is the server configuration the tokens were issued for.
	Binding OAuthUserBinding
	Status  string
	// SignInOrgID is the org the sign-in was started from. UpsertMCPUserToken
	// checks it for a global server; it is not stored.
	SignInOrgID string
	// Version is incremented by every grant, refresh and status change. A
	// writer that read an older version never overwrites a newer state.
	Version int64
	// CreatedAt and UpdatedAt are stored timestamps, see CanonicalTimestamp.
	CreatedAt string
	UpdatedAt string
}

const mcpUserTokenColumns = "id, server_id, user_id, access_token_enc, refresh_token_enc, token_type, scopes, expires_at, " +
	"binding_issuer, binding_token_url, binding_client_id, binding_resource, binding_server_url, status, version, created_at, updated_at"

func scanMCPUserToken(scanner interface{ Scan(...any) error }) (*MCPUserToken, error) {
	var t MCPUserToken
	err := scanner.Scan(&t.ID, &t.ServerID, &t.UserID, &t.AccessTokenEnc, &t.RefreshTokenEnc, &t.TokenType, &t.Scopes, &t.ExpiresAt,
		&t.Binding.Issuer, &t.Binding.TokenURL, &t.Binding.ClientID, &t.Binding.Resource, &t.Binding.ServerURL,
		&t.Status, &t.Version, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// lockSharedUser locks the user row FOR SHARE on PostgreSQL and reports whether
// the user exists and is not soft-deleted. See the lock order below.
func (d *DB) lockSharedUser(ctx context.Context, q Querier, userID string) error {
	query := "SELECT 1 FROM users WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query += " FOR SHARE"
	}
	var one int
	if err := q.QueryRowContext(ctx, query, userID).Scan(&one); err != nil {
		return translateError(err)
	}
	return nil
}

// lockLiveMembership locks the membership of userID in orgID FOR SHARE on
// PostgreSQL and returns its role, or ErrNotFound if there is none. The caller
// locks the user row first.
func (d *DB) lockLiveMembership(ctx context.Context, q Querier, userID, orgID string) (string, error) {
	p := d.dialect.Placeholder
	query := "SELECT role FROM org_memberships WHERE user_id = " + p(1) + " AND org_id = " + p(2)
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query += " FOR SHARE"
	}
	var role string
	if err := q.QueryRowContext(ctx, query, userID, orgID).Scan(&role); err != nil {
		return "", translateError(err)
	}
	return role, nil
}

// lockSignInAccess runs inside a transaction that writes sign-in state of
// userID for serverID. It returns ErrNotFound unless the user still exists and
// may still use the server: a member of the server's org, or for a global server
// of signInOrgID, the org the sign-in was started from, when there is one. For a
// team server the team must be live and the user a member of it, unless the
// user is an org admin of the org. The server's org and signInOrgID must both be
// live. System administrators need no membership. It locks orgs, team, user and
// memberships, and leaves the server row to the caller.
func (d *DB) lockSignInAccess(ctx context.Context, q Querier, serverID, userID, signInOrgID string) error {
	p := d.dialect.Placeholder
	var serverOrg, serverTeam sql.NullString
	if err := q.QueryRowContext(ctx,
		"SELECT org_id, team_id FROM mcp_servers WHERE id = "+p(1)+" AND deleted_at IS NULL", serverID).Scan(&serverOrg, &serverTeam); err != nil {
		return translateError(err)
	}
	orgID := signInOrgID
	if serverOrg.Valid {
		orgID = serverOrg.String
	}
	orgs := []string{serverOrg.String, signInOrgID}
	slices.Sort(orgs)
	for _, id := range slices.Compact(orgs) {
		if id == "" {
			continue
		}
		if err := d.lockLiveParent(ctx, q, "organizations", id); err != nil {
			return err
		}
	}
	if serverTeam.Valid {
		if err := d.lockLiveParent(ctx, q, "teams", serverTeam.String); err != nil {
			return err
		}
	}
	if err := d.lockSharedUser(ctx, q, userID); err != nil {
		return err
	}
	if orgID == "" {
		return nil
	}
	var systemAdmin int
	if err := q.QueryRowContext(ctx, "SELECT is_system_admin FROM users WHERE id = "+p(1), userID).Scan(&systemAdmin); err != nil {
		return translateError(err)
	}
	// A system administrator's membership is locked too when there is one, so
	// that no state appears while a removal of it is running.
	role, err := d.lockLiveMembership(ctx, q, userID, orgID)
	if systemAdmin == 1 && (err == nil || errors.Is(err, ErrNotFound)) {
		return nil
	}
	if err != nil || !serverTeam.Valid || role == "org_admin" {
		return err
	}
	return d.lockTeamMembership(ctx, q, userID, serverTeam.String)
}

// lockTeamMembership locks the membership of userID in teamID FOR SHARE on
// PostgreSQL and returns ErrNotFound if there is none. The caller locks the
// team, user and org membership rows first.
func (d *DB) lockTeamMembership(ctx context.Context, q Querier, userID, teamID string) error {
	p := d.dialect.Placeholder
	query := "SELECT 1 FROM team_memberships WHERE user_id = " + p(1) + " AND team_id = " + p(2)
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query += " FOR SHARE"
	}
	var one int
	if err := q.QueryRowContext(ctx, query, userID, teamID).Scan(&one); err != nil {
		return translateError(err)
	}
	return nil
}

// CheckMCPSignInAccess reports whether userID may still sign in to serverID,
// for a sign-in started from signInOrgID: it applies the rule UpsertMCPUserToken
// enforces when the grant is stored, without writing anything. It returns
// ErrNotFound when the user may not use the server.
func (d *DB) CheckMCPSignInAccess(ctx context.Context, serverID, userID, signInOrgID string) error {
	err := d.WithTx(ctx, func(q Querier) error {
		return d.lockSignInAccess(ctx, q, serverID, userID, signInOrgID)
	})
	if err != nil {
		return fmt.Errorf("check mcp sign-in access: %w", err)
	}
	return nil
}

// lockServerGeneration locks the server row FOR UPDATE on PostgreSQL and
// returns its OAuth generation and whether it is active. It returns ErrNotFound
// for a missing or deleted server. See the lock order below.
func (d *DB) lockServerGeneration(ctx context.Context, q Querier, serverID string) (int64, bool, error) {
	query := "SELECT oauth_generation, is_active FROM mcp_servers WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query += " FOR UPDATE"
	}
	var generation int64
	var active int
	if err := q.QueryRowContext(ctx, query, serverID).Scan(&generation, &active); err != nil {
		return 0, false, translateError(err)
	}
	return generation, active == 1, nil
}

// UpsertMCPUserToken stores the token set of (ServerID, UserID), replacing an
// earlier one, but only while the server's OAuth generation is still
// generation: the check and the write share one transaction that holds the
// server row, so a binding change that purged the server's OAuth state can
// never be followed by a grant issued under the old binding. It returns
// ErrOAuthGenerationChanged otherwise. A replaced row keeps its id and advances
// its version; a row created after a delete gets a new id. It returns
// ErrNotFound when the user may no longer use the server, see lockSignInAccess,
// or the server has been deactivated.
func (d *DB) UpsertMCPUserToken(ctx context.Context, t MCPUserToken, generation int64) error {
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("upsert mcp user token: generate id: %w", err)
	}
	p := d.dialect.Placeholder
	now := FormatTimestamp(time.Now())
	query := "INSERT INTO mcp_user_tokens (id, server_id, user_id, access_token_enc, refresh_token_enc, token_type, scopes, expires_at, " +
		"binding_issuer, binding_token_url, binding_client_id, binding_resource, binding_server_url, status, created_at, updated_at) VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", " + p(6) + ", " + p(7) + ", " + p(8) + ", " +
		p(9) + ", " + p(10) + ", " + p(11) + ", " + p(12) + ", " + p(13) + ", " + p(14) + ", " + p(15) + ", " + p(16) + ")" +
		" ON CONFLICT (server_id, user_id) DO UPDATE SET access_token_enc = excluded.access_token_enc," +
		" refresh_token_enc = excluded.refresh_token_enc, token_type = excluded.token_type, scopes = excluded.scopes," +
		" expires_at = excluded.expires_at, binding_issuer = excluded.binding_issuer," +
		" binding_token_url = excluded.binding_token_url, binding_client_id = excluded.binding_client_id," +
		" binding_resource = excluded.binding_resource, binding_server_url = excluded.binding_server_url," +
		" status = excluded.status, updated_at = excluded.updated_at," +
		" version = mcp_user_tokens.version + 1, refresh_lease_owner = '', refresh_lease_until = NULL"
	status := t.Status
	if status == "" {
		status = MCPUserTokenConnected
	}
	tokenType := t.TokenType
	if tokenType == "" {
		tokenType = "Bearer"
	}
	err = d.WithTx(ctx, func(q Querier) error {
		if accessErr := d.lockSignInAccess(ctx, q, t.ServerID, t.UserID, t.SignInOrgID); accessErr != nil {
			return accessErr
		}
		current, active, lockErr := d.lockServerGeneration(ctx, q, t.ServerID)
		if lockErr != nil {
			return lockErr
		}
		if current != generation {
			return ErrOAuthGenerationChanged
		}
		if !active {
			return ErrNotFound
		}
		_, execErr := q.ExecContext(ctx, query, id.String(), t.ServerID, t.UserID, t.AccessTokenEnc, t.RefreshTokenEnc,
			tokenType, t.Scopes, t.ExpiresAt, t.Binding.Issuer, t.Binding.TokenURL, t.Binding.ClientID, t.Binding.Resource,
			t.Binding.ServerURL, status, now, now)
		return translateError(execErr)
	})
	if err != nil {
		return fmt.Errorf("upsert mcp user token: %w", err)
	}
	return nil
}

// GetMCPUserToken returns the token set of (serverID, userID). It returns
// ErrNotFound when the user has not connected the server.
func (d *DB) GetMCPUserToken(ctx context.Context, serverID, userID string) (*MCPUserToken, error) {
	p := d.dialect.Placeholder
	query := "SELECT " + mcpUserTokenColumns + " FROM mcp_user_tokens WHERE server_id = " + p(1) + " AND user_id = " + p(2)
	t, err := scanMCPUserToken(d.sql.QueryRowContext(ctx, query, serverID, userID))
	if err != nil {
		return nil, fmt.Errorf("get mcp user token: %w", translateError(err))
	}
	return t, nil
}

// ListMCPUserTokensByUser returns every token set of userID, newest first.
func (d *DB) ListMCPUserTokensByUser(ctx context.Context, userID string) ([]MCPUserToken, error) {
	query := "SELECT " + mcpUserTokenColumns + " FROM mcp_user_tokens WHERE user_id = " + d.dialect.Placeholder(1) +
		" ORDER BY created_at DESC, id DESC"
	rows, err := d.sql.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("list mcp user tokens query: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []MCPUserToken
	for rows.Next() {
		t, scanErr := scanMCPUserToken(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("list mcp user tokens scan: %w", scanErr)
		}
		out = append(out, *t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list mcp user tokens rows: %w", err)
	}
	return out, nil
}

// RefreshedMCPUserToken is the outcome of a successful token refresh.
type RefreshedMCPUserToken struct {
	AccessTokenEnc string
	// RefreshTokenEnc is the rotated refresh token; nil keeps the stored one.
	RefreshTokenEnc *string
	ExpiresAt       *string
	// Scopes replaces the stored scopes when non-empty.
	Scopes string
}

// UpdateMCPUserTokenAfterRefresh stores the outcome of a refresh, marks the
// token set connected, advances its version and releases the refresh lease. The
// write is fenced: it applies only to the token row tokenID, at expectedVersion
// and while lease owner still holds the lease. A refresh that was overtaken by a
// takeover, a reconnect (which advances the version), or a disconnect followed
// by a reconnect (a new row id) never overwrites the newer state. It returns
// ErrNotFound when the write was fenced off.
func (d *DB) UpdateMCPUserTokenAfterRefresh(ctx context.Context, tokenID string, expectedVersion int64, owner string, r RefreshedMCPUserToken) error {
	p := d.dialect.Placeholder
	query := "UPDATE mcp_user_tokens SET access_token_enc = " + p(1) + ", expires_at = " + p(2) + ", status = " + p(3) + ", updated_at = " + p(4) +
		", version = version + 1, refresh_lease_owner = '', refresh_lease_until = NULL"
	args := []any{r.AccessTokenEnc, r.ExpiresAt, MCPUserTokenConnected, FormatTimestamp(time.Now())}
	n := 5
	if r.RefreshTokenEnc != nil {
		query += ", refresh_token_enc = " + p(n)
		args = append(args, *r.RefreshTokenEnc)
		n++
	}
	if r.Scopes != "" {
		query += ", scopes = " + p(n)
		args = append(args, r.Scopes)
		n++
	}
	query += " WHERE id = " + p(n) + " AND version = " + p(n+1) + " AND refresh_lease_owner = " + p(n+2)
	args = append(args, tokenID, expectedVersion, owner)
	return d.execMCPUserTokenWrite(ctx, "update mcp user token after refresh", query, args...)
}

// SetMCPUserTokenStatusFenced sets the status of the token row tokenID and
// releases its refresh lease, fenced like UpdateMCPUserTokenAfterRefresh: only
// at expectedVersion and while owner holds the lease. It returns ErrNotFound
// when fenced off, so a stale holder can never mark a newer grant failed.
func (d *DB) SetMCPUserTokenStatusFenced(ctx context.Context, tokenID string, expectedVersion int64, owner, status string) error {
	p := d.dialect.Placeholder
	query := "UPDATE mcp_user_tokens SET status = " + p(1) + ", updated_at = " + p(2) +
		", version = version + 1, refresh_lease_owner = '', refresh_lease_until = NULL" +
		" WHERE id = " + p(3) + " AND version = " + p(4) + " AND refresh_lease_owner = " + p(5)
	return d.execMCPUserTokenWrite(ctx, "set mcp user token status", query, status, FormatTimestamp(time.Now()), tokenID, expectedVersion, owner)
}

// ClaimMCPUserTokenRefreshLease tries to become the only caller of the token
// endpoint for the token row tokenID until until, writing owner (a value random
// per claim) as the lease owner. The claim succeeds only while the row still
// has expectedVersion and no unexpired lease is held; it reports whether the
// caller now holds the lease.
func (d *DB) ClaimMCPUserTokenRefreshLease(ctx context.Context, tokenID string, expectedVersion int64, owner string, now, until time.Time) (bool, error) {
	p := d.dialect.Placeholder
	res, err := d.sql.ExecContext(ctx,
		"UPDATE mcp_user_tokens SET refresh_lease_owner = "+p(1)+", refresh_lease_until = "+p(2)+
			" WHERE id = "+p(3)+" AND version = "+p(4)+
			" AND (refresh_lease_until IS NULL OR refresh_lease_until <= "+p(5)+")",
		owner, FormatTimestamp(until), tokenID, expectedVersion, FormatTimestamp(now))
	if err != nil {
		return false, fmt.Errorf("claim mcp user token refresh lease: %w", translateError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim mcp user token refresh lease rows affected: %w", err)
	}
	return n > 0, nil
}

// ReleaseMCPUserTokenRefreshLease gives up the refresh lease owner holds on the
// token row tokenID. It is a no-op when the lease is held by someone else or
// was cleared already.
func (d *DB) ReleaseMCPUserTokenRefreshLease(ctx context.Context, tokenID, owner string) error {
	p := d.dialect.Placeholder
	if _, err := d.sql.ExecContext(ctx,
		"UPDATE mcp_user_tokens SET refresh_lease_owner = '', refresh_lease_until = NULL WHERE id = "+p(1)+
			" AND refresh_lease_owner = "+p(2), tokenID, owner); err != nil {
		return fmt.Errorf("release mcp user token refresh lease: %w", translateError(err))
	}
	return nil
}

func (d *DB) execMCPUserTokenWrite(ctx context.Context, op, query string, args ...any) error {
	res, err := d.sql.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", op, translateError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s rows affected: %w", op, err)
	}
	if n == 0 {
		return fmt.Errorf("%s: %w", op, ErrNotFound)
	}
	return nil
}

// DeleteMCPUserToken removes the token set of (serverID, userID) and reports
// whether a row existed.
func (d *DB) DeleteMCPUserToken(ctx context.Context, serverID, userID string) (bool, error) {
	p := d.dialect.Placeholder
	res, err := d.sql.ExecContext(ctx, "DELETE FROM mcp_user_tokens WHERE server_id = "+p(1)+" AND user_id = "+p(2), serverID, userID)
	if err != nil {
		return false, fmt.Errorf("delete mcp user token: %w", translateError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete mcp user token rows affected: %w", err)
	}
	return n > 0, nil
}

// PurgeOrphanMCPUserTokens removes token sets whose server or user has been
// soft-deleted and returns how many were removed. Normal deletion paths remove
// tokens themselves; this is the safety net.
func (d *DB) PurgeOrphanMCPUserTokens(ctx context.Context) (int64, error) {
	res, err := d.sql.ExecContext(ctx, "DELETE FROM mcp_user_tokens WHERE "+
		"server_id IN (SELECT id FROM mcp_servers WHERE deleted_at IS NOT NULL) OR "+
		"user_id IN (SELECT id FROM users WHERE deleted_at IS NOT NULL)")
	if err != nil {
		return 0, fmt.Errorf("purge orphan mcp user tokens: %w", translateError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("purge orphan mcp user tokens rows affected: %w", err)
	}
	return n, nil
}

// MCPOAuthState is a pending authorization request of a user for a server.
type MCPOAuthState struct {
	ID       string
	ServerID string
	UserID   string
	OrgID    string
	// CodeVerifierEnc is the AES-256-GCM encrypted PKCE verifier.
	CodeVerifierEnc string
	// RedirectPath is the UI path the callback returns to.
	RedirectPath string
	ExpiresAt    string
}

// ErrOAuthGenerationChanged is returned by CreateMCPOAuthState when the
// server's OAuth state was purged after the caller read its configuration.
var ErrOAuthGenerationChanged = errors.New("mcp server oauth configuration changed")

// CreateMCPOAuthState stores a pending authorization request. stateHash is the
// SHA-256 hex digest of the opaque state value; the raw value is never stored.
// The row id is generated and returned. The insert runs in a transaction that
// re-reads the server's OAuth generation and fails with
// ErrOAuthGenerationChanged when it is not generation, so a state can never be
// created after a binding change purged the server's states. It returns
// ErrNotFound when the user may no longer use the server, see lockSignInAccess,
// or the server has been deactivated.
func (d *DB) CreateMCPOAuthState(ctx context.Context, stateHash string, st MCPOAuthState, expiresAt time.Time, generation int64) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("create mcp oauth state: generate id: %w", err)
	}
	p := d.dialect.Placeholder
	insert := "INSERT INTO mcp_oauth_states (id, state_hash, server_id, user_id, org_id, code_verifier_enc, redirect_path, created_at, expires_at) VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", " + p(6) + ", " + p(7) + ", " + p(8) + ", " + p(9) + ")"
	err = d.WithTx(ctx, func(q Querier) error {
		if accessErr := d.lockSignInAccess(ctx, q, st.ServerID, st.UserID, st.OrgID); accessErr != nil {
			return accessErr
		}
		current, active, lockErr := d.lockServerGeneration(ctx, q, st.ServerID)
		if lockErr != nil {
			return lockErr
		}
		if current != generation {
			return ErrOAuthGenerationChanged
		}
		if !active {
			return ErrNotFound
		}
		_, execErr := q.ExecContext(ctx, insert, id.String(), stateHash, st.ServerID, st.UserID, st.OrgID, st.CodeVerifierEnc,
			st.RedirectPath, FormatTimestamp(time.Now()), FormatTimestamp(expiresAt))
		return translateError(execErr)
	})
	if err != nil {
		return "", fmt.Errorf("create mcp oauth state: %w", err)
	}
	return id.String(), nil
}

// ConsumeMCPOAuthState atomically marks the state with stateHash used and
// returns it. A state is returned at most once, and never after expiresAt. It
// returns ErrNotFound for an unknown, already used or expired state.
func (d *DB) ConsumeMCPOAuthState(ctx context.Context, stateHash string, now time.Time) (*MCPOAuthState, error) {
	p := d.dialect.Placeholder
	var st MCPOAuthState
	err := d.WithTx(ctx, func(q Querier) error {
		res, execErr := q.ExecContext(ctx,
			"UPDATE mcp_oauth_states SET used_at = "+p(1)+" WHERE state_hash = "+p(2)+" AND used_at IS NULL AND expires_at > "+p(3),
			FormatTimestamp(now), stateHash, FormatTimestamp(now))
		if execErr != nil {
			return translateError(execErr)
		}
		n, rowsErr := res.RowsAffected()
		if rowsErr != nil {
			return fmt.Errorf("rows affected: %w", rowsErr)
		}
		if n == 0 {
			return ErrNotFound
		}
		return q.QueryRowContext(ctx,
			"SELECT id, server_id, user_id, org_id, code_verifier_enc, redirect_path, expires_at FROM mcp_oauth_states WHERE state_hash = "+p(1),
			stateHash).Scan(&st.ID, &st.ServerID, &st.UserID, &st.OrgID, &st.CodeVerifierEnc, &st.RedirectPath, &st.ExpiresAt)
	})
	if err != nil {
		return nil, fmt.Errorf("consume mcp oauth state: %w", translateError(err))
	}
	return &st, nil
}

// PurgeMCPOAuthStates removes states that expired before cutoff or were used
// before cutoff and returns how many were removed.
func (d *DB) PurgeMCPOAuthStates(ctx context.Context, cutoff time.Time) (int64, error) {
	p := d.dialect.Placeholder
	res, err := d.sql.ExecContext(ctx,
		"DELETE FROM mcp_oauth_states WHERE expires_at <= "+p(1)+" OR (used_at IS NOT NULL AND used_at <= "+p(2)+")",
		FormatTimestamp(cutoff), FormatTimestamp(cutoff))
	if err != nil {
		return 0, fmt.Errorf("purge mcp oauth states: %w", translateError(err))
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("purge mcp oauth states rows affected: %w", err)
	}
	return n, nil
}

// MCPOAuthClient is a client registered with an authorization server through
// dynamic client registration for one MCP server.
type MCPOAuthClient struct {
	ID       string
	ServerID string
	Issuer   string
	ClientID string
	// ClientSecretEnc and RegistrationAccessTokenEnc are AES-256-GCM encrypted;
	// nil for public clients and servers that issue no registration token.
	ClientSecretEnc            *string
	RegistrationAccessTokenEnc *string
	// RedirectURI is the redirect URI the client was registered with. A
	// registration is reused only for sign-ins that send that very URI.
	RedirectURI string
}

// GetMCPOAuthClient returns the registered client of (serverID, issuer). It
// returns ErrNotFound when none is registered.
func (d *DB) GetMCPOAuthClient(ctx context.Context, serverID, issuer string) (*MCPOAuthClient, error) {
	p := d.dialect.Placeholder
	var c MCPOAuthClient
	err := d.sql.QueryRowContext(ctx,
		"SELECT id, server_id, issuer, client_id, client_secret_enc, registration_access_token_enc, redirect_uri FROM mcp_oauth_clients WHERE server_id = "+p(1)+" AND issuer = "+p(2),
		serverID, issuer).Scan(&c.ID, &c.ServerID, &c.Issuer, &c.ClientID, &c.ClientSecretEnc, &c.RegistrationAccessTokenEnc, &c.RedirectURI)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("get mcp oauth client: %w", ErrNotFound)
		}
		return nil, fmt.Errorf("get mcp oauth client: %w", translateError(err))
	}
	return &c, nil
}

// RollBackMCPOAuthClient undoes a registration made by a request whose server
// update then failed. It deletes exactly the row created (by row id and client
// id, as returned by the write itself) and only while no server has that client installed, so a registration in
// use is never removed, and restores previous, the row the registration
// replaced, when there was one and the server is not deleted.
func (d *DB) RollBackMCPOAuthClient(ctx context.Context, created MCPOAuthClient, previous *MCPOAuthClient) error {
	p := d.dialect.Placeholder
	err := d.WithTx(ctx, func(q Querier) error {
		// Lock order: the server row first, then the client row (see the lock
		// order above). The check that no server has the client installed is
		// made under that lock, so an update installing it cannot slip in
		// between.
		_, _, lockErr := d.lockServerGeneration(ctx, q, created.ServerID)
		if lockErr != nil && !errors.Is(lockErr, ErrNotFound) {
			return lockErr
		}
		live := lockErr == nil
		res, execErr := q.ExecContext(ctx,
			"DELETE FROM mcp_oauth_clients WHERE id = "+p(1)+" AND client_id = "+p(2)+
				" AND NOT EXISTS (SELECT 1 FROM mcp_servers s WHERE s.id = mcp_oauth_clients.server_id"+
				" AND s.deleted_at IS NULL AND s.oauth_client_id = mcp_oauth_clients.client_id)",
			created.ID, created.ClientID)
		if execErr != nil {
			return translateError(execErr)
		}
		n, rowsErr := res.RowsAffected()
		if rowsErr != nil {
			return fmt.Errorf("rows affected: %w", rowsErr)
		}
		// A deleted server gets nothing back.
		if n == 0 || previous == nil || !live {
			return nil
		}
		_, insertErr := q.ExecContext(ctx,
			"INSERT INTO mcp_oauth_clients (id, server_id, issuer, client_id, client_secret_enc, registration_access_token_enc, redirect_uri, created_at) VALUES ("+
				p(1)+", "+p(2)+", "+p(3)+", "+p(4)+", "+p(5)+", "+p(6)+", "+p(7)+", "+p(8)+")",
			previous.ID, previous.ServerID, previous.Issuer, previous.ClientID, previous.ClientSecretEnc,
			previous.RegistrationAccessTokenEnc, previous.RedirectURI, FormatTimestamp(time.Now()))
		return translateError(insertErr)
	})
	if err != nil {
		return fmt.Errorf("roll back mcp oauth client: %w", err)
	}
	return nil
}

// UpsertMCPOAuthClient stores the registered client of (ServerID, Issuer),
// replacing an earlier one, and returns the id of the row it wrote. The id and
// c.ClientID together name exactly this write, for RollBackMCPOAuthClient. It
// writes nothing and returns ErrNotFound for a deleted server.
func (d *DB) UpsertMCPOAuthClient(ctx context.Context, c MCPOAuthClient) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("upsert mcp oauth client: generate id: %w", err)
	}
	p := d.dialect.Placeholder
	query := "INSERT INTO mcp_oauth_clients (id, server_id, issuer, client_id, client_secret_enc, registration_access_token_enc, redirect_uri, created_at) VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", " + p(6) + ", " + p(7) + ", " + p(8) + ")" +
		" ON CONFLICT (server_id, issuer) DO UPDATE SET client_id = excluded.client_id, client_secret_enc = excluded.client_secret_enc," +
		" registration_access_token_enc = excluded.registration_access_token_enc, redirect_uri = excluded.redirect_uri" +
		" RETURNING id"
	var rowID string
	err = d.WithTx(ctx, func(q Querier) error {
		if _, _, lockErr := d.lockServerGeneration(ctx, q, c.ServerID); lockErr != nil {
			return lockErr
		}
		return translateError(q.QueryRowContext(ctx, query, id.String(), c.ServerID, c.Issuer, c.ClientID, c.ClientSecretEnc,
			c.RegistrationAccessTokenEnc, c.RedirectURI, FormatTimestamp(time.Now())).Scan(&rowID))
	})
	if err != nil {
		return "", fmt.Errorf("upsert mcp oauth client: %w", err)
	}
	return rowID, nil
}
