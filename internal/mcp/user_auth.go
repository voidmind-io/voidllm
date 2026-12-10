package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// AuthTypeOAuthUser is the mcp_servers.auth_type of a server that every user
// signs in to with their own account (OAuth 2.1 authorization code flow). The
// transport sends the calling user's token and never a shared credential.
const AuthTypeOAuthUser = "oauth_user"

// ErrUserAuthRequired is returned (wrapped) when a request to a per-user OAuth
// server cannot be made because the calling user has no usable token: the user
// never connected, the refresh failed, the token binding is stale, or the
// upstream rejected the token. Callers answer with a "connect your account"
// error; the request is never retried with a shared credential.
var ErrUserAuthRequired = errors.New("mcp: user sign-in required")

// ErrToolsPerUser is returned by the shared tool fetcher for a server with
// per-user OAuth: what such a server lists depends on the caller, so its tools
// are never fetched or cached server-wide.
var ErrToolsPerUser = errors.New("mcp: tool listing of this server is per user")

// UserTokenSource supplies access tokens of individual users for servers with
// per-user OAuth. Implementations load, refresh and persist tokens; they must
// be safe for concurrent use and must never log token material.
type UserTokenSource interface {
	// AccessToken returns a usable access token of userID for serverID,
	// refreshing it when it is close to expiry. It returns an error wrapping
	// ErrUserAuthRequired when the user has no usable token.
	AccessToken(ctx context.Context, serverID, userID string) (string, error)
	// RefreshRejected is called after the upstream rejected rejectedToken with
	// HTTP 401. It returns a replacement token obtained by a refresh, or an
	// error wrapping ErrUserAuthRequired when none can be obtained.
	RefreshRejected(ctx context.Context, serverID, userID, rejectedToken string) (string, error)
}

// UserAuth identifies the user on whose behalf a request to a per-user OAuth
// server is made and where that user's token comes from.
type UserAuth struct {
	// UserID is the calling user.
	UserID string
	// Source supplies the user's tokens.
	Source UserTokenSource
}

type userAuthCtxKey struct{}

// WithUserAuth returns a context carrying ua. HTTPTransport reads it when the
// transport's auth type is AuthTypeOAuthUser; other auth types ignore it.
func WithUserAuth(ctx context.Context, ua UserAuth) context.Context {
	return context.WithValue(ctx, userAuthCtxKey{}, ua)
}

// UserAuthFromCtx returns the UserAuth stored in ctx by WithUserAuth.
func UserAuthFromCtx(ctx context.Context) (UserAuth, bool) {
	ua, ok := ctx.Value(userAuthCtxKey{}).(UserAuth)
	return ua, ok && ua.UserID != "" && ua.Source != nil
}

// UserSessionScope is the legacy-session scope of a per-user OAuth server: the
// organization and the user, so a session established with one user's token is
// never reused for another user.
func UserSessionScope(orgID, userID string) SessionScope {
	return SessionScope(orgID + "\x00" + userID)
}

// userToken returns the access token of the user carried by ctx.
func (t *HTTPTransport) userToken(ctx context.Context) (string, error) {
	ua, ok := UserAuthFromCtx(ctx)
	if !ok {
		return "", ErrUserAuthRequired
	}
	token, err := ua.Source.AccessToken(ctx, t.serverID, ua.UserID)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", ErrUserAuthRequired
	}
	return token, nil
}

// refreshRejectedUserToken asks the token source for a replacement of the
// token the upstream rejected, which is read back from the request that was
// sent.
func (t *HTTPTransport) refreshRejectedUserToken(ctx context.Context, sent *http.Request) error {
	ua, ok := UserAuthFromCtx(ctx)
	if !ok {
		return ErrUserAuthRequired
	}
	rejected := bearerOf(sent)
	if _, err := ua.Source.RefreshRejected(ctx, t.serverID, ua.UserID, rejected); err != nil {
		return err
	}
	return nil
}

// bearerOf returns the bearer token carried by req's Authorization header.
func bearerOf(req *http.Request) string {
	const prefix = "Bearer "
	h := req.Header.Get("Authorization")
	if len(h) > len(prefix) {
		return h[len(prefix):]
	}
	return ""
}

// probeStatusError is the error of a probe step that got an HTTP status it has
// no interpretation for.
type probeStatusError struct {
	step   string
	status int
}

// Error implements error.
func (e *probeStatusError) Error() string {
	return "probe: unexpected " + e.step + " status " + strconv.Itoa(e.status)
}

// isUserScopedFailure reports whether err describes a failure that belongs to
// the calling user rather than to the upstream server: a missing or rejected
// user credential. Such a failure must never be cached for other callers.
func isUserScopedFailure(err error) bool {
	if errors.Is(err, ErrUserAuthRequired) {
		return true
	}
	var pe *probeStatusError
	if errors.As(err, &pe) {
		return pe.status == http.StatusUnauthorized || pe.status == http.StatusForbidden
	}
	return false
}

// errProbeUnreachable is returned by ProbeReachable when the upstream does not
// answer like an MCP endpoint that is up.
var errProbeUnreachable = errors.New("mcp: upstream did not answer the reachability probe as expected")

// ProbeReachable checks that the upstream is up without any credential, for
// servers whose users sign in individually: an answer to an unauthenticated
// initialize request counts, either a success or a 401 with a Bearer
// challenge. Any other status, or a failure to connect, is an error. No user
// token is read or sent.
func (t *HTTPTransport) ProbeReachable(ctx context.Context) error {
	const probe = `{"jsonrpc":"2.0","id":"probe","method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"voidllm","version":"health"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, strings.NewReader(probe))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("transport: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // the body is not read
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusUnauthorized:
		for _, v := range resp.Header.Values("WWW-Authenticate") {
			if len(v) >= 6 && strings.EqualFold(v[:6], "bearer") {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: HTTP %d", errProbeUnreachable, resp.StatusCode)
}
