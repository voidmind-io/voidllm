package userauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// Connection states reported by Connection.
const (
	// StateConnected means the user's tokens are usable.
	StateConnected = "connected"
	// StateNotConnected means the user has no tokens for the server.
	StateNotConnected = "not_connected"
	// StateRefreshFailed means the authorization server refused the refresh and
	// the user has to connect again.
	StateRefreshFailed = "refresh_failed"
)

// Connection describes the sign-in state of one user for one server.
type Connection struct {
	// Status is one of the State constants.
	Status string
	// Scopes are the scopes granted, when connected.
	Scopes string
	// ConnectedAt is when the tokens were first stored (canonical timestamp).
	ConnectedAt string
	// ExpiresAt is the access token expiry, empty when unknown.
	ExpiresAt string
}

func notConnected(reason string) error {
	return fmt.Errorf("%s: %w", reason, mcp.ErrUserAuthRequired)
}

func memoryKey(serverID, userID string) string { return serverID + "\x00" + userID }

// forget drops the in-memory token of (serverID, userID).
func (s *Service) forget(serverID, userID string) {
	s.memMu.Lock()
	delete(s.memory, memoryKey(serverID, userID))
	s.memMu.Unlock()
}

func (s *Service) remember(serverID, userID string, m memoryToken) {
	s.memMu.Lock()
	defer s.memMu.Unlock()
	if len(s.memory) >= maxMemoryTokens {
		for k := range s.memory {
			delete(s.memory, k)
			break
		}
	}
	s.memory[memoryKey(serverID, userID)] = m
}

// rowExpiry parses the stored expiry; ok is false when the token has none.
func rowExpiry(row *db.MCPUserToken) (time.Time, bool) {
	if row.ExpiresAt == nil || *row.ExpiresAt == "" {
		return time.Time{}, false
	}
	t, err := db.ParseStoredTimestamp(*row.ExpiresAt)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// AccessToken implements mcp.UserTokenSource. It returns the user's access
// token, refreshing it first when it expires within the skew. Failures that
// mean the user has to sign in again wrap mcp.ErrUserAuthRequired.
func (s *Service) AccessToken(ctx context.Context, serverID, userID string) (string, error) {
	server, err := s.lookupServer(ctx, serverID)
	if err != nil {
		return "", err
	}
	if server.AuthType != mcp.AuthTypeOAuthUser {
		return "", errors.New("mcp server does not use per-user oauth")
	}
	binding := server.OAuthUserBinding()
	now := s.now()

	s.memMu.Lock()
	m, ok := s.memory[memoryKey(serverID, userID)]
	s.memMu.Unlock()
	if ok && m.binding == binding && now.Before(m.loaded.Add(memoryTTL)) && (m.expires.IsZero() || now.Before(m.expires.Add(-refreshSkew))) {
		return m.access, nil
	}

	row, err := s.db.GetMCPUserToken(ctx, serverID, userID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return "", notConnected("account is not connected")
		}
		return "", fmt.Errorf("load user token: %w", err)
	}
	return s.usable(ctx, server, row, "")
}

// usable returns the access token of row when it is valid for server, and
// refreshes it when it is close to expiry or equals rejected.
func (s *Service) usable(ctx context.Context, server *db.MCPServer, row *db.MCPUserToken, rejected string) (string, error) {
	if row.Binding != server.OAuthUserBinding() {
		return "", notConnected("server configuration changed")
	}
	if row.Status == db.MCPUserTokenRefreshFailed {
		return "", notConnected("sign-in expired")
	}
	access, err := crypto.DecryptString(row.AccessTokenEnc, s.encKey, tokenAAD(row.ServerID, row.UserID))
	if err != nil {
		return "", errors.New("decrypt access token")
	}
	expires, hasExpiry := rowExpiry(row)
	now := s.now()
	stale := hasExpiry && !now.Before(expires.Add(-refreshSkew))
	if access != rejected && !stale {
		m := memoryToken{access: access, expires: expires, loaded: now, binding: row.Binding}
		s.remember(row.ServerID, row.UserID, m)
		return access, nil
	}
	return s.refresh(ctx, server, row.UserID, rejected)
}

// RefreshRejected implements mcp.UserTokenSource: the upstream rejected
// rejectedToken, so the user's token is refreshed unless another request
// already replaced it.
func (s *Service) RefreshRejected(ctx context.Context, serverID, userID, rejectedToken string) (string, error) {
	server, err := s.lookupServer(ctx, serverID)
	if err != nil {
		return "", err
	}
	row, err := s.db.GetMCPUserToken(ctx, serverID, userID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return "", notConnected("account is not connected")
		}
		return "", fmt.Errorf("load user token: %w", err)
	}
	s.forget(serverID, userID)
	if rejectedToken == "" {
		return "", notConnected("no token to replace")
	}
	return s.usable(ctx, server, row, rejectedToken)
}

// refresh obtains a new access token with the stored refresh token. Concurrent
// refreshes of one (server, user) share a single request.
func (s *Service) refresh(ctx context.Context, server *db.MCPServer, userID, rejected string) (string, error) {
	key := memoryKey(server.ID, userID)
	v, err, _ := s.refreshFlight.Do(key, func() (any, error) {
		return s.doRefresh(ctx, server, userID, rejected)
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

func (s *Service) doRefresh(ctx context.Context, server *db.MCPServer, userID, rejected string) (string, error) {
	row, err := s.db.GetMCPUserToken(ctx, server.ID, userID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return "", notConnected("account is not connected")
		}
		return "", fmt.Errorf("load user token: %w", err)
	}
	if current, ok := s.currentIfFresh(row, rejected); ok {
		return current, nil
	}
	if row.RefreshTokenEnc == nil || *row.RefreshTokenEnc == "" {
		s.failRefresh(ctx, server, userID)
		return "", notConnected("sign-in expired")
	}
	refreshToken, err := crypto.DecryptString(*row.RefreshTokenEnc, s.encKey, tokenAAD(server.ID, userID))
	if err != nil {
		return "", errors.New("decrypt refresh token")
	}
	clientSecret, err := s.serverClientSecret(server)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}}
	if server.OAuthResource != "" {
		form.Set("resource", server.OAuthResource)
	}
	tok, err := s.postToken(ctx, server.OAuthTokenURL, server.OAuthClientID, clientSecret, form)
	if err != nil {
		var te *tokenError
		if !errors.As(err, &te) || !te.definitive() {
			return "", fmt.Errorf("refresh access token: %s", describeTokenError(err))
		}
		// A rotating authorization server invalidates the old refresh token
		// once another instance used it; that instance's result is in the row.
		if latest, loadErr := s.db.GetMCPUserToken(ctx, server.ID, userID); loadErr == nil {
			if latest.RefreshTokenEnc != nil && *latest.RefreshTokenEnc != *row.RefreshTokenEnc {
				if current, ok := s.currentIfFresh(latest, rejected); ok {
					return current, nil
				}
			}
		}
		s.log.LogAttrs(ctx, slog.LevelWarn, "mcp oauth: refresh refused",
			slog.String("server_id", server.ID), slog.String("reason", describeTokenError(err)))
		s.failRefresh(ctx, server, userID)
		return "", notConnected("sign-in expired")
	}

	accessEnc, err := crypto.EncryptString(tok.AccessToken, s.encKey, tokenAAD(server.ID, userID))
	if err != nil {
		return "", errors.New("encrypt access token")
	}
	update := db.RefreshedMCPUserToken{AccessTokenEnc: accessEnc, ExpiresAt: s.expiryOf(tok), Scopes: tok.Scope}
	if tok.RefreshToken != "" {
		enc, encErr := crypto.EncryptString(tok.RefreshToken, s.encKey, tokenAAD(server.ID, userID))
		if encErr != nil {
			return "", errors.New("encrypt refresh token")
		}
		update.RefreshTokenEnc = &enc
	}
	if err := s.db.UpdateMCPUserTokenAfterRefresh(ctx, server.ID, userID, row.RefreshTokenEnc, update); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			// The row changed under the refresh (reconnect or disconnect): the
			// newer state wins.
			latest, loadErr := s.db.GetMCPUserToken(ctx, server.ID, userID)
			if loadErr != nil {
				return "", notConnected("account is not connected")
			}
			if current, ok := s.currentIfFresh(latest, rejected); ok {
				return current, nil
			}
			return "", notConnected("sign-in changed")
		}
		return "", fmt.Errorf("store refreshed token: %w", err)
	}
	var expires time.Time
	if tok.ExpiresIn > 0 {
		expires = s.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	s.remember(server.ID, userID, memoryToken{access: tok.AccessToken, expires: expires, loaded: s.now(), binding: server.OAuthUserBinding()})
	return tok.AccessToken, nil
}

// currentIfFresh returns the access token of row when it is still usable and
// is not the token the upstream rejected.
func (s *Service) currentIfFresh(row *db.MCPUserToken, rejected string) (string, bool) {
	if row.Status != db.MCPUserTokenConnected {
		return "", false
	}
	access, err := crypto.DecryptString(row.AccessTokenEnc, s.encKey, tokenAAD(row.ServerID, row.UserID))
	if err != nil || access == rejected || access == "" {
		return "", false
	}
	expires, hasExpiry := rowExpiry(row)
	if hasExpiry && !s.now().Before(expires.Add(-refreshSkew)) {
		return "", false
	}
	return access, true
}

// failRefresh marks the user's tokens as needing a new sign-in and reports it.
func (s *Service) failRefresh(ctx context.Context, server *db.MCPServer, userID string) {
	s.forget(server.ID, userID)
	if err := s.db.SetMCPUserTokenStatus(ctx, server.ID, userID, db.MCPUserTokenRefreshFailed); err != nil && !errors.Is(err, db.ErrNotFound) {
		s.log.LogAttrs(ctx, slog.LevelError, "mcp oauth: mark refresh failed",
			slog.String("server_id", server.ID), slog.String("error", err.Error()))
	}
	orgID := ""
	if server.OrgID != nil {
		orgID = *server.OrgID
	}
	s.emit(Event{Kind: EventRefreshFailed, ServerID: server.ID, UserID: userID, OrgID: orgID})
}

// Connection reports the sign-in state of userID for server.
func (s *Service) Connection(ctx context.Context, server *db.MCPServer, userID string) (*Connection, error) {
	row, err := s.db.GetMCPUserToken(ctx, server.ID, userID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return &Connection{Status: StateNotConnected}, nil
		}
		return nil, fmt.Errorf("load user token: %w", err)
	}
	return ConnectionOf(server, row), nil
}

// ConnectionOf describes row as the connection state of server.
func ConnectionOf(server *db.MCPServer, row *db.MCPUserToken) *Connection {
	if row.Binding != server.OAuthUserBinding() {
		return &Connection{Status: StateNotConnected}
	}
	c := &Connection{Status: StateConnected, Scopes: row.Scopes, ConnectedAt: db.CanonicalTimestamp(row.CreatedAt)}
	if row.Status == db.MCPUserTokenRefreshFailed {
		c.Status = StateRefreshFailed
	}
	if row.ExpiresAt != nil {
		c.ExpiresAt = db.CanonicalTimestamp(*row.ExpiresAt)
	}
	return c
}

// Disconnect removes the tokens of userID for server and asks the
// authorization server to revoke them, best effort. It reports whether the user
// was connected.
func (s *Service) Disconnect(ctx context.Context, server *db.MCPServer, userID string) (bool, error) {
	row, err := s.db.GetMCPUserToken(ctx, server.ID, userID)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		return false, fmt.Errorf("load user token: %w", err)
	}
	existed, err := s.db.DeleteMCPUserToken(ctx, server.ID, userID)
	if err != nil {
		return false, fmt.Errorf("delete user token: %w", err)
	}
	s.forget(server.ID, userID)
	if row != nil && existed {
		s.revoke(ctx, server, row)
	}
	if existed {
		orgID := ""
		if server.OrgID != nil {
			orgID = *server.OrgID
		}
		s.emit(Event{Kind: EventDisconnect, ServerID: server.ID, UserID: userID, OrgID: orgID})
	}
	return existed, nil
}

// revoke asks the authorization server to revoke the user's tokens (RFC 7009).
// Failures are ignored: the tokens are deleted locally either way.
func (s *Service) revoke(ctx context.Context, server *db.MCPServer, row *db.MCPUserToken) {
	if server.OAuthRevocationEndpoint == "" || row.Binding != server.OAuthUserBinding() {
		return
	}
	token, hint := "", "access_token"
	if row.RefreshTokenEnc != nil && *row.RefreshTokenEnc != "" {
		if plain, err := crypto.DecryptString(*row.RefreshTokenEnc, s.encKey, tokenAAD(row.ServerID, row.UserID)); err == nil {
			token, hint = plain, "refresh_token"
		}
	}
	if token == "" {
		plain, err := crypto.DecryptString(row.AccessTokenEnc, s.encKey, tokenAAD(row.ServerID, row.UserID))
		if err != nil {
			return
		}
		token = plain
	}
	clientSecret, err := s.serverClientSecret(server)
	if err != nil {
		return
	}
	form := url.Values{"token": {token}, "token_type_hint": {hint}}
	if clientSecret == "" {
		form.Set("client_id", server.OAuthClientID)
	}
	rctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, server.OAuthRevocationEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if clientSecret != "" {
		req.SetBasicAuth(url.QueryEscape(server.OAuthClientID), url.QueryEscape(clientSecret))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.log.LogAttrs(ctx, slog.LevelDebug, "mcp oauth: revocation request failed", slog.String("server_id", server.ID))
		return
	}
	_ = resp.Body.Close()
}
