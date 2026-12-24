package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// mcpServerSelectColumns is the ordered column list used in all mcp_servers SELECT queries.
// It must match the scan order in scanMCPServer exactly.
const mcpServerSelectColumns = "id, name, alias, url, auth_type, auth_header, " +
	"auth_token_enc, org_id, team_id, is_active, created_by, source, code_mode_enabled, created_at, updated_at, deleted_at, " +
	"COALESCE(oauth_token_url, ''), COALESCE(oauth_client_id, ''), oauth_client_secret_enc, COALESCE(oauth_scopes, ''), protocol_version, owner_user_id, " +
	"oauth_client_mode, oauth_issuer, oauth_authorization_endpoint, oauth_resource, oauth_revocation_endpoint, oauth_generation, oauth_redirect_uri, oauth_scopes_from_discovery, oauth_client_registration"

// Client registration preferences stored in mcp_servers.oauth_client_registration.
const (
	// OAuthClientRegistrationAuto lets VoidLLM pick: a client ID metadata
	// document when the authorization server supports it and the document is
	// publicly reachable, otherwise dynamic registration.
	OAuthClientRegistrationAuto = "auto"
	// OAuthClientRegistrationCIMD requires a client ID metadata document.
	OAuthClientRegistrationCIMD = "cimd"
	// OAuthClientRegistrationDCR requires dynamic client registration.
	OAuthClientRegistrationDCR = "dcr"
)

// MCPServer represents an external MCP server record in the database.
type MCPServer struct {
	ID           string
	Name         string
	Alias        string
	URL          string
	AuthType     string  // "none", "bearer", "header", "oauth", or "oauth_user"
	AuthHeader   string  // header name used when AuthType is "header"
	AuthTokenEnc *string // AES-256-GCM encrypted token; nil when AuthType is "none"
	OrgID        *string // nil for global servers
	TeamID       *string // nil for global or org-scoped servers
	// OwnerUserID is set for personal (user-scoped) servers: the server is
	// visible to and manageable by this user only (org admins may list and
	// delete it). OrgID is the owner's org and TeamID is nil. Nil for
	// global, org and team servers.
	OwnerUserID *string
	IsActive    bool
	CreatedBy   *string
	// Source indicates how this server was registered: "api" for Admin API-created
	// servers, "yaml" for config-file-sourced servers, or "builtin" for the
	// built-in VoidLLM management server. Defaults to "api".
	Source string
	// CodeModeEnabled controls whether this server's tools are available in
	// Code Mode sandboxed execution. Default true.
	CodeModeEnabled bool
	CreatedAt       string
	UpdatedAt       string
	DeletedAt       *string

	// OAuth Client Credentials Flow fields. Only populated when AuthType is "oauth".
	OAuthTokenURL        string  `json:"oauth_token_url"`
	OAuthClientID        string  `json:"oauth_client_id"`
	OAuthClientSecretEnc *string `json:"-"` // AES-256-GCM encrypted; never returned in API
	OAuthScopes          string  `json:"oauth_scopes"`

	// ProtocolVersion is the MCP protocol era override for this upstream
	// server: "auto" (the default) means auto-detect via probeEra, any other
	// recognized revision string pins that era and skips detection. See
	// migration 0019_mcp_protocol_version and mcp.ResolvePinnedVersion.
	ProtocolVersion string `json:"protocol_version"`

	// Per-user OAuth (authorization code) fields. Only populated when AuthType
	// is "oauth_user". OAuthTokenURL, OAuthClientID, OAuthClientSecretEnc and
	// OAuthScopes are shared with the client credentials flow.
	//
	// OAuthClientMode is how VoidLLM identifies itself to the authorization
	// server: "manual" (client id and secret entered by an administrator),
	// "cimd" (client id metadata document) or "dcr" (dynamically registered).
	OAuthClientMode string
	// OAuthIssuer is the authorization server issuer identifier discovered for
	// the server.
	OAuthIssuer string
	// OAuthAuthorizationEndpoint is the discovered authorization endpoint.
	OAuthAuthorizationEndpoint string
	// OAuthResource is the RFC 8707 resource indicator sent with authorization
	// and token requests.
	OAuthResource string
	// OAuthRevocationEndpoint is the discovered RFC 7009 revocation endpoint;
	// empty when the authorization server publishes none.
	OAuthRevocationEndpoint string
	// OAuthRedirectURI is the redirect URI sign-ins send, as of the last
	// discovery. A client registered by hand is registered for this URI.
	OAuthRedirectURI string
	// OAuthScopesFromDiscovery is true when OAuthScopes came from the
	// authorization server's metadata and not from an administrator.
	OAuthScopesFromDiscovery bool
	// OAuthGeneration counts how often a change of the server's binding purged
	// its OAuth state. An authorization started under an older generation can
	// never complete.
	OAuthGeneration int64
	// OAuthClientRegistration is the administrator's preference for how VoidLLM
	// identifies itself when the client is chosen automatically: "auto",
	// "cimd" or "dcr". See the OAuthClientRegistration constants.
	OAuthClientRegistration string
}

// OAuthUserBinding is the set of server settings per-user tokens are bound to.
// A stored token is usable only while the server still has the binding it was
// issued for.
type OAuthUserBinding struct {
	Issuer    string
	TokenURL  string
	ClientID  string
	Resource  string
	ServerURL string
}

// OAuthUserBinding returns the binding the server currently has.
func (s *MCPServer) OAuthUserBinding() OAuthUserBinding {
	return OAuthUserBinding{
		Issuer:    s.OAuthIssuer,
		TokenURL:  s.OAuthTokenURL,
		ClientID:  s.OAuthClientID,
		Resource:  s.OAuthResource,
		ServerURL: s.URL,
	}
}

// IsPersonal reports whether the server is a personal (user-scoped) server.
func (s *MCPServer) IsPersonal() bool { return s.OwnerUserID != nil }

// UsableByUser is the single rule deciding whether the caller identified by
// userID and orgID may see or use the server. A shared server is always
// allowed here (its own access rules apply elsewhere). A personal server is
// allowed only for its owner, acting from the server's org; a caller without a
// user never matches.
func (s *MCPServer) UsableByUser(userID, orgID string) bool {
	if s.OwnerUserID == nil {
		return true
	}
	if userID == "" || s.OrgID == nil {
		return false
	}
	return *s.OwnerUserID == userID && *s.OrgID == orgID
}

// CreateMCPServerParams holds the input for creating an MCP server record.
type CreateMCPServerParams struct {
	Name         string
	Alias        string
	URL          string
	AuthType     string
	AuthHeader   string
	AuthTokenEnc *string
	// ID, when non-empty, is used as the row ID instead of a freshly generated
	// one. Callers that encrypt credentials with the row ID as AAD generate the
	// ID first so the row is inserted together with its credentials.
	ID     string
	OrgID  *string // nil for global servers
	TeamID *string // nil for global or org-scoped servers
	// OwnerUserID, when non-nil, creates a personal server owned by that
	// user. OrgID must then be the owner's org and TeamID must be nil;
	// CreateMCPServer verifies that the user exists and is a member of OrgID
	// and returns ErrInvalidOwner otherwise.
	OwnerUserID *string
	CreatedBy   string
	// Source is "yaml" for config-file-sourced servers or "api" for Admin
	// API-created servers. Defaults to "api" when empty.
	Source string
	// CodeModeEnabled controls whether this server's tools are available in
	// Code Mode sandboxed execution. Defaults to true when nil.
	CodeModeEnabled *bool

	// OAuth Client Credentials Flow fields. Only used when AuthType is "oauth".
	OAuthTokenURL        string
	OAuthClientID        string
	OAuthClientSecretEnc *string
	OAuthScopes          string

	// ProtocolVersion pins the MCP protocol era for this server; "auto" (or
	// empty, which is normalized to "auto") probes it instead. See
	// MCPServer.ProtocolVersion.
	ProtocolVersion string

	// Per-user OAuth fields. Only used when AuthType is "oauth_user". See the
	// identically named MCPServer fields.
	OAuthClientMode            string
	OAuthIssuer                string
	OAuthAuthorizationEndpoint string
	OAuthResource              string
	OAuthRevocationEndpoint    string
	OAuthRedirectURI           string
	OAuthScopesFromDiscovery   bool
	// OAuthClientRegistration is the client registration preference; empty is
	// stored as "auto".
	OAuthClientRegistration string
}

// UpdateRequirement is the state of a server a conditional update was prepared
// against.
type UpdateRequirement struct {
	OAuthGeneration int64
	AuthType        string
	URL             string
}

// UpdateMCPServerParams holds optional fields for updating an MCP server.
// A nil pointer means the field is not changed.
type UpdateMCPServerParams struct {
	Name         *string
	Alias        *string
	URL          *string
	AuthType     *string
	AuthHeader   *string
	AuthTokenEnc *string
	// IsActive, when non-nil, sets the is_active flag. Use the dedicated
	// ActivateMCPServer / DeactivateMCPServer helpers where possible.
	IsActive *bool
	// CodeModeEnabled, when non-nil, sets the code_mode_enabled flag.
	CodeModeEnabled *bool

	// OAuth Client Credentials Flow fields. Only applied when non-nil.
	OAuthTokenURL        *string
	OAuthClientID        *string
	OAuthClientSecretEnc *string
	OAuthScopes          *string

	// ProtocolVersion, when non-nil, sets the protocol_version override. See
	// MCPServer.ProtocolVersion.
	ProtocolVersion *string

	// Per-user OAuth fields. Only applied when non-nil. See the identically
	// named MCPServer fields. A change to any field of the server's
	// OAuthUserBinding deletes the stored per-user tokens and registered
	// clients of the server in the same transaction as the update.
	OAuthClientMode            *string
	OAuthIssuer                *string
	OAuthAuthorizationEndpoint *string
	OAuthResource              *string
	OAuthRevocationEndpoint    *string
	OAuthRedirectURI           *string
	OAuthScopesFromDiscovery   *bool
	OAuthClientRegistration    *string

	// Require, when non-nil, makes the update conditional: it applies only
	// while the row still has the generation, auth type and url the caller read.
	// Otherwise nothing is written and ErrServerChanged is returned. The check
	// is part of the update statement itself.
	Require *UpdateRequirement

	// KeepOAuthClients exempts the server's registered OAuth clients from the
	// purge a binding change performs. It is set when the update installs the
	// client id of a registration that was just made, so the registration is
	// not deleted by the change it caused.
	KeepOAuthClients bool

	// ExpectedURL and ExpectedOAuthTokenURL carry the destination the caller
	// validated before writing. A credential written without changing the
	// url (auth token or client secret) is applied only while the row still
	// has ExpectedURL; a client secret written without changing the token url
	// additionally requires ExpectedOAuthTokenURL. When the row has moved on,
	// the update is rejected with ErrDestinationChanged and nothing is written.
	// Both are ignored for updates that do not write such a credential.
	ExpectedURL           *string
	ExpectedOAuthTokenURL *string
	// ExpectedAuthType is the auth type the caller validated the credential
	// against. A credential written without changing the auth type applies
	// only while the row still has it.
	ExpectedAuthType *string
}

// CreateMCPServer inserts a new MCP server record and returns the persisted row.
// It returns ErrConflict if a server with the same (org_id, team_id, owner_user_id, alias) combination already exists,
// ErrInvalidOwner if params.OwnerUserID is set but the owner is not an active member of params.OrgID (or TeamID is set),
// ErrPersonalServersDisabled if the org has switched personal servers off,
// ErrNotFound if params.OrgID names no live org or params.TeamID no live team,
// and ErrInvalidProtocolVersion if params.ProtocolVersion is neither "auto"/empty nor a recognized MCP revision.
func (d *DB) CreateMCPServer(ctx context.Context, params CreateMCPServerParams) (*MCPServer, error) {
	if !mcp.ValidOrAuto(params.ProtocolVersion) {
		return nil, fmt.Errorf("create mcp server: protocol_version %q: %w", params.ProtocolVersion, ErrInvalidProtocolVersion)
	}

	idStr := params.ID
	if idStr == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, fmt.Errorf("create mcp server: generate id: %w", err)
		}
		idStr = id.String()
	}

	source := params.Source
	if source == "" {
		source = "api"
	}

	codeModeEnabled := 1
	if params.CodeModeEnabled != nil && !*params.CodeModeEnabled {
		codeModeEnabled = 0
	}

	protocolVersion := params.ProtocolVersion
	if protocolVersion == "" {
		protocolVersion = mcp.VersionAuto
	}

	clientRegistration := params.OAuthClientRegistration
	if clientRegistration == "" {
		clientRegistration = OAuthClientRegistrationAuto
	}

	p := d.dialect.Placeholder
	insertQuery := "INSERT INTO mcp_servers " +
		"(id, name, alias, url, auth_type, auth_header, auth_token_enc, " +
		"org_id, team_id, is_active, created_by, source, code_mode_enabled, " +
		"oauth_token_url, oauth_client_id, oauth_client_secret_enc, oauth_scopes, protocol_version, owner_user_id, " +
		"oauth_client_mode, oauth_issuer, oauth_authorization_endpoint, oauth_resource, oauth_revocation_endpoint, oauth_redirect_uri, oauth_scopes_from_discovery, oauth_client_registration, " +
		"created_at, updated_at) " +
		"VALUES (" +
		p(1) + ", " + p(2) + ", " + p(3) + ", " + p(4) + ", " + p(5) + ", " +
		p(6) + ", " + p(7) + ", " +
		p(8) + ", " + p(9) + ", " +
		"1, " + p(10) + ", " + p(11) + ", " + p(12) + ", " +
		p(13) + ", " + p(14) + ", " + p(15) + ", " + p(16) + ", " + p(17) + ", " + p(18) + ", " +
		p(19) + ", " + p(20) + ", " + p(21) + ", " + p(22) + ", " + p(23) + ", " + p(24) + ", " + p(25) + ", " + p(26) + ", " +
		"CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)"

	selectQuery := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var createdBy any
	if params.CreatedBy != "" {
		createdBy = params.CreatedBy
	}

	var server *MCPServer
	err := d.WithTx(ctx, func(q Querier) error {
		// Org, then team, then owner: see the lock order in mcp_user_oauth.go.
		if params.OrgID != nil {
			if orgErr := d.lockLiveParent(ctx, q, "organizations", *params.OrgID); orgErr != nil {
				return orgErr
			}
		}
		if params.TeamID != nil {
			if teamErr := d.lockLiveParent(ctx, q, "teams", *params.TeamID); teamErr != nil {
				return teamErr
			}
		}
		if params.OwnerUserID != nil {
			if ownerErr := d.verifyMCPServerOwner(ctx, q, params); ownerErr != nil {
				return ownerErr
			}
		}
		_, execErr := q.ExecContext(ctx, insertQuery,
			idStr,
			params.Name,
			params.Alias,
			params.URL,
			params.AuthType,
			params.AuthHeader,
			params.AuthTokenEnc,
			params.OrgID,
			params.TeamID,
			createdBy,
			source,
			codeModeEnabled,
			params.OAuthTokenURL,
			params.OAuthClientID,
			params.OAuthClientSecretEnc,
			params.OAuthScopes,
			protocolVersion,
			params.OwnerUserID,
			params.OAuthClientMode,
			params.OAuthIssuer,
			params.OAuthAuthorizationEndpoint,
			params.OAuthResource,
			params.OAuthRevocationEndpoint,
			params.OAuthRedirectURI,
			boolToInt(params.OAuthScopesFromDiscovery),
			clientRegistration,
		)
		if execErr != nil {
			return translateError(execErr)
		}

		row := q.QueryRowContext(ctx, selectQuery, idStr)
		var scanErr error
		server, scanErr = scanMCPServer(row)
		return scanErr
	})
	if err != nil {
		return nil, fmt.Errorf("create mcp server: %w", err)
	}
	return server, nil
}

// lockLiveParent runs inside the creating transaction and returns ErrNotFound
// if the row id of table ("organizations" or "teams") does not exist or has
// been deleted. On PostgreSQL the row is locked FOR SHARE, which conflicts with
// the update that soft-deletes it (the key share lock of the foreign key does
// not): a deletion either completes first, and this create fails, or waits for
// this create to commit and then removes the new server.
func (d *DB) lockLiveParent(ctx context.Context, q Querier, table, id string) error {
	query := "SELECT 1 FROM " + table + " WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"
	if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
		query += " FOR SHARE"
	}
	var one int
	if err := q.QueryRowContext(ctx, query, id).Scan(&one); err != nil {
		return fmt.Errorf("verify %s %s: %w", table, id, translateError(err))
	}
	return nil
}

// verifyMCPServerOwner runs inside the creating transaction. It checks that
// the org still allows personal servers and that the owner exists, is not
// soft-deleted, and is a member of the server's org. A personal server carries
// no team. On PostgreSQL the user and membership rows are locked FOR SHARE until the
// transaction ends, so a concurrent membership removal or user deletion either
// completes first (and this create fails) or waits for this create to commit
// and then deactivates the new server (see deletePersonalMCPServers).
func (d *DB) verifyMCPServerOwner(ctx context.Context, q Querier, params CreateMCPServerParams) error {
	if params.OrgID == nil || params.TeamID != nil {
		return fmt.Errorf("owner %s: personal server needs an org and no team: %w", *params.OwnerUserID, ErrInvalidOwner)
	}
	p := d.dialect.Placeholder

	var enabled int
	err := q.QueryRowContext(ctx,
		"SELECT mcp_personal_servers_enabled FROM organizations WHERE id = "+p(1)+" AND deleted_at IS NULL",
		*params.OrgID).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("org %s: %w", *params.OrgID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("read org flag %s: %w", *params.OrgID, err)
	}
	if enabled != 1 {
		return fmt.Errorf("org %s: %w", *params.OrgID, ErrPersonalServersDisabled)
	}

	err = d.lockSharedUser(ctx, q, *params.OwnerUserID)
	if err == nil {
		_, err = d.lockLiveMembership(ctx, q, *params.OwnerUserID, *params.OrgID)
	}
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("owner %s is not a member of org %s: %w", *params.OwnerUserID, *params.OrgID, ErrInvalidOwner)
	}
	if err != nil {
		return fmt.Errorf("verify owner %s: %w", *params.OwnerUserID, err)
	}
	return nil
}

// deleteOrgMCPServers removes every MCP server of orgID (org, team and
// personal) using q, in the transaction that deletes the org, and returns the
// removed servers as they were before. Credentials, tokens, pending states and
// registered clients of servers of the org that were deleted earlier go as
// well, and so do sign-ins started from the org for a global server.
func (d *DB) deleteOrgMCPServers(ctx context.Context, q Querier, orgID string) ([]MCPServer, error) {
	where := "org_id = " + d.dialect.Placeholder(1)
	// Also the servers of other orgs, and global ones, that sign-ins started
	// from this org wait on: two org deletions whose sign-ins cross would
	// otherwise delete each other's state rows in opposite orders.
	lockWhere := where + " OR id IN (SELECT server_id FROM mcp_oauth_states WHERE org_id = " + d.dialect.Placeholder(2) + ")"
	servers, err := d.deleteMCPServers(ctx, q, lockWhere, []any{orgID, orgID}, where, []any{orgID})
	if err != nil {
		return nil, err
	}
	for _, table := range []string{"mcp_user_tokens", "mcp_oauth_states", "mcp_oauth_clients", "mcp_server_tools"} {
		if _, err := q.ExecContext(ctx,
			"DELETE FROM "+table+" WHERE server_id IN (SELECT id FROM mcp_servers WHERE "+where+")", orgID); err != nil {
			return nil, fmt.Errorf("delete %s of org %s: %w", table, orgID, translateError(err))
		}
	}
	if _, err := q.ExecContext(ctx,
		"UPDATE mcp_servers SET auth_token_enc = NULL, oauth_client_secret_enc = NULL WHERE "+where, orgID); err != nil {
		return nil, fmt.Errorf("clear mcp server credentials of org %s: %w", orgID, translateError(err))
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM mcp_oauth_states WHERE org_id = "+d.dialect.Placeholder(1), orgID); err != nil {
		return nil, fmt.Errorf("delete mcp oauth states of org %s: %w", orgID, translateError(err))
	}
	return servers, nil
}

// deleteMCPServers is the one path that removes all servers of a scope, using q
// in the transaction that removes the scope itself. where (with args) selects
// the servers to delete. lockWhere (with lockArgs) selects every server the
// transaction touches, which may be more than it deletes. It returns the
// deleted servers as they were before, ordered by id, so the caller can refresh
// its caches.
func (d *DB) deleteMCPServers(ctx context.Context, q Querier, lockWhere string, lockArgs []any, where string, args []any) ([]MCPServer, error) {
	// Every server this cleanup touches is locked first, in id order.
	if err := d.lockServersOrdered(ctx, q, lockWhere, lockArgs...); err != nil {
		return nil, err
	}
	servers, err := queryMCPServers(ctx, q, "select mcp servers to delete",
		"SELECT "+mcpServerSelectColumns+" FROM mcp_servers WHERE "+where+" AND deleted_at IS NULL ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	for i := range servers {
		if err := d.deleteMCPServer(ctx, q, servers[i].ID); err != nil {
			return nil, fmt.Errorf("delete mcp server %s: %w", servers[i].ID, err)
		}
	}
	return servers, nil
}

// lockServersOrdered locks, FOR UPDATE on PostgreSQL, every server row matching
// where (a condition over mcp_servers with args), in id order. Every cleanup
// path takes all the server locks it needs in this one statement before it
// changes anything, so two of them can never wait for each other's servers in
// opposite orders. It is a no-op elsewhere.
func (d *DB) lockServersOrdered(ctx context.Context, q Querier, where string, args ...any) error {
	if _, isPostgres := d.dialect.(PostgresDialect); !isPostgres {
		return nil
	}
	rows, err := q.QueryContext(ctx, "SELECT id FROM mcp_servers WHERE "+where+" ORDER BY id FOR UPDATE", args...)
	if err != nil {
		return fmt.Errorf("lock mcp servers: %w", translateError(err))
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
	}
	return rows.Err()
}

// deletePersonalMCPServers soft-deletes the personal servers owned by userID,
// limited to orgID when it is non-empty, using q so callers run it in the same
// transaction that removes the membership or deletes the user. A personal
// server never outlives its owner's membership: it is gone before the removal
// commits. It returns the removed servers as they were before, for the caller's
// caches and audit entries.
func (d *DB) deletePersonalMCPServers(ctx context.Context, q Querier, userID, orgID string) ([]MCPServer, error) {
	p := d.dialect.Placeholder
	// A membership removal affects every server of the org, a user deletion the
	// user's servers and the servers their tokens belong to. Both also delete
	// pending states, so the servers of those are locked too.
	lockWhere := "owner_user_id = " + p(1) + " OR id IN (SELECT server_id FROM mcp_user_tokens WHERE user_id = " + p(2) + ")" +
		" OR id IN (SELECT server_id FROM mcp_oauth_states WHERE user_id = " + p(3) + ")"
	lockArgs := []any{userID, userID, userID}
	where := "owner_user_id = " + p(1)
	args := []any{userID}
	if orgID != "" {
		lockWhere = "org_id = " + p(1) + " OR owner_user_id = " + p(2) +
			" OR id IN (SELECT server_id FROM mcp_oauth_states WHERE user_id = " + p(3) + " AND org_id = " + p(4) + ")"
		lockArgs = []any{orgID, userID, userID, orgID}
		where += " AND org_id = " + p(2)
		args = append(args, orgID)
	}
	servers, err := d.deleteMCPServers(ctx, q, lockWhere, lockArgs, where, args)
	if err != nil {
		return nil, fmt.Errorf("delete personal mcp servers of user %s: %w", userID, err)
	}

	// The user's per-user OAuth tokens and pending states end with the
	// membership (limited to the org's servers) or with the user. The servers
	// were locked above (see the lock order in mcp_user_oauth.go).
	tokenQuery := "DELETE FROM mcp_user_tokens WHERE user_id = " + p(1)
	stateQuery := "DELETE FROM mcp_oauth_states WHERE user_id = " + p(1)
	tokenArgs := []any{userID}
	if orgID != "" {
		scope := " AND server_id IN (SELECT id FROM mcp_servers WHERE org_id = " + p(2) + ")"
		tokenQuery += scope
		tokenArgs = append(tokenArgs, orgID)
	}
	stateArgs := []any{userID}
	if orgID != "" {
		// Also sign-ins started from this org for a global server.
		stateQuery += " AND (org_id = " + p(2) + " OR server_id IN (SELECT id FROM mcp_servers WHERE org_id = " + p(3) + "))"
		stateArgs = append(stateArgs, orgID, orgID)
	}
	if _, err := q.ExecContext(ctx, tokenQuery, tokenArgs...); err != nil {
		return nil, fmt.Errorf("delete mcp user tokens of user %s: %w", userID, translateError(err))
	}
	if _, err := q.ExecContext(ctx, stateQuery, stateArgs...); err != nil {
		return nil, fmt.Errorf("delete mcp oauth states of user %s: %w", userID, translateError(err))
	}
	return servers, nil
}

// mcpServerScopeLive is the condition that drops servers whose org or team has
// been deleted. Deleting either removes its servers, so it only matters for
// rows left active by earlier versions.
const mcpServerScopeLive = "(org_id IS NULL OR org_id IN (SELECT id FROM organizations WHERE deleted_at IS NULL))" +
	" AND (team_id IS NULL OR team_id IN (SELECT id FROM teams WHERE deleted_at IS NULL))"

// GetMCPServer retrieves an active MCP server by its ID.
// It returns ErrNotFound if the server does not exist, has been soft-deleted or
// belongs to a deleted org or team.
func (d *DB) GetMCPServer(ctx context.Context, id string) (*MCPServer, error) {
	query := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL" +
		" AND " + mcpServerScopeLive

	row := d.sql.QueryRowContext(ctx, query, id)
	server, err := scanMCPServer(row)
	if err != nil {
		return nil, fmt.Errorf("get mcp server %s: %w", id, translateError(err))
	}
	return server, nil
}

// GetMCPServerByAlias retrieves a global active MCP server (org_id IS NULL,
// team_id IS NULL) by its alias. It returns ErrNotFound if no such server
// exists, has been soft-deleted, or is inactive.
//
// Use GetMCPServerByAliasScoped for scope-aware resolution in the proxy path.
func (d *DB) GetMCPServerByAlias(ctx context.Context, alias string) (*MCPServer, error) {
	p := d.dialect.Placeholder
	query := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers WHERE alias = " + p(1) +
		" AND is_active = 1 AND deleted_at IS NULL" +
		" AND org_id IS NULL AND team_id IS NULL AND owner_user_id IS NULL"

	row := d.sql.QueryRowContext(ctx, query, alias)
	server, err := scanMCPServer(row)
	if err != nil {
		return nil, fmt.Errorf("get mcp server by alias %q: %w", alias, translateError(err))
	}
	return server, nil
}

// GetMCPServerByAliasScoped resolves an active MCP server by alias using
// scope priority: personal (highest, only for userID) → team-scoped →
// org-scoped → global (lowest). orgID, teamID and userID may each be empty
// string to indicate absence of that scope. Another user's personal server is
// never returned. It returns ErrNotFound if no matching server exists.
func (d *DB) GetMCPServerByAliasScoped(ctx context.Context, alias, orgID, teamID, userID string) (*MCPServer, error) {
	p := d.dialect.Placeholder
	query := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers" +
		" WHERE alias = " + p(1) + " AND deleted_at IS NULL AND is_active = 1" +
		" AND " + mcpServerScopeLive +
		" AND (" +
		"(team_id = " + p(2) + " AND org_id = " + p(3) + ")" +
		" OR (team_id IS NULL AND org_id = " + p(4) + " AND (owner_user_id IS NULL OR owner_user_id = " + p(5) + "))" +
		" OR (team_id IS NULL AND org_id IS NULL)" +
		")" +
		" ORDER BY" +
		" CASE WHEN owner_user_id IS NOT NULL THEN 0" +
		"      WHEN team_id IS NOT NULL THEN 1" +
		"      WHEN org_id IS NOT NULL THEN 2" +
		"      ELSE 3" +
		" END" +
		" LIMIT 1"

	// Use nil args for absent IDs; the SQL comparisons handle IS NULL
	// separately, so a NULL argument never matches an equality clause.
	var teamArg, orgArg, userArg any
	if teamID != "" {
		teamArg = teamID
	}
	if orgID != "" {
		orgArg = orgID
	}
	if userID != "" {
		userArg = userID
	}

	row := d.sql.QueryRowContext(ctx, query, alias, teamArg, orgArg, orgArg, userArg)
	server, err := scanMCPServer(row)
	if err != nil {
		return nil, fmt.Errorf("get mcp server by alias scoped: %w", translateError(err))
	}
	return server, nil
}

// ListMCPServers returns all active, non-deleted global MCP servers
// (org_id IS NULL, team_id IS NULL) ordered by alias ascending.
// Intended for system_admin use only.
func (d *DB) ListMCPServers(ctx context.Context) ([]MCPServer, error) {
	query := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers" +
		" WHERE is_active = 1 AND deleted_at IS NULL" +
		" AND org_id IS NULL AND team_id IS NULL AND owner_user_id IS NULL" +
		" ORDER BY alias ASC"

	rows, err := d.sql.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("list mcp servers query: %w", err)
	}
	defer rows.Close()

	var servers []MCPServer
	for rows.Next() {
		s, scanErr := scanMCPServer(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("list mcp servers scan: %w", scanErr)
		}
		servers = append(servers, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list mcp servers rows: %w", err)
	}

	return servers, nil
}

// ListMCPServersByOrg returns all active, non-deleted MCP servers visible to
// the given org: org-scoped servers for that org, all global servers, and the
// personal servers owned by userID (never another user's). userID may be empty
// for callers without a user (service account and team keys), which then see
// no personal server. Results are ordered by alias ascending.
func (d *DB) ListMCPServersByOrg(ctx context.Context, orgID, userID string) ([]MCPServer, error) {
	p := d.dialect.Placeholder
	query := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers" +
		" WHERE deleted_at IS NULL AND is_active = 1" +
		" AND " + mcpServerScopeLive +
		" AND (org_id = " + p(1) + " OR org_id IS NULL)" +
		" AND team_id IS NULL" +
		" AND (owner_user_id IS NULL OR owner_user_id = " + p(2) + ")" +
		" ORDER BY alias ASC"

	rows, err := d.sql.QueryContext(ctx, query, orgID, nullableArg(userID))
	if err != nil {
		return nil, fmt.Errorf("list mcp servers by org query: %w", err)
	}
	defer rows.Close()

	var servers []MCPServer
	for rows.Next() {
		s, scanErr := scanMCPServer(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("list mcp servers by org scan: %w", scanErr)
		}
		servers = append(servers, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list mcp servers by org rows: %w", err)
	}

	return servers, nil
}

// ListMCPServersByTeam returns all active, non-deleted MCP servers visible to
// the given team: team-scoped, org-scoped (for the team's org), global, and
// the personal servers owned by userID (never another user's). userID may be
// empty for callers without a user. Results are ordered by alias ascending.
func (d *DB) ListMCPServersByTeam(ctx context.Context, teamID, orgID, userID string) ([]MCPServer, error) {
	p := d.dialect.Placeholder
	query := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers" +
		" WHERE deleted_at IS NULL AND is_active = 1" +
		" AND " + mcpServerScopeLive +
		" AND (" +
		"(team_id = " + p(1) + " AND org_id = " + p(2) + ")" +
		" OR (team_id IS NULL AND org_id = " + p(3) + " AND (owner_user_id IS NULL OR owner_user_id = " + p(4) + "))" +
		" OR (team_id IS NULL AND org_id IS NULL)" +
		")" +
		" ORDER BY alias ASC"

	rows, err := d.sql.QueryContext(ctx, query, teamID, orgID, orgID, nullableArg(userID))
	if err != nil {
		return nil, fmt.Errorf("list mcp servers by team query: %w", err)
	}
	defer rows.Close()

	var servers []MCPServer
	for rows.Next() {
		s, scanErr := scanMCPServer(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("list mcp servers by team scan: %w", scanErr)
		}
		servers = append(servers, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list mcp servers by team rows: %w", err)
	}

	return servers, nil
}

// ListMCPServersByOwner returns the personal servers owned by userID within
// orgID, including inactive ones so the owner can manage them. Results are
// ordered by alias ascending.
func (d *DB) ListMCPServersByOwner(ctx context.Context, userID, orgID string) ([]MCPServer, error) {
	p := d.dialect.Placeholder
	query := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers" +
		" WHERE deleted_at IS NULL AND owner_user_id = " + p(1) + " AND org_id = " + p(2) +
		" AND " + mcpServerScopeLive +
		" ORDER BY alias ASC"
	return queryMCPServers(ctx, d.sql, "list mcp servers by owner", query, userID, orgID)
}

// PersonalMCPServer is a personal MCP server together with its owner's
// contact details, for the org-admin offboarding view.
type PersonalMCPServer struct {
	MCPServer
	// OwnerEmail and OwnerName are empty when the owner row no longer exists.
	OwnerEmail string
	OwnerName  string
}

// ListPersonalMCPServersByOrg returns every personal server in orgID,
// including inactive ones, for org administrators who offboard a user. Each
// row carries the owner's email and display name, resolved with a single JOIN.
// The rows never expose credentials to API callers; only metadata is
// serialized. Results are ordered by alias ascending.
func (d *DB) ListPersonalMCPServersByOrg(ctx context.Context, orgID string) ([]PersonalMCPServer, error) {
	query := "SELECT m.*, COALESCE(u.email, ''), COALESCE(u.display_name, '')" +
		" FROM (SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers" +
		" WHERE deleted_at IS NULL AND owner_user_id IS NOT NULL AND org_id = " + d.dialect.Placeholder(1) +
		" AND " + mcpServerScopeLive + ") m" +
		" LEFT JOIN users u ON u.id = m.owner_user_id" +
		" ORDER BY m.alias ASC"
	rows, err := d.sql.QueryContext(ctx, query, orgID)
	if err != nil {
		return nil, fmt.Errorf("list personal mcp servers by org query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var servers []PersonalMCPServer
	for rows.Next() {
		var ps PersonalMCPServer
		s, scanErr := scanMCPServer(extraColumnScanner{rows: rows, extra: []any{&ps.OwnerEmail, &ps.OwnerName}})
		if scanErr != nil {
			return nil, fmt.Errorf("list personal mcp servers by org scan: %w", scanErr)
		}
		ps.MCPServer = *s
		servers = append(servers, ps)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list personal mcp servers by org rows: %w", err)
	}
	return servers, nil
}

// extraColumnScanner scans the MCP server columns followed by extra trailing
// destinations, so scanMCPServer can be reused for joined queries.
type extraColumnScanner struct {
	rows  interface{ Scan(...any) error }
	extra []any
}

// Scan implements the scanner interface expected by scanMCPServer.
func (e extraColumnScanner) Scan(dest ...any) error {
	return e.rows.Scan(append(dest, e.extra...)...)
}

// queryMCPServers runs query on q and scans every row into an MCPServer. op
// names the calling operation in error messages.
func queryMCPServers(ctx context.Context, q Querier, op, query string, args ...any) ([]MCPServer, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s query: %w", op, err)
	}
	defer func() { _ = rows.Close() }()

	var servers []MCPServer
	for rows.Next() {
		s, scanErr := scanMCPServer(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("%s scan: %w", op, scanErr)
		}
		servers = append(servers, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s rows: %w", op, err)
	}
	return servers, nil
}

// nullableArg returns nil for the empty string and v otherwise, so an absent
// identifier binds as SQL NULL and never matches an equality comparison.
func nullableArg(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// UpdateMCPServer applies a partial update to an active MCP server.
// Only non-nil fields in params are written. If all fields are nil the record
// is returned unchanged without issuing an UPDATE.
// It returns ErrNotFound if the server does not exist or has been soft-deleted,
// ErrConflict if the new alias collides with an existing server in the same scope,
// and ErrInvalidProtocolVersion if params.ProtocolVersion is non-nil and neither
// "auto"/empty nor a recognized MCP revision.
func (d *DB) UpdateMCPServer(ctx context.Context, id string, params UpdateMCPServerParams) (*MCPServer, error) {
	if params.ProtocolVersion != nil && !mcp.ValidOrAuto(*params.ProtocolVersion) {
		return nil, fmt.Errorf("update mcp server %s: protocol_version %q: %w", id, *params.ProtocolVersion, ErrInvalidProtocolVersion)
	}

	p := d.dialect.Placeholder
	argN := 1
	var setClauses []string
	var args []any

	if params.Name != nil {
		setClauses = append(setClauses, "name = "+p(argN))
		args = append(args, *params.Name)
		argN++
	}
	if params.Alias != nil {
		setClauses = append(setClauses, "alias = "+p(argN))
		args = append(args, *params.Alias)
		argN++
	}
	if params.URL != nil {
		setClauses = append(setClauses, "url = "+p(argN))
		args = append(args, *params.URL)
		argN++
	}
	if params.AuthType != nil {
		setClauses = append(setClauses, "auth_type = "+p(argN))
		args = append(args, *params.AuthType)
		argN++
	}
	if params.AuthHeader != nil {
		setClauses = append(setClauses, "auth_header = "+p(argN))
		args = append(args, *params.AuthHeader)
		argN++
	}
	if params.AuthTokenEnc != nil {
		setClauses = append(setClauses, "auth_token_enc = "+p(argN))
		args = append(args, *params.AuthTokenEnc)
		argN++
	}
	if params.IsActive != nil {
		val := 0
		if *params.IsActive {
			val = 1
		}
		setClauses = append(setClauses, "is_active = "+p(argN))
		args = append(args, val)
		argN++
	}
	if params.CodeModeEnabled != nil {
		val := 0
		if *params.CodeModeEnabled {
			val = 1
		}
		setClauses = append(setClauses, "code_mode_enabled = "+p(argN))
		args = append(args, val)
		argN++
	}
	if params.OAuthTokenURL != nil {
		setClauses = append(setClauses, "oauth_token_url = "+p(argN))
		args = append(args, *params.OAuthTokenURL)
		argN++
	}
	if params.OAuthClientID != nil {
		setClauses = append(setClauses, "oauth_client_id = "+p(argN))
		args = append(args, *params.OAuthClientID)
		argN++
	}
	if params.OAuthClientSecretEnc != nil {
		setClauses = append(setClauses, "oauth_client_secret_enc = "+p(argN))
		args = append(args, *params.OAuthClientSecretEnc)
		argN++
	}
	if params.OAuthScopes != nil {
		setClauses = append(setClauses, "oauth_scopes = "+p(argN))
		args = append(args, *params.OAuthScopes)
		argN++
	}
	if params.OAuthScopesFromDiscovery != nil {
		setClauses = append(setClauses, "oauth_scopes_from_discovery = "+p(argN))
		args = append(args, boolToInt(*params.OAuthScopesFromDiscovery))
		argN++
	}
	if params.ProtocolVersion != nil {
		setClauses = append(setClauses, "protocol_version = "+p(argN))
		args = append(args, *params.ProtocolVersion)
		argN++
	}
	for _, col := range []struct {
		name  string
		value *string
	}{
		{"oauth_client_mode", params.OAuthClientMode},
		{"oauth_issuer", params.OAuthIssuer},
		{"oauth_authorization_endpoint", params.OAuthAuthorizationEndpoint},
		{"oauth_resource", params.OAuthResource},
		{"oauth_revocation_endpoint", params.OAuthRevocationEndpoint},
		{"oauth_redirect_uri", params.OAuthRedirectURI},
		{"oauth_client_registration", params.OAuthClientRegistration},
	} {
		if col.value != nil {
			setClauses = append(setClauses, col.name+" = "+p(argN))
			args = append(args, *col.value)
			argN++
		}
	}

	if len(setClauses) == 0 {
		return d.GetMCPServer(ctx, id)
	}

	// Stored credentials are bound to the destination they were saved for.
	// When the update moves the server to a different URL, or moves the OAuth
	// token endpoint, any credential not re-supplied in the same update is
	// cleared. The comparison is evaluated against the current row inside the
	// UPDATE statement itself, so no read-then-write window exists.
	leavesTokenAuth := params.AuthType != nil && *params.AuthType != "bearer" && *params.AuthType != "header"
	leavesOAuth := params.AuthType != nil && *params.AuthType != "oauth" && *params.AuthType != "oauth_user"
	switch {
	case params.AuthTokenEnc != nil:
	case leavesTokenAuth:
		setClauses = append(setClauses, "auth_token_enc = NULL")
	case params.URL != nil:
		setClauses = append(setClauses,
			"auth_token_enc = CASE WHEN url <> "+p(argN)+" THEN NULL ELSE auth_token_enc END")
		args = append(args, *params.URL)
		argN++
	}
	if params.OAuthClientSecretEnc == nil && leavesOAuth {
		setClauses = append(setClauses, "oauth_client_secret_enc = NULL")
	} else if params.OAuthClientSecretEnc == nil {
		var conds []string
		if params.URL != nil {
			conds = append(conds, "url <> "+p(argN))
			args = append(args, *params.URL)
			argN++
		}
		if params.OAuthTokenURL != nil {
			conds = append(conds, "COALESCE(oauth_token_url, '') <> "+p(argN))
			args = append(args, *params.OAuthTokenURL)
			argN++
		}
		if len(conds) > 0 {
			setClauses = append(setClauses,
				"oauth_client_secret_enc = CASE WHEN "+strings.Join(conds, " OR ")+" THEN NULL ELSE oauth_client_secret_enc END")
		}
	}

	setClauses = append(setClauses, "updated_at = CURRENT_TIMESTAMP")

	updateQuery := "UPDATE mcp_servers SET " + strings.Join(setClauses, ", ") +
		" WHERE id = " + p(argN) + " AND deleted_at IS NULL"
	args = append(args, id)
	argN++

	// A credential written without moving the destination must still target
	// the destination the caller validated.
	guarded := false
	if params.ExpectedURL != nil && params.URL == nil &&
		(params.AuthTokenEnc != nil || params.OAuthClientSecretEnc != nil) {
		updateQuery += " AND url = " + p(argN)
		args = append(args, *params.ExpectedURL)
		argN++
		guarded = true
	}
	if params.ExpectedAuthType != nil && params.AuthType == nil &&
		(params.AuthTokenEnc != nil || params.OAuthClientSecretEnc != nil) {
		updateQuery += " AND auth_type = " + p(argN)
		args = append(args, *params.ExpectedAuthType)
		argN++
		guarded = true
	}
	if params.ExpectedOAuthTokenURL != nil && params.OAuthTokenURL == nil && params.OAuthClientSecretEnc != nil {
		updateQuery += " AND COALESCE(oauth_token_url, '') = " + p(argN)
		args = append(args, *params.ExpectedOAuthTokenURL)
		guarded = true
	}

	required := params.Require != nil
	if required {
		updateQuery += " AND oauth_generation = " + p(argN) + " AND auth_type = " + p(argN+1) + " AND url = " + p(argN+2)
		args = append(args, params.Require.OAuthGeneration, params.Require.AuthType, params.Require.URL)
	}

	selectQuery := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers WHERE id = " + p(1) + " AND deleted_at IS NULL"

	var server *MCPServer
	err := d.WithTx(ctx, func(q Querier) error {
		// The binding before the update decides whether per-user tokens
		// survive it. It is read in the same transaction as the write.
		var before *MCPServer
		if params.touchesOAuthBinding() {
			// The row is locked (PostgreSQL) so a concurrent update or
			// authorization start cannot interleave with the comparison. SQLite
			// runs on a single pinned connection, which serializes the
			// transaction.
			lockQuery := selectQuery
			if _, isPostgres := d.dialect.(PostgresDialect); isPostgres {
				lockQuery += " FOR UPDATE"
			}
			row := q.QueryRowContext(ctx, lockQuery, id)
			prev, scanErr := scanMCPServer(row)
			if scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
				return fmt.Errorf("read mcp server binding: %w", scanErr)
			}
			before = prev
		}

		result, execErr := q.ExecContext(ctx, updateQuery, args...)
		if execErr != nil {
			return translateError(execErr)
		}

		n, rowsErr := result.RowsAffected()
		if rowsErr != nil {
			return fmt.Errorf("rows affected: %w", rowsErr)
		}
		if n == 0 {
			if guarded || required {
				var exists string
				existsErr := q.QueryRowContext(ctx,
					"SELECT id FROM mcp_servers WHERE id = "+p(1)+" AND deleted_at IS NULL", id).Scan(&exists)
				if existsErr == nil {
					if required {
						return ErrServerChanged
					}
					return ErrDestinationChanged
				}
				if !errors.Is(existsErr, sql.ErrNoRows) {
					return fmt.Errorf("check mcp server: %w", existsErr)
				}
			}
			return ErrNotFound
		}

		row := q.QueryRowContext(ctx, selectQuery, id)
		var scanErr error
		server, scanErr = scanMCPServer(row)
		if scanErr != nil {
			return scanErr
		}
		if before != nil && oauthBindingInvalidated(before, server) {
			if purgeErr := d.purgeMCPServerOAuthState(ctx, q, id, params.KeepOAuthClients); purgeErr != nil {
				return purgeErr
			}
			server, scanErr = scanMCPServer(q.QueryRowContext(ctx, selectQuery, id))
			return scanErr
		}
		if params.OAuthClientSecretEnc != nil && server.AuthType == "oauth_user" {
			// A new client secret is part of what a started sign-in pinned: it
			// advances the generation without removing anyone's tokens.
			if _, bumpErr := q.ExecContext(ctx, "UPDATE mcp_servers SET oauth_generation = oauth_generation + 1 WHERE id = "+p(1), id); bumpErr != nil {
				return fmt.Errorf("advance oauth generation: %w", bumpErr)
			}
			server, scanErr = scanMCPServer(q.QueryRowContext(ctx, selectQuery, id))
			return scanErr
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("update mcp server %s: %w", id, err)
	}
	return server, nil
}

// touchesOAuthBinding reports whether the update can change the binding of a
// server's per-user tokens or the auth type that gives them meaning.
func (p UpdateMCPServerParams) touchesOAuthBinding() bool {
	return p.URL != nil || p.AuthType != nil || p.OAuthTokenURL != nil || p.OAuthClientID != nil ||
		p.OAuthIssuer != nil || p.OAuthResource != nil
}

// oauthBindingInvalidated reports whether per-user tokens issued under before
// are unusable on after: the server stopped using per-user OAuth or one of the
// binding fields changed.
func oauthBindingInvalidated(before, after *MCPServer) bool {
	if before.AuthType != "oauth_user" {
		return false
	}
	return after.AuthType != "oauth_user" || before.OAuthUserBinding() != after.OAuthUserBinding()
}

// deleteMCPServerOAuthState removes every per-user token, pending state and
// dynamically registered client of serverID using q.
func (d *DB) deleteMCPServerOAuthState(ctx context.Context, q Querier, serverID string) error {
	return d.purgeMCPServerOAuthState(ctx, q, serverID, false)
}

// purgeMCPServerOAuthState removes every per-user token and pending state of
// serverID, and its registered clients unless keepClients is set, and
// advances the server's OAuth generation so authorizations started earlier can
// no longer complete.
func (d *DB) purgeMCPServerOAuthState(ctx context.Context, q Querier, serverID string, keepClients bool) error {
	p := d.dialect.Placeholder
	tables := []string{"mcp_user_tokens", "mcp_oauth_states"}
	if !keepClients {
		tables = append(tables, "mcp_oauth_clients")
	}
	for _, table := range tables {
		if _, err := q.ExecContext(ctx, "DELETE FROM "+table+" WHERE server_id = "+p(1), serverID); err != nil {
			return fmt.Errorf("delete %s of mcp server %s: %w", table, serverID, err)
		}
	}
	if _, err := q.ExecContext(ctx, "UPDATE mcp_servers SET oauth_generation = oauth_generation + 1 WHERE id = "+p(1), serverID); err != nil {
		return fmt.Errorf("advance oauth generation of mcp server %s: %w", serverID, err)
	}
	return nil
}

// DeleteMCPServer soft-deletes an active MCP server by setting deleted_at. It
// also deactivates it and clears its stored credentials, and removes its
// tokens, pending states, registered clients and cached tools.
// It returns ErrNotFound if the server does not exist or is already deleted.
func (d *DB) DeleteMCPServer(ctx context.Context, id string) error {
	err := d.WithTx(ctx, func(q Querier) error {
		return d.deleteMCPServer(ctx, q, id)
	})
	if err != nil {
		return fmt.Errorf("delete mcp server %s: %w", id, err)
	}
	return nil
}

// deleteMCPServer soft-deletes the server id and removes its dependent state
// using q. It returns ErrNotFound if there is no such active server.
func (d *DB) deleteMCPServer(ctx context.Context, q Querier, id string) error {
	query := "UPDATE mcp_servers SET deleted_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP, " +
		"is_active = 0, auth_token_enc = NULL, oauth_client_secret_enc = NULL " +
		"WHERE id = " + d.dialect.Placeholder(1) + " AND deleted_at IS NULL"

	result, err := q.ExecContext(ctx, query, id)
	if err != nil {
		return translateError(err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	if _, err := q.ExecContext(ctx, "DELETE FROM mcp_server_tools WHERE server_id = "+d.dialect.Placeholder(1), id); err != nil {
		return fmt.Errorf("delete mcp_server_tools of mcp server %s: %w", id, translateError(err))
	}
	// Per-user tokens, registered clients and pending states end with the server.
	return d.deleteMCPServerOAuthState(ctx, q, id)
}

// LoadAllActiveMCPServers returns all active, non-deleted MCP servers ordered
// by alias, personal servers included. Used for bulk-loading the in-memory
// server caches at startup and on periodic refresh; the caches apply the
// per-caller visibility rules themselves.
func (d *DB) LoadAllActiveMCPServers(ctx context.Context) ([]MCPServer, error) {
	query := "SELECT " + mcpServerSelectColumns +
		" FROM mcp_servers WHERE is_active = 1 AND deleted_at IS NULL" +
		" AND " + mcpServerScopeLive +
		" ORDER BY alias"

	rows, err := d.sql.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("load all active mcp servers query: %w", err)
	}
	defer rows.Close()

	var servers []MCPServer
	for rows.Next() {
		s, scanErr := scanMCPServer(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("load all active mcp servers scan: %w", scanErr)
		}
		servers = append(servers, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load all active mcp servers rows: %w", err)
	}

	return servers, nil
}

// scanMCPServer scans a single MCP server row. The scanner may be a *sql.Row
// (from QueryRowContext) or *sql.Rows (from QueryContext); both satisfy the interface.
func scanMCPServer(scanner interface{ Scan(...any) error }) (*MCPServer, error) {
	var s MCPServer
	var isActiveInt int
	var codeModeEnabledInt int
	// oauthTokenURL and oauthClientID may be empty strings (DEFAULT '') when the
	// server is not OAuth-authenticated; nullable columns use a pointer.
	var oauthTokenURL, oauthClientID, oauthScopes string
	var scopesFromDiscoveryInt int
	err := scanner.Scan(
		&s.ID, &s.Name, &s.Alias, &s.URL, &s.AuthType, &s.AuthHeader,
		&s.AuthTokenEnc, &s.OrgID, &s.TeamID, &isActiveInt, &s.CreatedBy,
		&s.Source, &codeModeEnabledInt, &s.CreatedAt, &s.UpdatedAt, &s.DeletedAt,
		&oauthTokenURL, &oauthClientID, &s.OAuthClientSecretEnc, &oauthScopes,
		&s.ProtocolVersion, &s.OwnerUserID,
		&s.OAuthClientMode, &s.OAuthIssuer, &s.OAuthAuthorizationEndpoint, &s.OAuthResource, &s.OAuthRevocationEndpoint, &s.OAuthGeneration, &s.OAuthRedirectURI, &scopesFromDiscoveryInt, &s.OAuthClientRegistration,
	)
	if err != nil {
		return nil, err
	}
	s.IsActive = isActiveInt == 1
	s.OAuthScopesFromDiscovery = scopesFromDiscoveryInt == 1
	s.CodeModeEnabled = codeModeEnabledInt == 1
	s.OAuthTokenURL = oauthTokenURL
	s.OAuthClientID = oauthClientID
	s.OAuthScopes = oauthScopes
	return &s, nil
}

// mcpServerAAD returns the additional authenticated data used when encrypting
// and decrypting MCP server auth tokens. The AAD binds the ciphertext to the
// specific server row so that a ciphertext from one row cannot be replayed
// against a different row.
func mcpServerAAD(serverID string) []byte {
	return []byte("mcp_server:" + serverID)
}

// EnsureBuiltinMCPServer creates or returns the built-in VoidLLM management
// MCP server record. It is idempotent — safe to call on every startup.
// If a server with alias "voidllm" already exists (any source), it is left
// untouched and returned as-is.
func (d *DB) EnsureBuiltinMCPServer(ctx context.Context) (*MCPServer, error) {
	existing, err := d.GetMCPServerByAlias(ctx, "voidllm")
	if err == nil {
		return existing, nil // already exists and is active
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("ensure builtin mcp server: %w", err)
	}

	// Not found (inactive or never created). Try to create.
	created, createErr := d.CreateMCPServer(ctx, CreateMCPServerParams{
		Name:     "VoidLLM",
		Alias:    "voidllm",
		URL:      "",
		AuthType: "none",
		Source:   "builtin",
	})
	if createErr == nil {
		return created, nil
	}

	// ErrConflict means the row exists but is inactive or soft-deleted.
	// Re-activate it.
	if errors.Is(createErr, ErrConflict) {
		p := d.dialect.Placeholder
		reactivateQuery := "UPDATE mcp_servers SET is_active = 1, deleted_at = NULL, updated_at = CURRENT_TIMESTAMP" +
			" WHERE alias = " + p(1) + " AND org_id IS NULL AND team_id IS NULL"
		if _, execErr := d.sql.ExecContext(ctx, reactivateQuery, "voidllm"); execErr != nil {
			return nil, fmt.Errorf("ensure builtin mcp server: reactivate: %w", execErr)
		}
		// Re-fetch the now-active row.
		return d.GetMCPServerByAlias(ctx, "voidllm")
	}

	return nil, fmt.Errorf("ensure builtin mcp server: %w", createErr)
}

// SyncYAMLMCPServers upserts YAML-configured global MCP servers into the database.
//
// For each server in the provided slice:
//   - If an existing global server with the same alias has source="api", it is
//     left untouched; API-created servers take precedence over YAML configuration.
//   - If no matching server exists, a new record is created with source="yaml".
//   - If a matching server exists with source="yaml", it is updated to reflect
//     the current YAML values.
//
// When a server entry carries an auth token it is encrypted with AES-256-GCM
// using the server's database ID as additional authenticated data (AAD). For
// newly created servers the row ID is generated first and the encrypted
// credentials are inserted together with the row.
//
// encKey must be a 32-byte AES-256 key (see crypto.ParseKey).
func (d *DB) SyncYAMLMCPServers(ctx context.Context, servers []config.MCPServerConfig, encKey []byte) error {
	for _, s := range servers {
		authType := s.AuthType
		if authType == "" {
			authType = "none"
		}

		existing, err := d.GetMCPServerByAlias(ctx, s.Alias)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("sync yaml mcp servers: check %s: %w", s.Alias, err)
		}

		if errors.Is(err, ErrNotFound) {
			// Server is not in the DB — create it with source="yaml". The row ID is
			// generated first so the credentials are encrypted with it as AAD and
			// inserted together with the row.
			newID, idErr := uuid.NewV7()
			if idErr != nil {
				return fmt.Errorf("sync yaml mcp servers: generate id for %s: %w", s.Alias, idErr)
			}
			createParams := CreateMCPServerParams{
				ID:              newID.String(),
				Name:            s.Name,
				Alias:           s.Alias,
				URL:             s.URL,
				AuthType:        authType,
				AuthHeader:      s.AuthHeader,
				Source:          "yaml",
				OAuthTokenURL:   s.OAuthTokenURL,
				OAuthClientID:   s.OAuthClientID,
				OAuthScopes:     s.OAuthScopes,
				ProtocolVersion: s.ProtocolVersion,
			}
			if s.AuthToken != "" {
				enc, encErr := crypto.EncryptString(s.AuthToken, encKey, mcpServerAAD(createParams.ID))
				if encErr != nil {
					return fmt.Errorf("sync yaml mcp servers: encrypt token for %s: %w", s.Alias, encErr)
				}
				createParams.AuthTokenEnc = &enc
			}
			if authType == "oauth" && s.OAuthClientSecret != "" {
				enc, encErr := crypto.EncryptString(s.OAuthClientSecret, encKey, mcpServerAAD(createParams.ID))
				if encErr != nil {
					return fmt.Errorf("sync yaml mcp servers: encrypt oauth secret for %s: %w", s.Alias, encErr)
				}
				createParams.OAuthClientSecretEnc = &enc
			}
			if _, createErr := d.CreateMCPServer(ctx, createParams); createErr != nil {
				return fmt.Errorf("sync yaml mcp servers: create %s: %w", s.Alias, createErr)
			}
			continue
		}

		// Server exists in DB — skip if it was created via the Admin API.
		if existing.Source != "yaml" {
			continue
		}

		// source="yaml" — update with the current YAML values.
		name := s.Name
		url := s.URL
		authTypeVal := authType
		authHeader := s.AuthHeader
		oauthTokenURL := s.OAuthTokenURL
		oauthClientID := s.OAuthClientID
		oauthScopes := s.OAuthScopes
		protocolVersion := s.ProtocolVersion
		if protocolVersion == "" {
			protocolVersion = mcp.VersionAuto
		}

		updateParams := UpdateMCPServerParams{
			Name:            &name,
			URL:             &url,
			AuthType:        &authTypeVal,
			AuthHeader:      &authHeader,
			OAuthTokenURL:   &oauthTokenURL,
			OAuthClientID:   &oauthClientID,
			OAuthScopes:     &oauthScopes,
			ProtocolVersion: &protocolVersion,
		}

		if s.AuthToken != "" {
			enc, encErr := crypto.EncryptString(s.AuthToken, encKey, mcpServerAAD(existing.ID))
			if encErr != nil {
				return fmt.Errorf("sync yaml mcp servers: encrypt token for %s: %w", s.Alias, encErr)
			}
			updateParams.AuthTokenEnc = &enc
		}
		if authType == "oauth" && s.OAuthClientSecret != "" {
			enc, encErr := crypto.EncryptString(s.OAuthClientSecret, encKey, mcpServerAAD(existing.ID))
			if encErr != nil {
				return fmt.Errorf("sync yaml mcp servers: encrypt oauth secret for %s: %w", s.Alias, encErr)
			}
			updateParams.OAuthClientSecretEnc = &enc
		}

		if _, updateErr := d.UpdateMCPServer(ctx, existing.ID, updateParams); updateErr != nil {
			return fmt.Errorf("sync yaml mcp servers: update %s: %w", s.Alias, updateErr)
		}
	}
	return nil
}
