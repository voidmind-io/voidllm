package userauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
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

// Errors returned by Begin.
var (
	// ErrNotEnabled is returned when server.public_url is not configured.
	ErrNotEnabled = errors.New("per-user oauth requires server.public_url")
	// ErrServerNotReady is returned when the server's OAuth configuration has
	// not been discovered or has changed since.
	ErrServerNotReady = errors.New("mcp server oauth configuration is not ready")
	// ErrNoAccess is returned by Begin when the user's access to the server
	// ended, or the server was deactivated, before the sign-in could be stored.
	ErrNoAccess = errors.New("user may not sign in to this mcp server")
	// ErrClientRegistrationChanged is returned by Begin when a server that
	// chooses its client automatically would choose another one now (the
	// client metadata document became public or stopped being public, or its
	// URL changed). It wraps ErrServerNotReady.
	ErrClientRegistrationChanged = fmt.Errorf("%w: client registration changed, run discovery again", ErrServerNotReady)
)

// Failure codes of the callback. They are fixed strings, safe to put in a
// redirect URL; provider supplied text is never forwarded.
const (
	// CodeInvalidState means the state is unknown, expired or already used.
	CodeInvalidState = "invalid_state"
	// CodeBrowserMismatch means the callback came from a browser that did not
	// start the authorization.
	CodeBrowserMismatch = "browser_mismatch"
	// CodeAccessDenied means the user or the provider declined the request.
	CodeAccessDenied = "access_denied"
	// CodeProviderError means the provider reported an error.
	CodeProviderError = "provider_error"
	// CodeIssuerMismatch means the iss parameter, or the issuer-specific
	// callback it arrived on, did not match the authorization server the
	// sign-in was started with (RFC 9207, RFC 9700 section 4.4).
	CodeIssuerMismatch = "issuer_mismatch"
	// CodeExchangeFailed means the authorization code could not be exchanged.
	CodeExchangeFailed = "exchange_failed"
	// CodeServerUnavailable means the server is gone, inactive or not usable
	// by the user any more.
	CodeServerUnavailable = "server_unavailable"
	// CodeServerChanged means the server's OAuth configuration changed after
	// the sign-in was started.
	CodeServerChanged = "server_changed"
	// CodeInternal means VoidLLM failed to store the result.
	CodeInternal = "internal_error"
)

// stateSecret is the plaintext of mcp_oauth_states.code_verifier_enc. It pins
// the whole authorization transaction at Begin: the callback exchanges the code
// only with these values and only while the server still has them.
type stateSecret struct {
	Verifier string `json:"v"`
	// IssuerRequired is set when the authorization server promised the iss
	// response parameter.
	IssuerRequired bool   `json:"i"`
	Issuer         string `json:"iss"`
	AuthEndpoint   string `json:"ae"`
	TokenEndpoint  string `json:"te"`
	ClientID       string `json:"ci"`
	ClientMode     string `json:"cm"`
	Resource       string `json:"rs"`
	RedirectURI    string `json:"ru"`
	Scopes         string `json:"sc"`
	// Generation is the server's OAuth generation at Begin.
	Generation int64 `json:"g"`
	// BrowserHash is the SHA-256 hex digest of the random value bound to the
	// starting browser by a cookie.
	BrowserHash string `json:"bh"`
}

// BeginResult is a started authorization.
type BeginResult struct {
	// AuthorizationURL is where the user's browser goes next.
	AuthorizationURL string
	// State is the opaque state value sent to the authorization server.
	State string
	// BrowserBinding is an independent random value the caller sets as a cookie
	// named CookieName(State) so a callback from another browser is refused. It
	// is unrelated to State and only its hash is stored.
	BrowserBinding string
	// ExpiresAt is when the authorization stops being accepted.
	ExpiresAt time.Time
}

// CookieName returns the name of the browser binding cookie of a state.
func CookieName(state string) string {
	return "vl_mcp_oauth_" + hashState(state)[:16]
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Begin starts an authorization of userID for server: it stores a single-use
// state whose encrypted blob pins the issuer, endpoints, client, resource,
// redirect URI, scopes and server generation, and returns the authorization
// URL. The authorization server's metadata is read again so a stale
// configuration is refused and the iss parameter is enforced when promised.
func (s *Service) Begin(ctx context.Context, server *db.MCPServer, userID, orgID, redirectPath string) (*BeginResult, error) {
	if !s.Enabled() {
		return nil, ErrNotEnabled
	}
	if server.AuthType != mcp.AuthTypeOAuthUser || server.OAuthIssuer == "" || server.OAuthAuthorizationEndpoint == "" ||
		server.OAuthTokenURL == "" || server.OAuthClientID == "" {
		return nil, ErrServerNotReady
	}
	meta, err := s.fetchAuthorizationServer(ctx, server.OAuthIssuer)
	if err != nil {
		return nil, fmt.Errorf("%w: authorization server unreachable", ErrServerNotReady)
	}
	if meta.AuthorizationEndpoint != server.OAuthAuthorizationEndpoint || meta.TokenEndpoint != server.OAuthTokenURL {
		return nil, fmt.Errorf("%w: authorization server endpoints changed, run discovery again", ErrServerNotReady)
	}
	if server.OAuthClientMode == ClientModeCIMD && !meta.IssParameterSupported {
		return nil, fmt.Errorf("%w: the authorization server no longer returns the iss parameter, which the client metadata document requires; run discovery again", ErrServerNotReady)
	}

	// A client metadata document client is only as good as the document URL it
	// names: when that URL changed, the stored client id is stale whatever the
	// preference is. With an automatic preference it also goes stale when the
	// document stopped being public. Neither is used silently; the
	// administrator runs discovery, which applies the current choice. A
	// dynamically registered client is never rejected here: its registration
	// is verified below and keeps working whatever the provider advertises now.
	if server.OAuthClientMode == ClientModeCIMD &&
		(server.OAuthClientID != s.ClientMetadataURL() ||
			effectiveAuto(server.OAuthClientRegistration) && !s.ClientMetadataPublic(ctx)) {
		return nil, ErrClientRegistrationChanged
	}

	redirectURI := s.RedirectURIFor(server.OAuthIssuer, meta.IssParameterSupported)
	// Never send a redirect URI nobody registered. A dynamically registered
	// client is valid for the redirect URI it was registered with. A client
	// the administrator entered was registered upstream for the redirect URI
	// shown at the last discovery; when the URI a sign-in would send differs
	// (a new public URL, an authorization server that started or stopped
	// returning iss), the administrator has to register the new one first. The
	// client metadata document is one fixed client whose redirect URI the
	// document itself lists.
	switch server.OAuthClientMode {
	case ClientModeDCR:
		reg, regErr := s.db.GetMCPOAuthClient(ctx, server.ID, server.OAuthIssuer)
		if regErr != nil || reg.ClientID != server.OAuthClientID || reg.RedirectURI != redirectURI {
			return nil, fmt.Errorf("%w: the client is not registered for the redirect URI this sign-in would send, run discovery again", ErrServerNotReady)
		}
	case ClientModeManual:
		if server.OAuthRedirectURI != redirectURI {
			return nil, fmt.Errorf("%w: the redirect URI changed to %s; register it for the client at the authorization server and run discovery again", ErrServerNotReady, redirectURI)
		}
	}

	state, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	verifier, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	browser, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])

	secretJSON, err := json.Marshal(stateSecret{
		Verifier:       verifier,
		IssuerRequired: meta.IssParameterSupported,
		Issuer:         server.OAuthIssuer,
		AuthEndpoint:   server.OAuthAuthorizationEndpoint,
		TokenEndpoint:  server.OAuthTokenURL,
		ClientID:       server.OAuthClientID,
		ClientMode:     server.OAuthClientMode,
		Resource:       server.OAuthResource,
		RedirectURI:    redirectURI,
		Scopes:         server.OAuthScopes,
		Generation:     server.OAuthGeneration,
		BrowserHash:    hashState(browser),
	})
	if err != nil {
		return nil, errors.New("encode state secret")
	}
	stateHash := hashState(state)
	enc, err := crypto.EncryptString(string(secretJSON), s.encKey, stateAAD(stateHash))
	if err != nil {
		return nil, errors.New("encrypt state secret")
	}
	expires := s.now().Add(StateTTL)
	if _, err := s.db.CreateMCPOAuthState(ctx, stateHash, db.MCPOAuthState{
		ServerID:        server.ID,
		UserID:          userID,
		OrgID:           orgID,
		CodeVerifierEnc: enc,
		RedirectPath:    redirectPath,
	}, expires, server.OAuthGeneration); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, ErrNoAccess
		}
		if errors.Is(err, db.ErrOAuthGenerationChanged) {
			return nil, fmt.Errorf("%w: the server changed while the sign-in was starting", ErrServerNotReady)
		}
		return nil, fmt.Errorf("store state: %w", err)
	}

	authURL, err := url.Parse(server.OAuthAuthorizationEndpoint)
	if err != nil {
		return nil, ErrServerNotReady
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", server.OAuthClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	if server.OAuthResource != "" {
		q.Set("resource", server.OAuthResource)
	}
	if server.OAuthScopes != "" {
		q.Set("scope", server.OAuthScopes)
	}
	authURL.RawQuery = q.Encode()
	return &BeginResult{AuthorizationURL: authURL.String(), State: state, BrowserBinding: browser, ExpiresAt: expires}, nil
}

// CallbackParams are the values of an authorization response.
type CallbackParams struct {
	// State, Code, Iss and Error are the query parameters of the callback.
	State string
	Code  string
	Iss   string
	Error string
	// IssuerKey is the issuer key of the callback path the response arrived on,
	// empty for the plain callback path.
	IssuerKey string
	// BrowserBinding is the value of the browser binding cookie.
	BrowserBinding string
}

// Completion is the outcome of a callback.
type Completion struct {
	// ServerID is the server the authorization was for; empty when the state
	// was not accepted.
	ServerID string
	// UserID and OrgID identify the user who started the authorization.
	UserID string
	OrgID  string
	// RedirectPath is the UI path stored with the state.
	RedirectPath string
	// ErrorCode is empty on success, otherwise one of the Code constants.
	ErrorCode string
}

// Complete finishes an authorization. The state is consumed first and is
// accepted once only. The code is exchanged only with the values pinned at
// Begin. Every failure maps to a fixed code; neither provider text nor token
// material leaves this function.
func (s *Service) Complete(ctx context.Context, p CallbackParams) *Completion {
	if p.State == "" {
		return &Completion{ErrorCode: CodeInvalidState}
	}
	stateHash := hashState(p.State)
	st, err := s.db.ConsumeMCPOAuthState(ctx, stateHash, s.now())
	if err != nil {
		if !errors.Is(err, db.ErrNotFound) {
			s.log.LogAttrs(ctx, slog.LevelError, "mcp oauth: consume state", slog.String("error", err.Error()))
			return &Completion{ErrorCode: CodeInternal}
		}
		return &Completion{ErrorCode: CodeInvalidState}
	}
	done := &Completion{ServerID: st.ServerID, UserID: st.UserID, OrgID: st.OrgID, RedirectPath: st.RedirectPath}
	fail := func(code string) *Completion {
		done.ErrorCode = code
		return done
	}

	secretJSON, err := crypto.DecryptString(st.CodeVerifierEnc, s.encKey, stateAAD(stateHash))
	if err != nil {
		return fail(CodeInternal)
	}
	var secret stateSecret
	if err := json.Unmarshal([]byte(secretJSON), &secret); err != nil || secret.Verifier == "" || secret.Issuer == "" {
		return fail(CodeInternal)
	}

	// Only the browser that started the sign-in may finish it.
	if p.BrowserBinding == "" || subtle.ConstantTimeCompare([]byte(hashState(p.BrowserBinding)), []byte(secret.BrowserHash)) != 1 {
		return fail(CodeBrowserMismatch)
	}

	// Mix-up defence (RFC 9207, RFC 9700 section 4.4), before anything in the
	// response is interpreted, error responses included: the response must
	// come from the authorization server this sign-in was started with, by
	// exact string comparison, and on the callback path of that issuer.
	if !s.issuerMatches(&secret, p) {
		return fail(CodeIssuerMismatch)
	}

	if p.Error != "" {
		if p.Error == "access_denied" {
			return fail(CodeAccessDenied)
		}
		return fail(CodeProviderError)
	}
	if p.Code == "" {
		return fail(CodeProviderError)
	}

	server, err := s.db.GetMCPServer(ctx, st.ServerID)
	if err != nil || !server.IsActive || server.AuthType != mcp.AuthTypeOAuthUser || !server.UsableByUser(st.UserID, st.OrgID) {
		return fail(CodeServerUnavailable)
	}
	if !secret.matches(server) {
		return fail(CodeServerChanged)
	}
	// Access may have ended since the sign-in started. It is checked before the
	// code is exchanged, and again in the transaction that stores the grant.
	if err := s.db.CheckMCPSignInAccess(ctx, server.ID, st.UserID, st.OrgID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return fail(CodeServerUnavailable)
		}
		s.log.LogAttrs(ctx, slog.LevelError, "mcp oauth: check sign-in access",
			slog.String("server_id", server.ID), slog.String("error", err.Error()))
		return fail(CodeInternal)
	}

	clientSecret, err := s.serverClientSecret(server)
	if err != nil {
		return fail(CodeInternal)
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {p.Code},
		"redirect_uri":  {secret.RedirectURI},
		"code_verifier": {secret.Verifier},
	}
	if secret.Resource != "" {
		form.Set("resource", secret.Resource)
	}
	tok, err := s.postToken(ctx, secret.TokenEndpoint, secret.ClientID, clientSecret, form)
	if err != nil {
		s.log.LogAttrs(ctx, slog.LevelWarn, "mcp oauth: code exchange failed",
			slog.String("server_id", server.ID), slog.String("reason", describeTokenError(err)))
		return fail(CodeExchangeFailed)
	}

	if err := s.storeGrant(ctx, server, st.UserID, st.OrgID, tok, secret.Generation); err != nil {
		switch {
		case errors.Is(err, db.ErrOAuthGenerationChanged):
			// The server was reconfigured while the code was being exchanged:
			// nothing is written.
			return fail(CodeServerChanged)
		case errors.Is(err, db.ErrNotFound):
			return fail(CodeServerUnavailable)
		}
		s.log.LogAttrs(ctx, slog.LevelError, "mcp oauth: store tokens",
			slog.String("server_id", server.ID), slog.String("error", err.Error()))
		return fail(CodeInternal)
	}
	s.forget(server.ID, st.UserID)
	// The event belongs to the organization of the server, not to the one the
	// sign-in was started from.
	var serverOrg string
	if server.OrgID != nil {
		serverOrg = *server.OrgID
	}
	s.emit(Event{Kind: EventConnect, ServerID: server.ID, UserID: st.UserID, OrgID: serverOrg})
	return done
}

// issuerMatches applies the RFC 9207 checks against the pinned issuer. When
// the authorization server promised the iss parameter it must be present;
// when it is present at all it must equal the issuer exactly. A server that
// does not return iss is bound to its own issuer-specific callback path
// instead, so a response of another authorization server cannot be mistaken
// for it.
func (s *Service) issuerMatches(secret *stateSecret, p CallbackParams) bool {
	if secret.IssuerRequired && p.Iss == "" {
		return false
	}
	if p.Iss != "" && p.Iss != secret.Issuer {
		return false
	}
	wantKey := ""
	if !secret.IssuerRequired {
		wantKey = IssuerKey(secret.Issuer)
	}
	return p.IssuerKey == wantKey
}

// matches reports whether server still has the configuration the
// authorization was started with.
func (secret *stateSecret) matches(server *db.MCPServer) bool {
	return server.OAuthGeneration == secret.Generation &&
		server.OAuthIssuer == secret.Issuer &&
		server.OAuthAuthorizationEndpoint == secret.AuthEndpoint &&
		server.OAuthTokenURL == secret.TokenEndpoint &&
		server.OAuthClientID == secret.ClientID &&
		server.OAuthClientMode == secret.ClientMode &&
		server.OAuthResource == secret.Resource &&
		server.OAuthScopes == secret.Scopes
}

// storeGrant encrypts and stores the token response of a code exchange.
// The write is conditional on the server still having the OAuth generation the
// sign-in was pinned to.
func (s *Service) storeGrant(ctx context.Context, server *db.MCPServer, userID, orgID string, tok *tokenResponse, generation int64) error {
	access, err := crypto.EncryptString(tok.AccessToken, s.encKey, tokenAAD(server.ID, userID))
	if err != nil {
		return errors.New("encrypt access token")
	}
	row := db.MCPUserToken{
		ServerID:       server.ID,
		UserID:         userID,
		AccessTokenEnc: access,
		TokenType:      "Bearer",
		Scopes:         firstNonEmpty(tok.Scope, server.OAuthScopes),
		ExpiresAt:      s.expiryOf(tok),
		Binding:        server.OAuthUserBinding(),
		Status:         db.MCPUserTokenConnected,
		SignInOrgID:    orgID,
	}
	if tok.RefreshToken != "" {
		enc, encErr := crypto.EncryptString(tok.RefreshToken, s.encKey, tokenAAD(server.ID, userID))
		if encErr != nil {
			return errors.New("encrypt refresh token")
		}
		row.RefreshTokenEnc = &enc
	}
	return s.db.UpsertMCPUserToken(ctx, row, generation)
}

func (s *Service) expiryOf(tok *tokenResponse) *string {
	if tok.ExpiresIn <= 0 {
		return nil
	}
	v := db.FormatTimestamp(s.now().Add(time.Duration(tok.ExpiresIn) * time.Second))
	return &v
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// serverClientSecret returns the decrypted client secret of server, or empty
// for a public client.
func (s *Service) serverClientSecret(server *db.MCPServer) (string, error) {
	if server.OAuthClientSecretEnc == nil || *server.OAuthClientSecretEnc == "" {
		return "", nil
	}
	secret, err := crypto.DecryptString(*server.OAuthClientSecretEnc, s.encKey, serverAAD(server.ID))
	if err != nil {
		return "", errors.New("decrypt client secret")
	}
	return secret, nil
}

// tokenResponse is the subset of an RFC 6749 token response that is used.
type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	ExpiresIn    int64  `json:"expires_in"`
}

// tokenError is a failed token endpoint call. It carries the HTTP status only:
// nothing the provider sent, including its error codes, is kept or logged.
type tokenError struct {
	status int
}

// Error implements error.
func (e *tokenError) Error() string {
	if e.status == 0 {
		return "token endpoint request failed"
	}
	return fmt.Sprintf("token endpoint returned HTTP %d", e.status)
}

// definitive reports whether the endpoint refused the grant, as opposed to
// being unreachable or failing.
func (e *tokenError) definitive() bool {
	return e.status >= 400 && e.status < 500 && e.status != http.StatusRequestTimeout && e.status != http.StatusTooManyRequests
}

// describeTokenError reduces a token endpoint failure to a fixed category
// that is safe to log: never a provider supplied value.
func describeTokenError(err error) string {
	var te *tokenError
	switch {
	case !errors.As(err, &te) || te.status == 0:
		return "unreachable"
	case te.definitive():
		return "refused"
	default:
		return "failed"
	}
}

// postToken sends form to tokenURL, authenticating the client with HTTP basic
// when it has a secret and with client_id in the body otherwise.
func (s *Service) postToken(ctx context.Context, tokenURL, clientID, clientSecret string, form url.Values) (*tokenResponse, error) {
	if clientSecret == "" {
		form.Set("client_id", clientID)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, &tokenError{}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if clientSecret != "" {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(clientSecret))
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, &tokenError{}
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response body
	body, err := readCapped(resp.Body)
	if err != nil {
		return nil, &tokenError{status: resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &tokenError{status: resp.StatusCode}
	}
	var tok tokenResponse
	if err := decodeJSON(body, &tok); err != nil || tok.AccessToken == "" {
		return nil, &tokenError{status: resp.StatusCode}
	}
	if tok.TokenType != "" && !strings.EqualFold(tok.TokenType, "bearer") {
		return nil, &tokenError{status: resp.StatusCode}
	}
	return &tok, nil
}

// effectiveAuto reports whether the stored client registration preference is
// automatic; an empty value counts as automatic.
func effectiveAuto(preference string) bool {
	return preference == "" || preference == db.OAuthClientRegistrationAuto
}
