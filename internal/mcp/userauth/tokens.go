package userauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/recovery"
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

// Refresh coordination between instances.
const (
	// refreshLeaseTTL is how long one instance holds the right to call the
	// token endpoint for a (server, user). It exceeds the request timeout, so a
	// live holder never loses it, and bounds the stall after a holder crashes.
	refreshLeaseTTL = 30 * time.Second
	// refreshWait is how long a caller that does not hold the lease waits for
	// the holder's result before giving up with a transient error.
	refreshWait = 5 * time.Second
	// refreshPoll is how often a waiting caller re-reads the token row.
	refreshPoll = 100 * time.Millisecond
	// refreshTimeout bounds the leader's call to the token endpoint. The call
	// does not follow the cancellation of the request that triggered it, so a
	// client that disconnects cannot leave a rotated token unstored.
	refreshTimeout = 25 * time.Second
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

func pairKey(serverID, userID string) string { return serverID + "\x00" + userID }

// bindingKey is a hash of a token binding, part of every in-memory and
// in-flight key so work for one binding is never shared with a caller that has
// another.
func bindingKey(b db.OAuthUserBinding) string {
	return hashState(b.Issuer + "\x00" + b.TokenURL + "\x00" + b.ClientID + "\x00" + b.Resource + "\x00" + b.ServerURL)
}

// dbBinding converts the binding a transport passes to the stored form.
func dbBinding(b mcp.UserBinding) db.OAuthUserBinding {
	return db.OAuthUserBinding{Issuer: b.Issuer, TokenURL: b.TokenURL, ClientID: b.ClientID, Resource: b.Resource, ServerURL: b.ServerURL}
}

// epochOf returns the current epoch of a (server, user) pair. The epoch is
// bumped whenever the pair's tokens are invalidated (disconnect, reconnect,
// failure); a reader or refresh publishes to memory only if it is unchanged
// since the reader started.
func (s *Service) epochOf(pair string) uint64 {
	s.memMu.Lock()
	defer s.memMu.Unlock()
	return s.epochBase<<32 | s.epochs[pair]
}

// forget drops the in-memory tokens of (serverID, userID) on this instance,
// whatever their binding, and bumps the pair's epoch so results still in
// flight are not published afterwards.
func (s *Service) forget(serverID, userID string) {
	pair := pairKey(serverID, userID)
	s.memMu.Lock()
	defer s.memMu.Unlock()
	s.dropMemoryLocked(pair)
	if len(s.epochs) >= maxEpochs {
		clear(s.epochs)
		s.epochBase++
	}
	s.epochs[pair]++
}

// dropMemory drops the in-memory tokens of (serverID, userID) without bumping
// the epoch, for a caller that is itself in the middle of replacing them.
func (s *Service) dropMemory(serverID, userID string) {
	s.memMu.Lock()
	defer s.memMu.Unlock()
	s.dropMemoryLocked(pairKey(serverID, userID))
}

func (s *Service) dropMemoryLocked(pair string) {
	for key := range s.memory {
		if strings.HasPrefix(key, pair+"\x00") {
			delete(s.memory, key)
		}
	}
}

// remember keeps a decrypted token in memory for the pair and binding, unless
// the pair's epoch moved on since epoch was read.
func (s *Service) remember(pair string, want db.OAuthUserBinding, m memoryToken, epoch uint64) {
	s.memMu.Lock()
	defer s.memMu.Unlock()
	if s.epochBase<<32|s.epochs[pair] != epoch {
		return
	}
	if len(s.memory) >= maxMemoryTokens {
		for k := range s.memory {
			delete(s.memory, k)
			break
		}
	}
	s.memory[pair+"\x00"+bindingKey(want)] = m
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
// token, refreshing it first when it expires within the skew. The token is
// released only for the binding of the transport that is about to send it: a
// token issued for another URL, issuer, token endpoint, client or resource is
// never returned, on any path. Failures that mean the user has to sign in
// again wrap mcp.ErrUserAuthRequired.
func (s *Service) AccessToken(ctx context.Context, serverID, userID string, binding mcp.UserBinding) (string, error) {
	want := dbBinding(binding)
	pair := pairKey(serverID, userID)
	now := s.now()

	s.memMu.Lock()
	m, ok := s.memory[pair+"\x00"+bindingKey(want)]
	epoch := s.epochBase<<32 | s.epochs[pair]
	s.memMu.Unlock()
	if ok && m.binding == want && now.Before(m.loaded.Add(memoryTTL)) && (m.expires.IsZero() || now.Before(m.expires.Add(-refreshSkew))) {
		return m.access, nil
	}

	row, err := s.db.GetMCPUserToken(ctx, serverID, userID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return "", notConnected("account is not connected")
		}
		return "", fmt.Errorf("load user token: %w", err)
	}
	if row.Binding != want {
		return "", notConnected("token was issued for a different server configuration")
	}
	return s.usable(ctx, row, "", want, epoch)
}

// usable returns the access token of row when it is usable, and refreshes it
// when it is close to expiry or equals rejected. row's binding has been
// checked against want, the sending transport's binding, by the caller.
func (s *Service) usable(ctx context.Context, row *db.MCPUserToken, rejected string, want db.OAuthUserBinding, epoch uint64) (string, error) {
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
		s.remember(pairKey(row.ServerID, row.UserID), want, memoryToken{access: access, expires: expires, loaded: now, binding: row.Binding}, epoch)
		return access, nil
	}
	server, err := s.lookupServer(ctx, row.ServerID)
	if err != nil {
		return "", err
	}
	if server.AuthType != mcp.AuthTypeOAuthUser || server.OAuthUserBinding() != want {
		return "", notConnected("server configuration changed")
	}
	return s.refresh(ctx, server, row.UserID, rejected, want, epoch)
}

// RefreshRejected implements mcp.UserTokenSource: the upstream rejected
// rejectedToken, so the user's token is refreshed unless another request
// already replaced it.
func (s *Service) RefreshRejected(ctx context.Context, serverID, userID, rejectedToken string, binding mcp.UserBinding) (string, error) {
	want := dbBinding(binding)
	// The epoch is read before the row, so an invalidation that lands while the
	// refresh runs is noticed.
	epoch := s.epochOf(pairKey(serverID, userID))
	row, err := s.db.GetMCPUserToken(ctx, serverID, userID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return "", notConnected("account is not connected")
		}
		return "", fmt.Errorf("load user token: %w", err)
	}
	if row.Binding != want {
		return "", notConnected("token was issued for a different server configuration")
	}
	s.dropMemory(serverID, userID)
	if rejectedToken == "" {
		return "", notConnected("no token to replace")
	}
	return s.usable(ctx, row, rejectedToken, want, epoch)
}

// refresh obtains a new access token with the stored refresh token. Concurrent
// refreshes of one (server, user, binding) on this instance share a single
// flight, which runs under its own timeout and survives the cancellation of the
// request that started it; across instances a database lease admits one caller
// of the token endpoint at a time.
func (s *Service) refresh(ctx context.Context, server *db.MCPServer, userID, rejected string, want db.OAuthUserBinding, epoch uint64) (string, error) {
	pair := pairKey(server.ID, userID)
	// The epoch is part of the key: a caller that arrives after an invalidation
	// never shares the flight of one that started before it.
	key := pair + "\x00" + bindingKey(want) + "\x00" + strconv.FormatUint(epoch, 10)
	flightCtx := context.WithoutCancel(ctx)
	ch := s.refreshFlight.DoChan(key, func() (any, error) {
		fctx, cancel := context.WithTimeout(flightCtx, s.leaseTTL+refreshWait)
		defer cancel()
		// The callback runs on a goroutine of singleflight's own.
		return recovery.Value(s.log, "mcp.oauth_refresh", func() (string, error) {
			return s.doRefresh(fctx, server, userID, rejected, want, epoch)
		})
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		// A disconnect, reconnect or failure while the refresh ran invalidates
		// its result: nothing obtained before it is handed out afterwards.
		if s.epochOf(pair) != epoch {
			return "", notConnected("sign-in changed")
		}
		return res.Val.(string), nil
	}
}

// doRefresh runs one refresh round: it claims the cross-instance lease and
// refreshes, or waits for the instance that holds the lease and uses its
// result. Every token it returns, from the row or from the endpoint, belongs to
// the binding want.
func (s *Service) doRefresh(ctx context.Context, server *db.MCPServer, userID, rejected string, want db.OAuthUserBinding, epoch uint64) (string, error) {
	deadline := s.now().Add(refreshWait)
	for {
		row, err := s.db.GetMCPUserToken(ctx, server.ID, userID)
		if err != nil {
			if errors.Is(err, db.ErrNotFound) {
				return "", notConnected("account is not connected")
			}
			return "", fmt.Errorf("load user token: %w", err)
		}
		if row.Binding != want || server.OAuthUserBinding() != want {
			return "", notConnected("server configuration changed")
		}
		if row.Status == db.MCPUserTokenRefreshFailed {
			return "", notConnected("sign-in expired")
		}
		if current, ok := s.currentIfFresh(row, rejected, want); ok {
			return current, nil
		}
		owner, err := randomToken(12)
		if err != nil {
			return "", err
		}
		now := s.now()
		claimed, err := s.db.ClaimMCPUserTokenRefreshLease(ctx, row.ID, row.Version, owner, now, now.Add(s.leaseTTL))
		if err != nil {
			return "", fmt.Errorf("claim refresh lease: %w", err)
		}
		if claimed {
			return s.refreshAsLeaseHolder(ctx, server, row, owner, rejected, want, epoch)
		}
		// Another caller holds the lease or the row moved on: wait for its
		// result and look again.
		if !s.now().Before(deadline) {
			return "", errors.New("refresh access token: another refresh is still in progress")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(refreshPoll):
		}
	}
}

// refreshAsLeaseHolder calls the token endpoint for row, whose refresh lease
// this call holds as owner, and stores the outcome. Every write is fenced by the
// row id, the version read and the lease owner, so a holder that was overtaken
// or whose grant was replaced writes nothing and uses what is stored instead.
func (s *Service) refreshAsLeaseHolder(ctx context.Context, server *db.MCPServer, row *db.MCPUserToken, owner, rejected string, want db.OAuthUserBinding, epoch uint64) (string, error) {
	userID := row.UserID
	// Whatever happens, an unreleased lease must not outlive this attempt.
	defer func() {
		if err := s.db.ReleaseMCPUserTokenRefreshLease(context.WithoutCancel(ctx), row.ID, owner); err != nil {
			s.log.LogAttrs(ctx, slog.LevelWarn, "mcp oauth: release refresh lease",
				slog.String("server_id", server.ID), slog.String("error", err.Error()))
		}
	}()

	if row.RefreshTokenEnc == nil || *row.RefreshTokenEnc == "" {
		s.failRefresh(ctx, server, row, owner)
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
	rctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	tok, err := s.postToken(rctx, server.OAuthTokenURL, server.OAuthClientID, clientSecret, form)
	if err != nil {
		var te *tokenError
		if !errors.As(err, &te) || !te.definitive() {
			return "", fmt.Errorf("refresh access token: %s", describeTokenError(err))
		}
		// A rotating authorization server may have invalidated this refresh
		// token because another instance used it first; that result is in the
		// row.
		if latest, loadErr := s.db.GetMCPUserToken(ctx, server.ID, userID); loadErr == nil && (latest.ID != row.ID || latest.Version != row.Version) {
			return s.fromLatest(latest, rejected, want)
		}
		s.log.LogAttrs(ctx, slog.LevelWarn, "mcp oauth: refresh refused",
			slog.String("server_id", server.ID), slog.String("reason", describeTokenError(err)))
		s.failRefresh(ctx, server, row, owner)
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
	if err := s.db.UpdateMCPUserTokenAfterRefresh(ctx, row.ID, row.Version, owner, update); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			// Fenced off: the lease was taken over, or the grant was replaced
			// or deleted under the refresh. What is stored now wins.
			latest, loadErr := s.db.GetMCPUserToken(ctx, server.ID, userID)
			if loadErr != nil {
				return "", notConnected("account is not connected")
			}
			return s.fromLatest(latest, rejected, want)
		}
		return "", fmt.Errorf("store refreshed token: %w", err)
	}
	var expires time.Time
	if tok.ExpiresIn > 0 {
		expires = s.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	s.remember(pairKey(server.ID, userID), want, memoryToken{access: tok.AccessToken, expires: expires, loaded: s.now(), binding: want}, epoch)
	return tok.AccessToken, nil
}

// fromLatest returns the token of the row another writer left behind when it
// is usable for the binding want, and the connect error otherwise.
func (s *Service) fromLatest(latest *db.MCPUserToken, rejected string, want db.OAuthUserBinding) (string, error) {
	if current, ok := s.currentIfFresh(latest, rejected, want); ok {
		return current, nil
	}
	return "", notConnected("sign-in changed")
}

// currentIfFresh returns the access token of row when it was issued for the
// binding want, is still usable and is not the token the upstream rejected.
func (s *Service) currentIfFresh(row *db.MCPUserToken, rejected string, want db.OAuthUserBinding) (string, bool) {
	if row.Binding != want || row.Status != db.MCPUserTokenConnected {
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

// failRefresh marks the user's tokens as needing a new sign-in and reports it,
// but only for the very grant row was read from and while owner holds its
// lease: a stale or overtaken holder, a reconnect, and a delete followed by a
// reconnect can never be marked failed by it.
func (s *Service) failRefresh(ctx context.Context, server *db.MCPServer, row *db.MCPUserToken, owner string) {
	s.forget(server.ID, row.UserID)
	err := s.db.SetMCPUserTokenStatusFenced(ctx, row.ID, row.Version, owner, db.MCPUserTokenRefreshFailed)
	if errors.Is(err, db.ErrNotFound) {
		return
	}
	if err != nil {
		s.log.LogAttrs(ctx, slog.LevelError, "mcp oauth: mark refresh failed",
			slog.String("server_id", server.ID), slog.String("error", err.Error()))
		return
	}
	orgID := ""
	if server.OrgID != nil {
		orgID = *server.OrgID
	}
	s.emit(Event{Kind: EventRefreshFailed, ServerID: server.ID, UserID: row.UserID, OrgID: orgID})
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
// authorization server to revoke them, best effort. The access token this
// instance holds in memory is dropped at once; another instance may keep using
// its cached copy for up to a minute. It reports whether the user was
// connected.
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
