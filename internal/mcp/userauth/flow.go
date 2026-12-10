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
	"regexp"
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
	// CodeIssuerMismatch means the iss parameter did not match the issuer.
	CodeIssuerMismatch = "issuer_mismatch"
	// CodeExchangeFailed means the authorization code could not be exchanged.
	CodeExchangeFailed = "exchange_failed"
	// CodeServerUnavailable means the server is gone, inactive or reconfigured.
	CodeServerUnavailable = "server_unavailable"
	// CodeInternal means VoidLLM failed to store the result.
	CodeInternal = "internal_error"
)

// stateSecret is the plaintext of mcp_oauth_states.code_verifier_enc: the PKCE
// verifier and whether the authorization server promised the iss parameter.
type stateSecret struct {
	Verifier       string `json:"v"`
	IssuerRequired bool   `json:"i"`
}

// BeginResult is a started authorization.
type BeginResult struct {
	// AuthorizationURL is where the user's browser goes next.
	AuthorizationURL string
	// State is the opaque state value. The caller binds it to the user's
	// browser (see CookieName) so a callback from another browser is refused.
	State string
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
// state with an encrypted PKCE verifier and returns the authorization URL. The
// authorization server's metadata is read again so the iss parameter is
// enforced when it is promised and a stale configuration is refused.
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

	state, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	verifier, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])

	secretJSON, err := json.Marshal(stateSecret{Verifier: verifier, IssuerRequired: meta.IssParameterSupported})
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
	}, expires); err != nil {
		return nil, fmt.Errorf("store state: %w", err)
	}

	authURL, err := url.Parse(server.OAuthAuthorizationEndpoint)
	if err != nil {
		return nil, ErrServerNotReady
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", server.OAuthClientID)
	q.Set("redirect_uri", s.RedirectURI())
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
	return &BeginResult{AuthorizationURL: authURL.String(), State: state, ExpiresAt: expires}, nil
}

// CallbackParams are the values of an authorization response.
type CallbackParams struct {
	// State, Code, Iss and Error are the query parameters of the callback.
	State string
	Code  string
	Iss   string
	Error string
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
// accepted once only. Every failure maps to a fixed code; neither provider
// text nor token material leaves this function.
func (s *Service) Complete(ctx context.Context, p CallbackParams) *Completion {
	if p.State == "" {
		return &Completion{ErrorCode: CodeInvalidState}
	}
	if subtle.ConstantTimeCompare([]byte(p.BrowserBinding), []byte(p.State)) != 1 {
		return &Completion{ErrorCode: CodeBrowserMismatch}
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
	if err := json.Unmarshal([]byte(secretJSON), &secret); err != nil || secret.Verifier == "" {
		return fail(CodeInternal)
	}

	server, err := s.lookupServer(ctx, st.ServerID)
	if err != nil || !server.IsActive || server.AuthType != mcp.AuthTypeOAuthUser || !server.UsableByUser(st.UserID, st.OrgID) {
		return fail(CodeServerUnavailable)
	}

	if p.Error != "" {
		if p.Error == "access_denied" {
			return fail(CodeAccessDenied)
		}
		return fail(CodeProviderError)
	}
	if p.Iss != "" && p.Iss != server.OAuthIssuer {
		return fail(CodeIssuerMismatch)
	}
	if p.Iss == "" && secret.IssuerRequired {
		return fail(CodeIssuerMismatch)
	}
	if p.Code == "" {
		return fail(CodeProviderError)
	}

	clientSecret, err := s.serverClientSecret(server)
	if err != nil {
		return fail(CodeInternal)
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {p.Code},
		"redirect_uri":  {s.RedirectURI()},
		"code_verifier": {secret.Verifier},
	}
	if server.OAuthResource != "" {
		form.Set("resource", server.OAuthResource)
	}
	tok, err := s.postToken(ctx, server.OAuthTokenURL, server.OAuthClientID, clientSecret, form)
	if err != nil {
		s.log.LogAttrs(ctx, slog.LevelWarn, "mcp oauth: code exchange failed",
			slog.String("server_id", server.ID), slog.String("reason", describeTokenError(err)))
		return fail(CodeExchangeFailed)
	}

	if err := s.storeGrant(ctx, server, st.UserID, tok); err != nil {
		s.log.LogAttrs(ctx, slog.LevelError, "mcp oauth: store tokens",
			slog.String("server_id", server.ID), slog.String("error", err.Error()))
		return fail(CodeInternal)
	}
	s.forget(server.ID, st.UserID)
	s.emit(Event{Kind: EventConnect, ServerID: server.ID, UserID: st.UserID, OrgID: st.OrgID})
	return done
}

// storeGrant encrypts and stores the token response of a code exchange.
func (s *Service) storeGrant(ctx context.Context, server *db.MCPServer, userID string, tok *tokenResponse) error {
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
	}
	if tok.RefreshToken != "" {
		enc, encErr := crypto.EncryptString(tok.RefreshToken, s.encKey, tokenAAD(server.ID, userID))
		if encErr != nil {
			return errors.New("encrypt refresh token")
		}
		row.RefreshTokenEnc = &enc
	}
	return s.db.UpsertMCPUserToken(ctx, row)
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

// tokenError is a failed token endpoint call. It carries the HTTP status and,
// when it has the shape of an RFC 6749 error code, that code; nothing else of
// the response.
type tokenError struct {
	status int
	code   string
}

// Error implements error.
func (e *tokenError) Error() string {
	if e.status == 0 {
		return "token endpoint request failed"
	}
	if e.code != "" {
		return fmt.Sprintf("token endpoint returned HTTP %d (%s)", e.status, e.code)
	}
	return fmt.Sprintf("token endpoint returned HTTP %d", e.status)
}

// definitive reports whether the endpoint refused the grant, as opposed to
// being unreachable or failing.
func (e *tokenError) definitive() bool {
	return e.status >= 400 && e.status < 500 && e.status != http.StatusRequestTimeout && e.status != http.StatusTooManyRequests
}

func describeTokenError(err error) string {
	var te *tokenError
	if errors.As(err, &te) {
		return te.Error()
	}
	return "token request failed"
}

var errorCodeRe = regexp.MustCompile(`^[a-z_]{1,40}$`)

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
		var e struct {
			Error string `json:"error"`
		}
		code := ""
		if json.Unmarshal(body, &e) == nil && errorCodeRe.MatchString(e.Error) {
			code = e.Error
		}
		return nil, &tokenError{status: resp.StatusCode, code: code}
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
