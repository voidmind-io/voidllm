package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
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

// UserBinding is the server configuration a user's token was issued for and
// may be sent to. The transport that sends a request passes its own binding to
// the token source, which refuses a token issued for a different one: a token
// is never released for a destination other than the one it was bound to.
type UserBinding struct {
	Issuer    string
	TokenURL  string
	ClientID  string
	Resource  string
	ServerURL string
}

// UserTokenSource supplies access tokens of individual users for servers with
// per-user OAuth. Implementations load, refresh and persist tokens; they must
// be safe for concurrent use and must never log token material.
type UserTokenSource interface {
	// AccessToken returns a usable access token of userID for serverID,
	// refreshing it when it is close to expiry. It returns an error wrapping
	// ErrUserAuthRequired when the user has no usable token.
	AccessToken(ctx context.Context, serverID, userID string, binding UserBinding) (string, error)
	// RefreshRejected is called after the upstream rejected rejectedToken with
	// HTTP 401. It returns a replacement token obtained by a refresh, or an
	// error wrapping ErrUserAuthRequired when none can be obtained.
	RefreshRejected(ctx context.Context, serverID, userID, rejectedToken string, binding UserBinding) (string, error)
}

// UserAuth identifies the user on whose behalf a request to a per-user OAuth
// server is made and where that user's token comes from.
type UserAuth struct {
	// UserID is the calling user and OrgID the organization they act from;
	// together they scope every upstream session of a per-user server.
	UserID string
	OrgID  string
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
	token, err := ua.Source.AccessToken(ctx, t.serverID, ua.UserID, t.userBinding)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", ErrUserAuthRequired
	}
	return token, nil
}

// refreshRejectedUserToken asks the token source for a replacement of the
// token the upstream rejected.
func (t *HTTPTransport) refreshRejectedUserToken(ctx context.Context, rejected string) error {
	ua, ok := UserAuthFromCtx(ctx)
	if !ok {
		return ErrUserAuthRequired
	}
	if _, err := ua.Source.RefreshRejected(ctx, t.serverID, ua.UserID, rejected, t.userBinding); err != nil {
		return err
	}
	return nil
}

// bearerOf returns the bearer token carried by req's Authorization header.
func bearerOf(req *http.Request) string {
	const prefix = "Bearer "
	h := req.Header.Get("Authorization")
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return h[len(prefix):]
	}
	return ""
}

// SetUserBinding records the binding of the server this transport sends to. It
// must be called before the transport is shared; the token source compares it
// with the binding of the user's token.
func (t *HTTPTransport) SetUserBinding(b UserBinding) { t.userBinding = b }

// sessionScopeFor returns the legacy-session scope a call uses. For a server
// with per-user OAuth it is always the calling user's own scope, whatever the
// caller passed, so no upstream session established with one user's token is
// ever reused for another user; a call without a user fails closed.
func (t *HTTPTransport) sessionScopeFor(ctx context.Context, scope SessionScope) (SessionScope, error) {
	if t.authType != AuthTypeOAuthUser {
		return scope, nil
	}
	ua, ok := UserAuthFromCtx(ctx)
	if !ok {
		return "", ErrUserAuthRequired
	}
	return UserSessionScope(ua.OrgID, ua.UserID), nil
}

// sendBuffered sends one buffered request. For a per-user server an upstream
// 401 is answered by one refresh of the user's token and one repeat of the
// request; a second rejection, or a refresh that fails, means the user has to
// sign in again. The returned response body is the caller's to close; every
// other response is drained and closed here exactly once.
func (t *HTTPTransport) sendBuffered(ctx context.Context, target string, raw []byte, hdr MapHeader) (*http.Response, error) {
	req, err := t.buildAuthedRequest(ctx, target, raw, hdr)
	if err != nil {
		return nil, err
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("transport: %w", redactRequestError(target, err))
	}
	if t.authType != AuthTypeOAuthUser || resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	discardAndClose(resp)
	if refreshErr := t.refreshRejectedUserToken(ctx, bearerOf(req)); refreshErr != nil {
		return nil, fmt.Errorf("transport: %w", refreshErr)
	}
	retry, err := t.buildAuthedRequest(ctx, target, raw, hdr)
	if err != nil {
		return nil, err
	}
	resp, err = t.client.Do(retry)
	if err != nil {
		return nil, fmt.Errorf("transport: %w", redactRequestError(target, err))
	}
	if resp.StatusCode == http.StatusUnauthorized {
		discardAndClose(resp)
		return nil, fmt.Errorf("transport: upstream rejected the user credential: %w", ErrUserAuthRequired)
	}
	return resp, nil
}

// discardAndClose reads a bounded amount of resp's body so the connection can
// be reused, then closes it.
func discardAndClose(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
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
	const probe = `{"jsonrpc":"2.0","id":"probe","method":"initialize","params":{"protocolVersion":"` + string(ProbeInitializeVersion) + `","capabilities":{},"clientInfo":{"name":"voidllm","version":"health"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint, strings.NewReader(probe))
	if err != nil {
		return fmt.Errorf("build request: %w", redactRequestError(t.endpoint, err))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := t.client.Do(req)
	if err != nil {
		return fmt.Errorf("transport: %w", redactRequestError(t.endpoint, err))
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

// sendStream sends the streaming request req, built for ctx, on the streaming
// client. The returned cancel function belongs to the response body. For a
// per-user server an upstream 401 is answered by one refresh of the user's
// token and one repeat of the request, as in sendBuffered; every rejected
// response is cancelled and closed exactly once, without reading its body, and
// nothing is retried with a cancelled context.
func (t *HTTPTransport) sendStream(ctx context.Context, target string, raw []byte, hdr MapHeader, req *http.Request) (*http.Response, context.CancelFunc, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	resp, err := t.streamClient.Do(req.WithContext(streamCtx))
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("transport: %w", redactRequestError(target, err))
	}
	if t.authType != AuthTypeOAuthUser || resp.StatusCode != http.StatusUnauthorized {
		return resp, cancel, nil
	}
	// A rejected stream is cancelled and closed at once, never drained: an
	// upstream that sends the 401 headers and then stalls must not hold the
	// retry up.
	cancel()
	_ = resp.Body.Close()
	if refreshErr := t.refreshRejectedUserToken(ctx, bearerOf(req)); refreshErr != nil {
		return nil, nil, fmt.Errorf("transport: %w", refreshErr)
	}
	retry, err := t.buildAuthedRequest(ctx, target, raw, hdr)
	if err != nil {
		return nil, nil, err
	}
	streamCtx, cancel = context.WithCancel(ctx)
	resp, err = t.streamClient.Do(retry.WithContext(streamCtx))
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("transport: %w", redactRequestError(target, err))
	}
	if resp.StatusCode == http.StatusUnauthorized {
		cancel()
		_ = resp.Body.Close()
		return nil, nil, fmt.Errorf("transport: upstream rejected the user credential: %w", ErrUserAuthRequired)
	}
	return resp, cancel, nil
}
