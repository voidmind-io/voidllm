package mcp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// errDiscoveryResponseDecodeFailed and errTokenResponseDecodeFailed are
// returned in place of the raw encoding/json error whenever
// discoverTokenURL's or fetchToken's own body fails to decode as JSON — see
// each call site's own comment for why. encoding/json's own SyntaxError and
// UnmarshalTypeError messages can quote a fragment of the offending input
// (e.g. "invalid character '<' looking for beginning of value"), which here
// would be response content from an authorization server VoidLLM does not
// control (docs/mcp-v2.md review round, Fund 4).
var (
	errDiscoveryResponseDecodeFailed = errors.New("mcp: oauth discovery response is not valid JSON")
	errTokenResponseDecodeFailed     = errors.New("mcp: oauth token response is not valid JSON")
)

// OAuthConfig holds the Client Credentials Flow configuration for an MCP server.
type OAuthConfig struct {
	// TokenURL is the OAuth2 token endpoint (must use HTTPS). Optional when
	// ServerURL is set — auto-discovery is attempted via RFC 8414 when empty.
	TokenURL string
	// ServerURL is the base URL of the MCP server. Used for RFC 8414 token
	// endpoint auto-discovery when TokenURL is empty.
	ServerURL string
	// ClientID is the OAuth2 client identifier.
	ClientID string
	// ClientSecret is the plaintext (decrypted) OAuth2 client secret.
	ClientSecret string
	// Scopes is an optional space-separated list of OAuth2 scopes to request.
	Scopes string
}

// cachedToken holds an access token alongside its expiry time.
type cachedToken struct {
	accessToken string
	expiresAt   time.Time
}

// OAuthTokenManager caches and refreshes OAuth2 access tokens for MCP servers
// using the Client Credentials Flow (RFC 6749 Section 4.4). All methods are
// safe for concurrent use.
type OAuthTokenManager struct {
	mu sync.RWMutex
	// tokens is keyed by tokenKey (server ID plus a fingerprint of the
	// configuration the token was granted for).
	tokens map[string]*cachedToken
	// gens counts evictions per server ID. A grant that started before an
	// eviction is never stored.
	gens map[string]uint64
	// inflight lists the singleflight keys currently running per server ID so
	// Evict can detach them.
	inflight map[string]map[string]int
	// fpKey keys the configuration fingerprint HMAC. It is random per manager,
	// so fingerprints are never comparable across processes or restarts and
	// do not expose the client secret.
	fpKey  []byte
	client *http.Client
	flight singleflight.Group
}

// NewOAuthTokenManager creates a token manager with the given HTTP client.
// When client is nil a default client with a 30-second timeout is used whose
// transport refuses connections to internal addresses (NewSSRFSafeTransport
// with the zero SSRFPolicy).
//
// The manager works on its own copy of the client with redirects disabled: a
// 3xx response from an authorization server is treated as a failure and never
// followed, so a token request body (which carries the client secret) is only
// ever sent to the configured endpoint.
func NewOAuthTokenManager(client *http.Client) *OAuthTokenManager {
	if client == nil {
		client = &http.Client{Transport: NewSSRFSafeTransport(SSRFPolicy{}), Timeout: 30 * time.Second}
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	fpKey := make([]byte, 32)
	if _, err := rand.Read(fpKey); err != nil {
		// crypto/rand does not fail on supported platforms; fall back to a
		// fixed key only for fingerprint separation, which stays correct
		// because fingerprints are compared, never trusted.
		fpKey = []byte("voidllm-oauth-fingerprint")
	}
	return &OAuthTokenManager{
		tokens:   make(map[string]*cachedToken),
		gens:     make(map[string]uint64),
		inflight: make(map[string]map[string]int),
		fpKey:    fpKey,
		client:   &noRedirect,
	}
}

// tokenKey returns the cache and singleflight key for a server, its current
// eviction generation, and the configuration a grant is made with. The
// configuration part is an HMAC over the length-prefixed token URL, server URL,
// client ID, scopes and client secret, so no delimiter collisions are possible,
// a token granted for one configuration is never served for another, and no
// plaintext secret appears in a key. Including the generation keeps a caller
// that registered before an Evict from sharing a grant with a later caller.
func (m *OAuthTokenManager) tokenKey(serverID string, gen uint64, cfg OAuthConfig) string {
	mac := hmac.New(sha256.New, m.fpKey)
	var n [8]byte
	for _, part := range []string{cfg.TokenURL, cfg.ServerURL, cfg.ClientID, cfg.Scopes, cfg.ClientSecret} {
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		mac.Write(n[:])
		mac.Write([]byte(part))
	}
	return serverID + "\x00" + strconv.FormatUint(gen, 10) + "\x00" + hex.EncodeToString(mac.Sum(nil))
}

// GetToken returns a valid access token for the server identified by serverID.
// Cached tokens are reused until they expire. Expired or missing tokens trigger
// a new Client Credentials grant. Concurrent callers for the same serverID are
// deduplicated via singleflight — only one fetch runs at a time.
func (m *OAuthTokenManager) GetToken(ctx context.Context, serverID string, cfg OAuthConfig) (string, error) {
	if cfg.TokenURL != "" && !strings.HasPrefix(strings.ToLower(cfg.TokenURL), "https://") {
		return "", fmt.Errorf("oauth token_url must use HTTPS")
	}

	// Fast path: read lock only, no contention with other readers.
	m.mu.RLock()
	gen := m.gens[serverID]
	key := m.tokenKey(serverID, gen, cfg)
	if t, ok := m.tokens[key]; ok && time.Now().Before(t.expiresAt) {
		m.mu.RUnlock()
		return t.accessToken, nil
	}
	m.mu.RUnlock()

	m.mu.Lock()
	if m.gens[serverID] != gen {
		// An Evict ran between the two lock sections: recompute for the new generation.
		gen = m.gens[serverID]
		key = m.tokenKey(serverID, gen, cfg)
	}
	if m.inflight[serverID] == nil {
		m.inflight[serverID] = make(map[string]int)
	}
	m.inflight[serverID][key]++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		if m.inflight[serverID][key]--; m.inflight[serverID][key] <= 0 {
			delete(m.inflight[serverID], key)
		}
		if len(m.inflight[serverID]) == 0 {
			delete(m.inflight, serverID)
		}
		m.mu.Unlock()
	}()

	// Slow path: singleflight deduplicates concurrent fetches for the same
	// server and configuration.
	v, err, _ := m.flight.Do(key, func() (any, error) {
		// Double-check under read lock; another goroutine may have populated the
		// cache while this one was waiting for the singleflight slot.
		m.mu.RLock()
		if t, ok := m.tokens[key]; ok && time.Now().Before(t.expiresAt) {
			m.mu.RUnlock()
			return t.accessToken, nil
		}
		m.mu.RUnlock()

		tokenURL := cfg.TokenURL
		if tokenURL == "" && cfg.ServerURL != "" {
			discovered, discErr := m.discoverTokenURL(ctx, cfg.ServerURL)
			if discErr != nil {
				return nil, fmt.Errorf("oauth token_url not configured and auto-discovery failed: %w", discErr)
			}
			tokenURL = discovered
		}
		if tokenURL == "" {
			return nil, fmt.Errorf("oauth token_url is empty and no server URL available for auto-discovery")
		}

		token, expiresIn, err := m.fetchToken(ctx, tokenURL, cfg)
		if err != nil {
			return nil, err
		}

		// Cache with 30-second buffer before actual expiry to account for clock skew
		// and token validation overhead on the upstream server.
		expiry := time.Now().Add(time.Duration(expiresIn)*time.Second - 30*time.Second)
		if expiry.Before(time.Now()) {
			expiry = time.Now().Add(30 * time.Second) // minimum 30-second cache
		}

		// A grant that began before an Evict belongs to a configuration that
		// may no longer exist; hand it to its own caller but never cache it.
		m.mu.Lock()
		if m.gens[serverID] == gen {
			m.tokens[key] = &cachedToken{accessToken: token, expiresAt: expiry}
		}
		m.mu.Unlock()

		return token, nil
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

// Evict removes every cached token for the given server ID, whatever
// configuration it was granted for, and detaches grants that are still in
// flight so their result is neither cached nor shared with later callers. It
// is a no-op for a server with nothing cached. Call this on server deletion or
// credential rotation to force a fresh grant on the next GetToken call.
func (m *OAuthTokenManager) Evict(serverID string) {
	prefix := serverID + "\x00"
	m.mu.Lock()
	m.gens[serverID]++
	for key := range m.tokens {
		if strings.HasPrefix(key, prefix) {
			delete(m.tokens, key)
		}
	}
	for key := range m.inflight[serverID] {
		m.flight.Forget(key)
	}
	m.mu.Unlock()
}

// oauthResponseMaxBytes bounds discoverTokenURL's and fetchToken's reads of
// an authorization server's response body, to prevent OOM on a misbehaving
// or malicious endpoint. Both call sites give the underlying LimitReader
// oauthResponseMaxBytes+1, one byte more than this ceiling, and reject the
// read outright when the result comes back that one byte too long — the
// same +1 trick rawPost uses (internal/mcp/http_transport.go's
// rawPostMaxBodyBytes) and for the identical reason: reading exactly
// oauthResponseMaxBytes would make a response that fits EXACTLY at the limit
// indistinguishable from one truncated at it, both coming back as a
// len(body) == oauthResponseMaxBytes read with no error. Before this fix, a
// response exceeding the limit was silently truncated and the truncated
// bytes handed to json.Unmarshal as if they were the complete document,
// rather than rejected outright (docs/mcp-v2.md, Fund 7's sibling pattern).
const oauthResponseMaxBytes int64 = 1 << 20 // 1 MiB

// discoverTokenURL attempts RFC 8414 OAuth Authorization Server Metadata
// discovery at serverURL/.well-known/oauth-authorization-server and returns
// the token_endpoint from the response.
func (m *OAuthTokenManager) discoverTokenURL(ctx context.Context, serverURL string) (string, error) {
	server, serverErr := url.Parse(serverURL)
	if serverErr != nil || !strings.EqualFold(server.Scheme, "https") {
		return "", fmt.Errorf("discovery requires an https server url; configure oauth_token_url")
	}
	base := strings.TrimSuffix(serverURL, "/")
	wellKnownURL := base + "/.well-known/oauth-authorization-server"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, wellKnownURL, nil)
	if err != nil {
		return "", fmt.Errorf("build discovery request: %w", redactRequestError(wellKnownURL, err))
	}
	req.Header.Set("Accept", "application/json")

	resp, err := m.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("discovery request failed: %w", redactRequestError(wellKnownURL, err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("discovery endpoint returned %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, oauthResponseMaxBytes+1))
	if err != nil {
		return "", fmt.Errorf("read discovery response: %w", redactRequestError(wellKnownURL, err))
	}
	if int64(len(body)) > oauthResponseMaxBytes {
		return "", fmt.Errorf("discovery response exceeds %d byte limit", oauthResponseMaxBytes)
	}

	var meta struct {
		TokenEndpoint string `json:"token_endpoint"`
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		// err's own message is never returned here — see
		// errDiscoveryResponseDecodeFailed's doc for why.
		return "", errDiscoveryResponseDecodeFailed
	}
	if meta.TokenEndpoint == "" {
		return "", fmt.Errorf("no token_endpoint in discovery response")
	}
	if !strings.HasPrefix(meta.TokenEndpoint, "https://") {
		return "", fmt.Errorf("discovered token_endpoint must use HTTPS")
	}
	// The discovered endpoint receives the client secret, so it must live on
	// the MCP server's own host. A deployment whose authorization server is
	// elsewhere configures oauth_token_url explicitly.
	endpoint, endpointErr := url.Parse(meta.TokenEndpoint)
	if endpointErr != nil || endpoint.Hostname() == "" || originOf(endpoint) != originOf(server) {
		return "", fmt.Errorf("discovered token_endpoint is not on the server origin; configure oauth_token_url")
	}
	return meta.TokenEndpoint, nil
}

// originOf returns the scheme, lower-cased host and effective port of u, the
// unit discovered endpoints are compared by.
func originOf(u *url.URL) string {
	port := u.Port()
	if port == "" && strings.EqualFold(u.Scheme, "https") {
		port = "443"
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// fetchToken performs a Client Credentials grant against tokenURL and returns
// the access token together with the server-advertised expiry in seconds. A
// default of 3600 seconds is used when the server omits expires_in.
func (m *OAuthTokenManager) fetchToken(ctx context.Context, tokenURL string, cfg OAuthConfig) (token string, expiresIn int64, err error) {
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {cfg.ClientID},
		"client_secret": {cfg.ClientSecret},
	}
	if cfg.Scopes != "" {
		form.Set("scope", cfg.Scopes)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL,
		strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("build token request: %w", redactRequestError(tokenURL, err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	resp, err := m.client.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("token request failed: %w", redactRequestError(tokenURL, err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Discard the body — error response content must not be forwarded as it
		// may contain sensitive information from the upstream authorization server.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return "", 0, fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, oauthResponseMaxBytes+1))
	if err != nil {
		return "", 0, fmt.Errorf("read token response: %w", redactRequestError(tokenURL, err))
	}
	if int64(len(body)) > oauthResponseMaxBytes {
		return "", 0, fmt.Errorf("token response exceeds %d byte limit", oauthResponseMaxBytes)
	}

	var tokenResp struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokenResp); err != nil {
		// err's own message is never returned here — see
		// errTokenResponseDecodeFailed's doc for why.
		return "", 0, errTokenResponseDecodeFailed
	}
	if tokenResp.AccessToken == "" {
		return "", 0, fmt.Errorf("token response missing access_token")
	}

	expiresIn = tokenResp.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 3600 // default 1 hour when the server does not advertise expiry
	}

	return tokenResp.AccessToken, expiresIn, nil
}
