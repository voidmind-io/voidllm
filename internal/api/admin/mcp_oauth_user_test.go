package admin_test

// Tests for per-user OAuth sign-in of MCP servers (auth type oauth_user):
// REST rules, the connect/callback flow, token isolation between users, the
// connect error for unconnected callers and what never reaches logs or URLs.
// Real SQLite; a TLS test server plays the authorization server and a plain
// test server the MCP upstream.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

const oauthPublicURL = "https://voidllm.example"

// oauthWorld is a TLS authorization server (which also serves the protected
// resource metadata and a 401 MCP endpoint for discovery) plus a plain MCP
// upstream that accepts the access tokens the authorization server issued.
type oauthWorld struct {
	t   *testing.T
	as  *httptest.Server
	mcp *httptest.Server

	mu        sync.Mutex
	counter   int
	codes     map[string]worldCode // code -> grant
	tokens    map[string]string    // access token -> subject
	refreshes map[string]string    // refresh token -> subject
	rejectOne map[string]bool      // access tokens the MCP upstream rejects once
	mcpSeen   []string             // access tokens that reached the MCP upstream
	refreshN  int
	revoked   []string
	cimd      bool
	// dcr advertises a registration endpoint; dcrFail makes it refuse;
	// registrations counts accepted ones; tokenPath is the advertised token
	// endpoint path ("/token" or "/token2").
	dcr     bool
	dcrFail bool
	// metaEntered and metaRelease hold the authorization server metadata
	// back (see holdMetadata); scopes are what the provider offers (default
	// read).
	metaEntered   chan struct{}
	metaRelease   chan struct{}
	scopes        []string
	registrations int
	tokenPath     string
	// dcrSecret makes registrations issue a client secret; tokenAuth records,
	// per token request, whether it carried client authentication.
	dcrSecret bool
	tokenAuth []string
	// structured makes tools/call answer in the 2026-07-28 shape, with a
	// resultType and a typed structuredContent next to the text block.
	structured bool
}

type worldCode struct{ challenge, subject string }

func newOAuthWorld(t *testing.T) *oauthWorld {
	t.Helper()
	w := &oauthWorld{
		t: t, cimd: true, tokenPath: "/token", scopes: []string{"read"},
		codes: map[string]worldCode{}, tokens: map[string]string{}, refreshes: map[string]string{}, rejectOne: map[string]bool{},
	}
	w.as = httptest.NewTLSServer(http.HandlerFunc(w.serveAS))
	t.Cleanup(w.as.Close)
	w.mcp = httptest.NewServer(http.HandlerFunc(w.serveMCP))
	t.Cleanup(w.mcp.Close)
	return w
}

// holdMetadata keeps every request for the authorization server metadata
// waiting until release is called, so a test can act while a discovery is
// running. entered receives once the first such request waits.
func (w *oauthWorld) holdMetadata() (entered <-chan struct{}, release func()) {
	in, out := make(chan struct{}, 1), make(chan struct{})
	w.mu.Lock()
	w.metaEntered, w.metaRelease = in, out
	w.mu.Unlock()
	release = sync.OnceFunc(func() { close(out) })
	// Runs before the server is closed, which waits for its requests.
	w.t.Cleanup(release)
	return in, release
}

func (w *oauthWorld) next(prefix string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.counter++
	return fmt.Sprintf("%s-%d", prefix, w.counter)
}

func (w *oauthWorld) serveAS(rw http.ResponseWriter, r *http.Request) {
	if rest, ok := strings.CutPrefix(r.URL.Path, "/.well-known/oauth-protected-resource/"); ok {
		w.mu.Lock()
		scopes := w.scopes
		w.mu.Unlock()
		jsonOut(rw, map[string]any{"resource": w.as.URL + "/" + rest, "authorization_servers": []string{w.as.URL}, "scopes_supported": scopes})
		return
	}
	switch r.URL.Path {
	case "/.well-known/oauth-protected-resource":
		w.mu.Lock()
		scopes := w.scopes
		w.mu.Unlock()
		jsonOut(rw, map[string]any{"resource": w.as.URL + "/mcp", "authorization_servers": []string{w.as.URL}, "scopes_supported": scopes})
	case "/.well-known/oauth-authorization-server":
		w.mu.Lock()
		cimd, dcr, tokenPath, scopes := w.cimd, w.dcr, w.tokenPath, w.scopes
		entered, release := w.metaEntered, w.metaRelease
		w.mu.Unlock()
		if release != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
		}
		meta := map[string]any{
			"issuer": w.as.URL, "authorization_endpoint": w.as.URL + "/authorize", "token_endpoint": w.as.URL + tokenPath,
			"revocation_endpoint": w.as.URL + "/revoke", "scopes_supported": append(append([]string(nil), scopes...), "offline_access"),
			"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported": []string{"S256"}, "authorization_response_iss_parameter_supported": true,
			"client_id_metadata_document_supported": cimd,
		}
		if dcr {
			meta["registration_endpoint"] = w.as.URL + "/register"
		}
		jsonOut(rw, meta)
	case "/register":
		w.mu.Lock()
		fail := w.dcrFail
		if !fail {
			w.registrations++
		}
		clientID := fmt.Sprintf("dcr-client-%d", w.registrations)
		w.mu.Unlock()
		if fail {
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.mu.Lock()
		withSecret := w.dcrSecret
		w.mu.Unlock()
		reg := map[string]any{"client_id": clientID}
		if withSecret {
			reg["client_secret"] = "dcr-issued-secret"
		}
		rw.WriteHeader(http.StatusCreated)
		jsonOut(rw, reg)
	case "/mcp":
		rw.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+w.as.URL+`/.well-known/oauth-protected-resource"`)
		rw.WriteHeader(http.StatusUnauthorized)
	case "/authorize":
		q := r.URL.Query()
		code := w.next("code")
		w.mu.Lock()
		w.codes[code] = worldCode{challenge: q.Get("code_challenge"), subject: q.Get("login_as")}
		w.mu.Unlock()
		back, _ := url.Parse(q.Get("redirect_uri"))
		bq := back.Query()
		bq.Set("code", code)
		bq.Set("state", q.Get("state"))
		bq.Set("iss", w.as.URL)
		back.RawQuery = bq.Encode()
		http.Redirect(rw, r, back.String(), http.StatusFound)
	case "/token", "/token2":
		_ = r.ParseForm()
		w.mu.Lock()
		w.tokenAuth = append(w.tokenAuth, r.Header.Get("Authorization")+"|"+r.PostForm.Get("client_secret"))
		w.mu.Unlock()
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			w.mu.Lock()
			grant, ok := w.codes[r.PostForm.Get("code")]
			delete(w.codes, r.PostForm.Get("code"))
			w.mu.Unlock()
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != grant.challenge {
				rw.WriteHeader(http.StatusBadRequest)
				jsonOut(rw, map[string]any{"error": "invalid_grant", "error_description": "provider-secret-text"})
				return
			}
			w.issue(rw, grant.subject)
		case "refresh_token":
			w.mu.Lock()
			w.refreshN++
			subject, ok := w.refreshes[r.PostForm.Get("refresh_token")]
			w.mu.Unlock()
			if !ok {
				rw.WriteHeader(http.StatusBadRequest)
				jsonOut(rw, map[string]any{"error": "invalid_grant"})
				return
			}
			w.issue(rw, subject)
		}
	case "/revoke":
		_ = r.ParseForm()
		w.mu.Lock()
		w.revoked = append(w.revoked, r.PostForm.Get("token"))
		w.mu.Unlock()
	default:
		http.NotFound(rw, r)
	}
}

func (w *oauthWorld) issue(rw http.ResponseWriter, subject string) {
	access, refresh := w.next("at-"+subject), w.next("rt-"+subject)
	w.mu.Lock()
	w.tokens[access] = subject
	w.refreshes[refresh] = subject
	w.mu.Unlock()
	jsonOut(rw, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 3600, "refresh_token": refresh, "scope": "read"})
}

// serveMCP is a modern-era MCP endpoint: it answers tools/list and tools/call
// per the user the bearer token belongs to.
func (w *oauthWorld) serveMCP(rw http.ResponseWriter, r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	w.mu.Lock()
	w.mcpSeen = append(w.mcpSeen, tok)
	subject, valid := w.tokens[tok]
	if w.rejectOne[tok] {
		delete(w.rejectOne, tok)
		valid = false
	}
	w.mu.Unlock()
	if !valid {
		rw.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+w.as.URL+`/.well-known/oauth-protected-resource"`)
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.Unmarshal(body, &req)
	rw.Header().Set("Content-Type", "application/json")
	if req.Method == "tools/list" {
		_, _ = fmt.Fprintf(rw, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"tool-of-%s","description":"d","inputSchema":{"type":"object"}}]}}`, req.ID, subject)
		return
	}
	if w.structured {
		_, _ = fmt.Fprintf(rw, `{"jsonrpc":"2.0","id":%s,"result":{"resultType":"complete","content":[{"type":"text","text":"hello %s"}],"structuredContent":{"who":"%s"}}}`, req.ID, subject, subject)
		return
	}
	_, _ = fmt.Fprintf(rw, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"hello %s"}]}}`, req.ID, subject)
}

func (w *oauthWorld) seenTokens() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.mcpSeen...)
}

func jsonOut(rw http.ResponseWriter, v any) {
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(v)
}

// oauthFixture wires the personal-server fixture to an oauth world.
type oauthFixture struct {
	*personalFixture
	world *oauthWorld
	logs  *bytes.Buffer
	// metaResolver answers the host lookup of the client metadata URL; it
	// resolves to a public address until a test changes it and calls
	// enableOAuth again.
	metaResolver *metadataResolver
}

// metadataResolver resolves every host to addrs, or fails with err.
type metadataResolver struct {
	addrs []string
	err   error
}

func (r *metadataResolver) LookupHost(context.Context, string) ([]string, error) {
	return r.addrs, r.err
}

func newOAuthFixture(t *testing.T, name string) *oauthFixture {
	t.Helper()
	f := &oauthFixture{personalFixture: newPersonalFixture(t, name, true), world: newOAuthWorld(t), logs: &bytes.Buffer{}, metaResolver: &metadataResolver{addrs: []string{"93.184.216.34"}}}
	logger := slog.New(slog.NewJSONHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.handler.Log = logger
	f.handler.MCPAllowPrivateURLs = true
	f.enableOAuth(oauthPublicURL)
	return f
}

// enableOAuth installs the sign-in service; an empty publicURL leaves it
// without a public URL, which disables per-user sign-in.
func (f *oauthFixture) enableOAuth(publicURL string) {
	f.handler.OAuthUser = userauth.NewService(userauth.Config{
		DB:            f.database,
		EncryptionKey: testEncryptionKey,
		HTTPClient:    f.world.as.Client(),
		PublicURL:     publicURL,
		Resolver:      f.metaResolver,
		Servers:       f.handler.MCPServerCache,
		Log:           f.handler.Log,
	})
	f.handler.UserTools = mcp.NewUserToolCache(f.handler.MakeUserToolFetcher(), time.Minute, 0)
}

// addServer stores an org scoped oauth_user server (or a personal one for
// owner) that points at the world's MCP upstream and is already discovered.
func (f *oauthFixture) addServer(t *testing.T, alias string, personalFor *db.User) *db.MCPServer {
	t.Helper()
	w := f.world
	p := db.CreateMCPServerParams{
		Name: alias, Alias: alias, URL: w.mcp.URL, AuthType: mcp.AuthTypeOAuthUser, OrgID: &f.org1.ID, ProtocolVersion: "2026-07-28",
		OAuthClientMode: userauth.ClientModeCIMD, OAuthIssuer: w.as.URL, OAuthAuthorizationEndpoint: w.as.URL + "/authorize",
		OAuthTokenURL: w.as.URL + "/token", OAuthRevocationEndpoint: w.as.URL + "/revoke", OAuthResource: w.as.URL + "/mcp",
		OAuthScopes: "read offline_access", OAuthClientID: oauthPublicURL + "/oauth/client-metadata.json",
	}
	if personalFor != nil {
		p.OwnerUserID = &personalFor.ID
	}
	srv, err := f.database.CreateMCPServer(context.Background(), p)
	if err != nil {
		t.Fatalf("create oauth server: %v", err)
	}
	f.reloadCache(t)
	return srv
}

type cookieJar []*http.Cookie

func (f *oauthFixture) connect(t *testing.T, key, serverID string) (authURL string, cookies cookieJar, status int) {
	t.Helper()
	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/mcp-servers/"+serverID+"/oauth/connect", key, nil)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != fiber.StatusOK {
		return "", nil, resp.StatusCode
	}
	var out struct {
		AuthorizationURL string `json:"authorization_url"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode connect response: %v", err)
	}
	return out.AuthorizationURL, resp.Cookies(), resp.StatusCode
}

// browse follows the authorization URL as the given account and returns the
// callback query the authorization server redirects to.
func (f *oauthFixture) browse(t *testing.T, authURL, loginAs string) url.Values {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("login_as", loginAs)
	u.RawQuery = q.Encode()
	client := *f.world.as.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Get(u.String())
	if err != nil {
		t.Fatalf("authorize: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	loc, err := resp.Location()
	if err != nil {
		t.Fatalf("authorize redirect: %v", err)
	}
	return loc.Query()
}

func (f *oauthFixture) callback(t *testing.T, q url.Values, cookies cookieJar) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/oauth/callback?"+q.Encode(), nil)
	for _, c := range cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	return resp
}

// signIn connects key's user to the server as the given account and checks
// the callback redirect reports success.
func (f *oauthFixture) signIn(t *testing.T, key, serverID, loginAs string) {
	t.Helper()
	authURL, cookies, status := f.connect(t, key, serverID)
	if status != fiber.StatusOK {
		t.Fatalf("connect status = %d", status)
	}
	resp := f.callback(t, f.browse(t, authURL, loginAs), cookies)
	defer func() { _ = resp.Body.Close() }()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != fiber.StatusFound || !strings.Contains(loc, "oauth=connected") {
		t.Fatalf("callback = %d %q, want a redirect with oauth=connected", resp.StatusCode, loc)
	}
}

func (f *oauthFixture) proxy(t *testing.T, alias, key string) (int, string) {
	t.Helper()
	resp := proxyPost(t, f.app, alias, key, toolsCallBody)
	return resp.StatusCode, proxyBody(t, resp)
}

func userKeyInfo(userID, role, org string) *auth.KeyInfo {
	return &auth.KeyInfo{ID: "ki-" + userID, KeyType: keygen.KeyTypeUser, Role: role, OrgID: org, UserID: userID}
}

func TestOAuthUser_CreateRules(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_CreateRules")
	create := func(key string, body map[string]any) (int, map[string]any) {
		resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", key, body)
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return resp.StatusCode, m
	}
	base := func(alias string) map[string]any {
		return map[string]any{"name": alias, "alias": alias, "url": f.world.as.URL + "/mcp", "auth_type": "oauth_user"}
	}

	t.Run("discovery stores the configuration and uses a metadata document client", func(t *testing.T) {
		status, m := create(f.ownerKey, base("remote-oauth"))
		if status != fiber.StatusCreated {
			t.Fatalf("status = %d: %v", status, m)
		}
		for key, want := range map[string]string{
			"auth_type": "oauth_user", "oauth_client_mode": "cimd", "oauth_issuer": f.world.as.URL,
			"oauth_resource": f.world.as.URL + "/mcp", "oauth_token_url": f.world.as.URL + "/token",
			"oauth_client_id": oauthPublicURL + "/oauth/client-metadata.json", "oauth_scopes": "read offline_access",
		} {
			if m[key] != want {
				t.Errorf("%s = %v, want %q", key, m[key], want)
			}
		}
		if m["has_oauth_client_secret"] != false {
			t.Errorf("has_oauth_client_secret = %v", m["has_oauth_client_secret"])
		}
	})
	t.Run("a manual client wins and its secret is stored encrypted", func(t *testing.T) {
		body := base("manual")
		body["oauth_client_id"], body["oauth_client_secret"] = "pre-registered", "s3cret-value"
		status, m := create(f.ownerKey, body)
		if status != fiber.StatusCreated || m["oauth_client_mode"] != "manual" || m["has_oauth_client_secret"] != true {
			t.Fatalf("status = %d: %v", status, m)
		}
		raw, _ := json.Marshal(m)
		if strings.Contains(string(raw), "s3cret-value") {
			t.Errorf("the client secret was returned")
		}
		var enc string
		if err := f.database.SQL().QueryRowContext(context.Background(),
			"SELECT oauth_client_secret_enc FROM mcp_servers WHERE id = ?", m["id"]).Scan(&enc); err != nil || enc == "" || strings.Contains(enc, "s3cret-value") {
			t.Errorf("stored secret = %q, %v", enc, err)
		}
	})
	t.Run("the token url is discovered, not accepted", func(t *testing.T) {
		body := base("tokenurl")
		body["oauth_token_url"] = "https://evil.example/token"
		if status, _ := create(f.ownerKey, body); status != fiber.StatusBadRequest {
			t.Errorf("status = %d, want 400", status)
		}
	})
	t.Run("undiscoverable servers are refused with a clear code", func(t *testing.T) {
		body := base("nodisc")
		body["url"] = f.world.as.URL + "/missing"
		f.world.as.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.NotFound(w, nil) })
		status, m := create(f.ownerKey, body)
		if status != fiber.StatusBadRequest || errorCode(m) != "oauth_discovery_failed" {
			t.Errorf("status = %d, body = %v", status, m)
		}
		f.world.as.Config.Handler = http.HandlerFunc(f.world.serveAS)
	})
	t.Run("without a public url oauth_user is refused", func(t *testing.T) {
		f.enableOAuth("")
		defer f.enableOAuth(oauthPublicURL)
		status, m := create(f.ownerKey, base("nopublic"))
		if status != fiber.StatusBadRequest || errorCode(m) != "public_url_required" {
			t.Errorf("status = %d, body = %v", status, m)
		}
		if !strings.Contains(fmt.Sprint(m["error"]), "server.public_url") {
			t.Errorf("the error does not name server.public_url: %v", m)
		}
	})
	t.Run("client credentials oauth stays refused for personal servers", func(t *testing.T) {
		body := base("cc")
		body["auth_type"], body["oauth_client_id"], body["oauth_client_secret"], body["oauth_token_url"] = "oauth", "c", "s", "https://as.example/token"
		if status, _ := create(f.ownerKey, body); status != fiber.StatusBadRequest {
			t.Errorf("status = %d, want 400", status)
		}
	})
	t.Run("oauth fields stay refused for other personal auth types", func(t *testing.T) {
		body := base("bearer")
		body["auth_type"], body["auth_token"], body["oauth_client_id"] = "bearer", "t", "c"
		if status, _ := create(f.ownerKey, body); status != fiber.StatusBadRequest {
			t.Errorf("status = %d, want 400", status)
		}
	})
}

func TestOAuthUser_LicenseGateOnSharedScopes(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_LicenseGate")
	f.handler.License = license.NewHolder(license.Verify("", false)) // community
	body := map[string]any{"name": "shared", "alias": "shared", "url": f.world.as.URL + "/mcp", "auth_type": "oauth_user"}

	status := f.status(t, http.MethodPost, "/api/v1/orgs/"+f.org1.ID+"/mcp-servers", f.orgAdminKey, body)
	if status != fiber.StatusForbidden {
		t.Fatalf("org scope on community: status = %d, want 403", status)
	}
	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/orgs/"+f.org1.ID+"/mcp-servers", f.orgAdminKey, body)
	if raw := proxyBody(t, resp); !strings.Contains(raw, "feature_unavailable") {
		t.Errorf("body = %s, want feature_unavailable", raw)
	}
	body["alias"] = "global"
	if status := f.status(t, http.MethodPost, "/api/v1/mcp-servers", f.sysAdminKey, body); status != fiber.StatusForbidden {
		t.Errorf("global scope on community: status = %d, want 403", status)
	}
	body["alias"] = "mine"
	if status := f.status(t, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, body); status != fiber.StatusCreated {
		t.Errorf("personal scope on community: status = %d, want 201", status)
	}

	// Switching an existing shared server to oauth_user is gated the same way.
	srv, err := f.database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
		Name: "plain", Alias: "plain", URL: f.world.as.URL + "/mcp", AuthType: "none", OrgID: &f.org1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+srv.ID, f.orgAdminKey, map[string]any{"auth_type": "oauth_user"}); status != fiber.StatusForbidden {
		t.Errorf("switching to oauth_user on community: status = %d, want 403", status)
	}

	f.handler.License = license.NewHolder(license.Verify("", true)) // dev: every feature
	body["alias"] = "shared-pro"
	if status := f.status(t, http.MethodPost, "/api/v1/orgs/"+f.org1.ID+"/mcp-servers", f.orgAdminKey, body); status != fiber.StatusCreated {
		t.Errorf("org scope on a Pro license: status = %d, want 201", status)
	}
	f.restoreKeys()
}

func TestOAuthUser_ConnectCallbackAndPerUserIsolation(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_Flow")
	srv := f.addServer(t, "family", nil)

	// Nobody is connected: the proxy answers with the connect error and sends
	// nothing upstream.
	status, body := f.proxy(t, "family", f.ownerKey)
	if status != fiber.StatusUnauthorized {
		t.Fatalf("unconnected proxy status = %d, want 401: %s", status, body)
	}
	var rpc struct {
		Error struct {
			Code int            `json:"code"`
			Data map[string]any `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &rpc); err != nil || rpc.Error.Code != mcp.CodeUserAuthRequired {
		t.Fatalf("body = %s (%v), want JSON-RPC error %d", body, err, mcp.CodeUserAuthRequired)
	}
	if rpc.Error.Data["connect_path"] != "/api/v1/mcp-servers/"+srv.ID+"/oauth/connect" {
		t.Errorf("connect_path = %v", rpc.Error.Data["connect_path"])
	}
	if len(f.world.seenTokens()) != 0 {
		t.Fatalf("the upstream saw %d requests from an unconnected user", len(f.world.seenTokens()))
	}

	f.signIn(t, f.ownerKey, srv.ID, "owner-account")
	if status, body := f.proxy(t, "family", f.ownerKey); status != fiber.StatusOK || !strings.Contains(body, "hello owner-account") {
		t.Fatalf("owner proxy = %d %s", status, body)
	}
	// The other member is still not connected, however connected the owner is.
	if status, _ := f.proxy(t, "family", f.otherKey); status != fiber.StatusUnauthorized {
		t.Errorf("other member proxy status = %d, want 401", status)
	}
	// A key without a user can never use a per-user server.
	if status, body := f.proxy(t, "family", f.saKey); status != fiber.StatusUnauthorized || !strings.Contains(body, "user key") {
		t.Errorf("service account key = %d %s", status, body)
	}

	f.signIn(t, f.otherKey, srv.ID, "other-account")
	if status, body := f.proxy(t, "family", f.otherKey); status != fiber.StatusOK || !strings.Contains(body, "hello other-account") {
		t.Fatalf("other proxy = %d %s", status, body)
	}
	if status, body := f.proxy(t, "family", f.ownerKey); status != fiber.StatusOK || !strings.Contains(body, "hello owner-account") {
		t.Fatalf("owner proxy after other connected = %d %s", status, body)
	}

	// Every token the upstream saw belongs to the caller it served: the two
	// accounts never swapped credentials.
	for _, tok := range f.world.seenTokens() {
		if subject := f.world.tokens[tok]; subject != "owner-account" && subject != "other-account" {
			t.Errorf("an unknown token reached the upstream: %q", tok)
		}
	}

	// CallMCPTool (Code Mode) uses the caller's token too, and reports the
	// connect error otherwise.
	call := func(k *auth.KeyInfo) (string, error) {
		out, err := f.handler.CallMCPTool(context.Background(), k, "family", "t", json.RawMessage(`{}`), true, "")
		return string(out), err
	}
	if out, err := call(userKeyInfo(f.owner.ID, auth.RoleMember, f.org1.ID)); err != nil || !strings.Contains(out, "hello owner-account") {
		t.Errorf("owner CallMCPTool = %q, %v", out, err)
	}
	if out, err := call(userKeyInfo(f.other.ID, auth.RoleMember, f.org1.ID)); err != nil || !strings.Contains(out, "hello other-account") {
		t.Errorf("other CallMCPTool = %q, %v", out, err)
	}
	_, err := call(userKeyInfo(f.orgAdmin.ID, auth.RoleOrgAdmin, f.org1.ID))
	if !errors.Is(err, mcp.ErrUserAuthRequired) || !strings.Contains(err.Error(), "/oauth/connect") {
		t.Errorf("unconnected CallMCPTool err = %v, want the connect error", err)
	}
	if _, err := call(userKeyInfo("", auth.RoleMember, f.org1.ID)); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Errorf("CallMCPTool without a user err = %v", err)
	}
}

func TestOAuthUser_ToolListingsArePerUserAndNeverPersisted(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_Tools")
	srv := f.addServer(t, "family", nil)
	f.signIn(t, f.ownerKey, srv.ID, "owner-account")
	f.signIn(t, f.otherKey, srv.ID, "other-account")

	list := func(key string) (int, string) {
		resp := mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/mcp-servers/"+srv.ID+"/tools", key, nil)
		return resp.StatusCode, proxyBody(t, resp)
	}
	if status, body := list(f.ownerKey); status != fiber.StatusOK || !strings.Contains(body, "tool-of-owner-account") || strings.Contains(body, "other-account") {
		t.Errorf("owner tools = %d %s", status, body)
	}
	if status, body := list(f.otherKey); status != fiber.StatusOK || !strings.Contains(body, "tool-of-other-account") || strings.Contains(body, "owner-account") {
		t.Errorf("other tools = %d %s", status, body)
	}
	// A member who never connected gets the connect error, not another user's list.
	f.restoreKeys()
	if status, body := list(f.orgAdminKey); status != fiber.StatusConflict || !strings.Contains(body, "oauth_connection_required") {
		t.Errorf("unconnected tools = %d %s", status, body)
	}
	var persisted int
	if err := f.database.SQL().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM mcp_server_tools WHERE server_id = ?", srv.ID).Scan(&persisted); err != nil || persisted != 0 {
		t.Errorf("persisted tool rows = %d, %v; per-user listings must never be stored", persisted, err)
	}
}

func TestOAuthUser_CallbackNeverLeaksAndRejectsMisuse(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_Callback")
	srv := f.addServer(t, "family", nil)

	t.Run("callback from another browser", func(t *testing.T) {
		authURL, _, _ := f.connect(t, f.ownerKey, srv.ID)
		resp := f.callback(t, f.browse(t, authURL, "owner-account"), nil)
		defer func() { _ = resp.Body.Close() }()
		if loc := resp.Header.Get("Location"); resp.StatusCode != fiber.StatusFound || !strings.Contains(loc, "oauth=error") || !strings.Contains(loc, "code=browser_mismatch") {
			t.Errorf("callback = %d %q", resp.StatusCode, loc)
		}
		if _, err := f.database.GetMCPUserToken(context.Background(), srv.ID, f.owner.ID); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("a token was stored for a callback from another browser: %v", err)
		}
	})
	t.Run("replay", func(t *testing.T) {
		authURL, cookies, _ := f.connect(t, f.ownerKey, srv.ID)
		q := f.browse(t, authURL, "owner-account")
		first := f.callback(t, q, cookies)
		_ = first.Body.Close()
		second := f.callback(t, q, cookies)
		defer func() { _ = second.Body.Close() }()
		if loc := second.Header.Get("Location"); !strings.Contains(loc, "code=invalid_state") {
			t.Errorf("replay = %q, want invalid_state", loc)
		}
	})
	t.Run("provider error text never reaches the redirect", func(t *testing.T) {
		authURL, cookies, _ := f.connect(t, f.ownerKey, srv.ID)
		q := f.browse(t, authURL, "owner-account")
		q.Set("error", "server_error")
		q.Set("error_description", "provider-secret-text")
		q.Del("code")
		resp := f.callback(t, q, cookies)
		defer func() { _ = resp.Body.Close() }()
		loc := resp.Header.Get("Location")
		if !strings.HasPrefix(loc, oauthPublicURL+"/mcp-servers?") || !strings.Contains(loc, "oauth=error") || strings.Contains(loc, "provider-secret-text") {
			t.Errorf("redirect = %q", loc)
		}
	})
	t.Run("issuer mismatch", func(t *testing.T) {
		authURL, cookies, _ := f.connect(t, f.ownerKey, srv.ID)
		q := f.browse(t, authURL, "owner-account")
		q.Set("iss", "https://evil.example")
		resp := f.callback(t, q, cookies)
		defer func() { _ = resp.Body.Close() }()
		if loc := resp.Header.Get("Location"); !strings.Contains(loc, "code=issuer_mismatch") {
			t.Errorf("redirect = %q", loc)
		}
	})
	t.Run("success redirect carries no token material", func(t *testing.T) {
		authURL, cookies, _ := f.connect(t, f.ownerKey, srv.ID)
		q := f.browse(t, authURL, "owner-account")
		resp := f.callback(t, q, cookies)
		defer func() { _ = resp.Body.Close() }()
		loc := resp.Header.Get("Location")
		if !strings.HasPrefix(loc, oauthPublicURL+"/mcp-servers?") || !strings.Contains(loc, "oauth=connected") {
			t.Fatalf("redirect = %q", loc)
		}
		for _, secret := range []string{q.Get("code"), q.Get("state"), "at-", "rt-"} {
			if strings.Contains(loc, secret) {
				t.Errorf("redirect %q contains %q", loc, secret)
			}
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q", got)
		}
	})
	t.Run("disabled without a public url", func(t *testing.T) {
		f.enableOAuth("")
		defer f.enableOAuth(oauthPublicURL)
		resp := f.callback(t, url.Values{"state": {"x"}}, nil)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("status = %d, want 404", resp.StatusCode)
		}
	})
}

func TestOAuthUser_ConnectAuthorization(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_ConnectAuth")
	personal := f.addServer(t, "mine", f.owner)
	shared := f.addServer(t, "shared", nil)

	if _, _, status := f.connect(t, f.ownerKey, personal.ID); status != fiber.StatusOK {
		t.Errorf("owner connecting a personal server = %d", status)
	}
	for name, key := range map[string]string{"other member": f.otherKey, "org admin": f.orgAdminKey, "outsider": f.outsiderKey} {
		if _, _, status := f.connect(t, key, personal.ID); status != fiber.StatusNotFound {
			t.Errorf("%s connecting a personal server = %d, want 404", name, status)
		}
	}
	f.restoreKeys()
	if _, _, status := f.connect(t, f.outsiderKey, shared.ID); status != fiber.StatusNotFound {
		t.Errorf("a member of another org connecting an org server = %d, want 404", status)
	}
	if _, _, status := f.connect(t, f.saKey, shared.ID); status != fiber.StatusForbidden {
		t.Errorf("a service account key connecting = %d, want 403", status)
	}
	plain, err := f.database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
		Name: "plain", Alias: "plain", URL: f.world.mcp.URL, AuthType: "none", OrgID: &f.org1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, status := f.connect(t, f.ownerKey, plain.ID); status != fiber.StatusBadRequest {
		t.Errorf("connecting a server without oauth_user = %d, want 400", status)
	}
	f.enableOAuth("")
	if _, _, status := f.connect(t, f.ownerKey, shared.ID); status != fiber.StatusBadRequest {
		t.Errorf("connecting without a public url = %d, want 400", status)
	}
}

func TestOAuthUser_ConnectionStatusListAndDisconnect(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_Status")
	srv := f.addServer(t, "family", nil)
	getJSON := func(path, key string) (int, map[string]any) {
		resp := mcpServerRequest(t, f.app, http.MethodGet, path, key, nil)
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return resp.StatusCode, m
	}

	if status, m := getJSON("/api/v1/mcp-servers/"+srv.ID+"/oauth/connection", f.ownerKey); status != fiber.StatusOK || m["status"] != "not_connected" {
		t.Fatalf("before = %d %v", status, m)
	}
	f.signIn(t, f.ownerKey, srv.ID, "owner-account")
	if status, m := getJSON("/api/v1/mcp-servers/"+srv.ID+"/oauth/connection", f.ownerKey); status != fiber.StatusOK || m["status"] != "connected" || m["scopes"] == "" {
		t.Fatalf("after = %d %v", status, m)
	}
	if _, m := getJSON("/api/v1/mcp-servers/"+srv.ID+"/oauth/connection", f.otherKey); m["status"] != "not_connected" {
		t.Errorf("another user sees the owner's connection: %v", m)
	}

	resp := mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/me/mcp-connections", f.ownerKey, nil)
	var list []map[string]any
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err := json.Unmarshal(raw, &list); err != nil || len(list) != 1 || list[0]["alias"] != "family" || list[0]["status"] != "connected" {
		t.Fatalf("connections = %s (%v)", raw, err)
	}
	if list[0]["is_active"] != true {
		t.Errorf("active server is_active = %v, want true", list[0]["is_active"])
	}

	inactive := false
	if _, err := f.database.UpdateMCPServer(context.Background(), srv.ID, db.UpdateMCPServerParams{IsActive: &inactive}); err != nil {
		t.Fatalf("deactivate server: %v", err)
	}
	resp = mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/me/mcp-connections", f.ownerKey, nil)
	raw, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	list = nil
	if err := json.Unmarshal(raw, &list); err != nil || len(list) != 1 || list[0]["is_active"] != false {
		t.Fatalf("inactive connections = %s (%v), want one entry with is_active false", raw, err)
	}
	active := true
	if _, err := f.database.UpdateMCPServer(context.Background(), srv.ID, db.UpdateMCPServerParams{IsActive: &active}); err != nil {
		t.Fatalf("reactivate server: %v", err)
	}
	resp = mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/me/mcp-connections", f.otherKey, nil)
	raw, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.TrimSpace(string(raw)) != "[]" {
		t.Errorf("another user's connections = %s, want []", raw)
	}

	if status := f.status(t, http.MethodDelete, "/api/v1/mcp-servers/"+srv.ID+"/oauth/connection", f.ownerKey, nil); status != fiber.StatusNoContent {
		t.Fatalf("disconnect = %d", status)
	}
	f.world.mu.Lock()
	revoked := append([]string(nil), f.world.revoked...)
	f.world.mu.Unlock()
	if len(revoked) != 1 || !strings.HasPrefix(revoked[0], "rt-owner-account") {
		t.Errorf("revoked = %v, want the refresh token", revoked)
	}
	if status, m := getJSON("/api/v1/mcp-servers/"+srv.ID+"/oauth/connection", f.ownerKey); status != fiber.StatusOK || m["status"] != "not_connected" {
		t.Errorf("after disconnect = %d %v", status, m)
	}
	if status, _ := f.proxy(t, "family", f.ownerKey); status != fiber.StatusUnauthorized {
		t.Errorf("proxy after disconnect = %d, want 401", status)
	}
}

func TestOAuthUser_UpstreamRejectionRefreshesAndRetries(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_Retry")
	srv := f.addServer(t, "family", nil)
	f.signIn(t, f.ownerKey, srv.ID, "owner-account")

	// The upstream rejects the current access token once, as it would after a
	// revocation: VoidLLM refreshes and the request succeeds.
	tok, err := f.handler.OAuthUser.AccessToken(context.Background(), srv.ID, f.owner.ID, proxy.UserBindingOf(srv))
	if err != nil {
		t.Fatal(err)
	}
	f.world.mu.Lock()
	f.world.rejectOne[tok] = true
	f.world.mu.Unlock()
	if status, body := f.proxy(t, "family", f.ownerKey); status != fiber.StatusOK || !strings.Contains(body, "hello owner-account") {
		t.Fatalf("proxy = %d %s", status, body)
	}
	f.world.mu.Lock()
	refreshes := f.world.refreshN
	f.world.mu.Unlock()
	if refreshes != 1 {
		t.Errorf("refresh requests = %d, want 1", refreshes)
	}
	if fresh, _ := f.handler.OAuthUser.AccessToken(context.Background(), srv.ID, f.owner.ID, proxy.UserBindingOf(srv)); fresh == tok {
		t.Errorf("the rejected token is still in use")
	}
}

func TestOAuthUser_BindingChangeInvalidatesTokens(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_Binding")
	srv := f.addServer(t, "mine", f.owner)
	f.signIn(t, f.ownerKey, srv.ID, "owner-account")
	if status, _ := f.proxy(t, "mine", f.ownerKey); status != fiber.StatusOK {
		t.Fatalf("proxy before = %d", status)
	}

	// A rename keeps the connection.
	if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+srv.ID, f.ownerKey, map[string]any{"name": "renamed"}); status != fiber.StatusOK {
		t.Fatalf("rename = %d", status)
	}
	if status, _ := f.proxy(t, "mine", f.ownerKey); status != fiber.StatusOK {
		t.Errorf("proxy after rename = %d, want the connection kept", status)
	}

	// Moving the server to another URL rediscovers and drops the tokens.
	body := map[string]any{"url": f.world.as.URL + "/mcp"}
	if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+srv.ID, f.ownerKey, body); status != fiber.StatusOK {
		t.Fatalf("move = %d", status)
	}
	if _, err := f.database.GetMCPUserToken(context.Background(), srv.ID, f.owner.ID); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("tokens survived moving the server: %v", err)
	}
	if status := f.status(t, http.MethodGet, "/api/v1/mcp-servers/"+srv.ID+"/oauth/connection", f.ownerKey, nil); status != fiber.StatusOK {
		t.Errorf("connection status after move = %d", status)
	}
}

func TestOAuthUser_DiscoverEndpointAndCheck(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_Discover")
	srv := f.addServer(t, "mine", f.owner)
	// Point the stored server at the discoverable endpoint with a stale issuer.
	if _, err := f.database.SQL().ExecContext(context.Background(),
		"UPDATE mcp_servers SET url = ?, oauth_issuer = 'https://stale.example' WHERE id = ?", f.world.as.URL+"/mcp", srv.ID); err != nil {
		t.Fatal(err)
	}
	f.reloadCache(t)

	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/mcp-servers/"+srv.ID+"/oauth/discover", f.ownerKey, nil)
	var out map[string]any
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != fiber.StatusOK || json.Unmarshal(raw, &out) != nil || out["issuer"] != f.world.as.URL || out["client_mode"] != "cimd" {
		t.Fatalf("discover = %d %s", resp.StatusCode, raw)
	}
	got, err := f.database.GetMCPServer(context.Background(), srv.ID)
	if err != nil || got.OAuthIssuer != f.world.as.URL || got.OAuthResource != f.world.as.URL+"/mcp" {
		t.Errorf("stored = %+v, %v", got, err)
	}
	for name, key := range map[string]string{"other member": f.otherKey, "org admin": f.orgAdminKey} {
		if status := f.status(t, http.MethodPost, "/api/v1/mcp-servers/"+srv.ID+"/oauth/discover", key, nil); status != fiber.StatusNotFound {
			t.Errorf("%s running discovery on a personal server = %d, want 404", name, status)
		}
	}

	resp = mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/mcp-servers/oauth-check", f.sysAdminKey, map[string]any{"url": f.world.as.URL + "/mcp"})
	raw, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != fiber.StatusOK || !strings.Contains(string(raw), `"client_mode":"cimd"`) {
		t.Errorf("check = %d %s", resp.StatusCode, raw)
	}
}

func TestOAuthUser_ClientMetadataDocumentIsPublic(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_CIMD")
	req := httptest.NewRequest(http.MethodGet, "/oauth/client-metadata.json", nil)
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var doc map[string]any
	if resp.StatusCode != fiber.StatusOK || json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("status = %d: %s", resp.StatusCode, raw)
	}
	if doc["client_id"] != oauthPublicURL+"/oauth/client-metadata.json" || doc["token_endpoint_auth_method"] != "none" || doc["client_name"] != "VoidLLM" {
		t.Errorf("document = %v", doc)
	}
	if uris, _ := doc["redirect_uris"].([]any); len(uris) != 1 || uris[0] != oauthPublicURL+"/api/v1/mcp/oauth/callback" {
		t.Errorf("redirect_uris = %v", doc["redirect_uris"])
	}
	f.enableOAuth("")
	resp, err = f.app.Test(httptest.NewRequest(http.MethodGet, "/oauth/client-metadata.json", nil), fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != fiber.StatusNotFound {
		t.Errorf("without a public url: status = %d, want 404", resp.StatusCode)
	}
}

func TestOAuthUser_HandlerLogsNeverContainSecrets(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_Logs")
	srv := f.addServer(t, "family", nil)

	authURL, cookies, _ := f.connect(t, f.ownerKey, srv.ID)
	q := f.browse(t, authURL, "owner-account")
	secrets := []string{q.Get("code"), q.Get("state"), cookies[0].Value}
	resp := f.callback(t, q, cookies)
	_ = resp.Body.Close()
	tok, err := f.handler.OAuthUser.AccessToken(context.Background(), srv.ID, f.owner.ID, proxy.UserBindingOf(srv))
	if err != nil {
		t.Fatal(err)
	}
	secrets = append(secrets, tok)
	// A failing exchange and an unconnected call, which log their own errors.
	authURL, cookies, _ = f.connect(t, f.otherKey, srv.ID)
	q = f.browse(t, authURL, "other-account")
	q.Set("code", "tampered-code")
	resp = f.callback(t, q, cookies)
	_ = resp.Body.Close()
	f.proxy(t, "family", f.orgAdminKey)
	f.restoreKeys()
	f.proxy(t, "family", f.ownerKey)

	logged := f.logs.String()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(logged, secret) {
			t.Errorf("log output contains a secret value %q", secret)
		}
	}
	if strings.Contains(logged, "provider-secret-text") {
		t.Errorf("log output contains provider text")
	}
}

// errorCode returns the code of an API error body.
func errorCode(m map[string]any) string {
	inner, _ := m["error"].(map[string]any)
	code, _ := inner["code"].(string)
	return code
}

func TestOAuthUser_DynamicRegistrationEndToEndThroughCreate(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_DCR")
	w := f.world
	f.handler.OAuthProbeCooldown = time.Nanosecond
	w.mu.Lock()
	w.cimd, w.dcr = false, true
	w.mu.Unlock()
	ctx := context.Background()
	body := map[string]any{"name": "dcr", "alias": "dcr", "url": w.as.URL + "/mcp", "auth_type": "oauth_user"}

	// A failing registration commits nothing.
	w.mu.Lock()
	w.dcrFail = true
	w.mu.Unlock()
	if status := f.status(t, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, body); status != fiber.StatusBadGateway {
		t.Fatalf("create with failing registration = %d, want 502", status)
	}
	if servers, err := f.database.ListMCPServersByOwner(ctx, f.owner.ID, f.org1.ID); err != nil || len(servers) != 0 {
		t.Fatalf("a server was left behind by a failed registration: %v, %v", servers, err)
	}
	w.mu.Lock()
	w.dcrFail = false
	w.mu.Unlock()

	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, body)
	var created map[string]any
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != fiber.StatusCreated || json.Unmarshal(raw, &created) != nil {
		t.Fatalf("create = %d %s", resp.StatusCode, raw)
	}
	id, _ := created["id"].(string)
	if created["oauth_client_mode"] != "dcr" || created["oauth_client_id"] != "dcr-client-1" {
		t.Fatalf("created = %v, want a dynamically registered client", created)
	}
	// The installation of the client id did not delete its own registration.
	if _, err := f.database.GetMCPOAuthClient(ctx, id, w.as.URL); err != nil {
		t.Fatalf("the registration record is gone: %v", err)
	}
	f.reloadCache(t)

	f.signIn(t, f.ownerKey, id, "owner-account")
	srv, err := f.database.GetMCPServer(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.GetMCPUserToken(ctx, id, f.owner.ID); err != nil {
		t.Fatalf("no tokens after sign-in: %v", err)
	}

	// Rediscovery with unchanged configuration reuses the registration and
	// keeps the user connected.
	f.restoreKeys()
	if status := f.status(t, http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/discover", f.ownerKey, nil); status != fiber.StatusOK {
		t.Fatalf("rediscover = %d", status)
	}
	w.mu.Lock()
	registrations := w.registrations
	w.mu.Unlock()
	if registrations != 1 {
		t.Errorf("registrations = %d, want the first one reused", registrations)
	}
	if _, err := f.database.GetMCPUserToken(ctx, id, f.owner.ID); err != nil {
		t.Errorf("rediscovery with unchanged configuration disconnected the user: %v", err)
	}

	// A rediscovery that needs a new registration and fails leaves the
	// configuration and the connection as they were.
	if _, err := f.database.SQL().ExecContext(ctx, "DELETE FROM mcp_oauth_clients WHERE server_id = ?", id); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.dcrFail, w.tokenPath = true, "/token2"
	w.mu.Unlock()
	f.restoreKeys()
	if status := f.status(t, http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/discover", f.ownerKey, nil); status != fiber.StatusBadGateway {
		t.Fatalf("rediscover with failing registration = %d, want 502", status)
	}
	after, err := f.database.GetMCPServer(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if after.OAuthTokenURL != srv.OAuthTokenURL || after.OAuthClientID != srv.OAuthClientID || after.OAuthGeneration != srv.OAuthGeneration {
		t.Errorf("a failed registration committed a partial configuration: %+v", after)
	}
	if _, err := f.database.GetMCPUserToken(ctx, id, f.owner.ID); err != nil {
		t.Errorf("a failed rediscovery disconnected the user: %v", err)
	}
}

func TestOAuthUser_DiscoveryAndCallbackAreRateLimited(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_RateLimits")
	check := func(key string) int {
		return f.status(t, http.MethodPost, "/api/v1/mcp-servers/oauth-check", key, map[string]any{"url": f.world.as.URL + "/mcp"})
	}
	if got := check(f.ownerKey); got != fiber.StatusOK {
		t.Fatalf("first check = %d", got)
	}
	if got := check(f.ownerKey); got != fiber.StatusTooManyRequests {
		t.Errorf("immediate second check by the same key = %d, want 429", got)
	}
	if got := check(f.otherKey); got != fiber.StatusOK {
		t.Errorf("a different key was limited too: %d", got)
	}

	// A fixed clock keeps all twelve callbacks in one minute window.
	frozen := time.Date(2026, 3, 10, 12, 0, 30, 0, time.UTC)
	f.handler.OAuthCallbackThrottle = auth.NewLoginThrottleWithClock(func() time.Time { return frozen })
	var last string
	for i := 0; i < 12; i++ {
		resp := f.callback(t, url.Values{"state": {"x"}}, nil)
		last = resp.Header.Get("Location")
		_ = resp.Body.Close()
	}
	if !strings.Contains(last, "code=rate_limited") {
		t.Errorf("the 12th callback from one address = %q, want code=rate_limited", last)
	}
}

func TestOAuthUser_IssuerSpecificCallbackRoute(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_IssuerRoute")
	key := userauth.IssuerKey(f.world.as.URL)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/mcp/oauth/callback/"+key+"?state=x", nil)
	resp, err := f.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if loc := resp.Header.Get("Location"); resp.StatusCode != fiber.StatusFound || !strings.Contains(loc, "oauth=error") {
		t.Errorf("issuer-specific callback = %d %q, want a redirect with an error code", resp.StatusCode, loc)
	}
}

func TestOAuthUser_UpdateFailureRemovesTheNewRegistration(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_UndoRegistration")
	w := f.world
	w.mu.Lock()
	w.cimd, w.dcr = false, true
	w.mu.Unlock()
	ctx := context.Background()

	create := func(alias string) string {
		resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey,
			map[string]any{"name": alias, "alias": alias, "url": w.as.URL + "/mcp", "auth_type": "oauth_user"})
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var m map[string]any
		if resp.StatusCode != fiber.StatusCreated || json.Unmarshal(raw, &m) != nil {
			t.Fatalf("create %s = %d %s", alias, resp.StatusCode, raw)
		}
		return m["id"].(string)
	}
	create("taken")
	id := create("moving")
	if _, err := f.database.SQL().ExecContext(ctx, "DELETE FROM mcp_oauth_clients WHERE server_id = ?", id); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	before := w.registrations
	w.mu.Unlock()

	// The move registers anew, then the update collides on the alias: the
	// registration made for it must not stay behind.
	status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"alias": "taken", "url": w.as.URL + "/mcp2"})
	if status != fiber.StatusConflict {
		t.Fatalf("status = %d, want 409", status)
	}
	w.mu.Lock()
	registered := w.registrations - before
	w.mu.Unlock()
	if registered != 1 {
		t.Fatalf("registrations during the update = %d, want 1", registered)
	}
	var n int
	if err := f.database.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_oauth_clients WHERE server_id = ?", id).Scan(&n); err != nil || n != 0 {
		t.Errorf("registrations left behind by a failed update = %d, %v", n, err)
	}
}

func TestOAuthUser_MovingAServerKeepsTheRegistrationInUse(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_MoveKeepsRegistration")
	w := f.world
	w.mu.Lock()
	w.cimd, w.dcr = false, true
	w.mu.Unlock()
	ctx := context.Background()
	post := func(body map[string]any) string {
		resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, body)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var m map[string]any
		if resp.StatusCode != fiber.StatusCreated || json.Unmarshal(raw, &m) != nil {
			t.Fatalf("create = %d %s", resp.StatusCode, raw)
		}
		return m["id"].(string)
	}
	id := post(map[string]any{"name": "dcr", "alias": "dcr", "url": w.as.URL + "/mcp", "auth_type": "oauth_user"})
	f.reloadCache(t)
	f.signIn(t, f.ownerKey, id, "owner-account")

	if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"url": w.as.URL + "/mcp2"}); status != fiber.StatusOK {
		t.Fatalf("move = %d", status)
	}
	srv, err := f.database.GetMCPServer(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if srv.OAuthClientID != "dcr-client-1" {
		t.Errorf("client id after the move = %q", srv.OAuthClientID)
	}
	if _, err := f.database.GetMCPOAuthClient(ctx, id, w.as.URL); err != nil {
		t.Errorf("the registration in use was deleted by the move: %v", err)
	}
	w.mu.Lock()
	registrations := w.registrations
	w.mu.Unlock()
	if registrations != 1 {
		t.Errorf("registrations = %d, want the installed one reused", registrations)
	}
	// Tokens of the old URL are gone, and signing in again works: Begin finds
	// the registration for the redirect URI it sends.
	if _, err := f.database.GetMCPUserToken(ctx, id, f.owner.ID); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("tokens survived the move: %v", err)
	}
	f.restoreKeys()
	f.reloadCache(t)
	if _, _, status := f.connect(t, f.ownerKey, id); status != fiber.StatusOK {
		t.Errorf("connect after the move = %d, want 200", status)
	}
}

func TestOAuthUser_ManualClientRegistersTheShownRedirectURI(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_ManualRedirect")
	f.handler.OAuthProbeCooldown = time.Nanosecond
	w := f.world
	ctx := context.Background()
	wantRedirect := oauthPublicURL + "/api/v1/mcp/oauth/callback"
	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, map[string]any{
		"name": "manual", "alias": "manual", "url": w.as.URL + "/mcp", "auth_type": "oauth_user",
		"oauth_client_id": "pre-registered", "oauth_client_secret": "s3cret", "oauth_scopes": "custom scope",
	})
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var created map[string]any
	if resp.StatusCode != fiber.StatusCreated || json.Unmarshal(raw, &created) != nil {
		t.Fatalf("create = %d %s", resp.StatusCode, raw)
	}
	id := created["id"].(string)
	if created["oauth_redirect_uri"] != wantRedirect {
		t.Errorf("oauth_redirect_uri = %v, want %s", created["oauth_redirect_uri"], wantRedirect)
	}
	// A manual client leaves no registration row: there is nothing to register.
	var rows int
	if err := f.database.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_oauth_clients WHERE server_id = ?", id).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("registration rows of a manual client = %d, %v", rows, err)
	}
	f.reloadCache(t)
	if _, _, status := f.connect(t, f.ownerKey, id); status != fiber.StatusOK {
		t.Fatalf("connect = %d", status)
	}

	// A PATCH that only changes the client id keeps the configured scopes.
	if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_id": "second"}); status != fiber.StatusOK {
		t.Fatalf("change client id = %d", status)
	}
	srv, err := f.database.GetMCPServer(ctx, id)
	if err != nil || srv.OAuthClientID != "second" || srv.OAuthScopes != "custom scope" || srv.OAuthClientMode != "manual" {
		t.Fatalf("after the client id change: %+v, %v; want scopes kept", srv, err)
	}

	// An explicit empty client id is refused, not stored.
	for _, empty := range []string{""} {
		if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_id": empty}); status != fiber.StatusBadRequest {
			t.Errorf("empty oauth_client_id = %d, want 400", status)
		}
	}
	if srv, _ = f.database.GetMCPServer(ctx, id); srv.OAuthClientID != "second" {
		t.Errorf("the client id is %q after a refused update", srv.OAuthClientID)
	}

	// The URI a sign-in would send changes: the administrator has to register
	// it first. The sign-in says so, and rediscovery shows the new URI.
	if _, err := f.database.SQL().ExecContext(ctx, "UPDATE mcp_servers SET oauth_redirect_uri = 'https://old.example/cb' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	f.restoreKeys()
	f.reloadCache(t)
	resp = mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/connect", f.ownerKey, nil)
	raw, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != fiber.StatusConflict || !strings.Contains(string(raw), "oauth_not_ready") {
		t.Errorf("connect with an unregistered redirect URI = %d %s, want 409 oauth_not_ready", resp.StatusCode, raw)
	}
	resp = mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/discover", f.ownerKey, nil)
	raw, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var disc map[string]any
	if resp.StatusCode != fiber.StatusOK || json.Unmarshal(raw, &disc) != nil || disc["redirect_uri"] != wantRedirect || disc["redirect_uri_changed"] != true || disc["client_mode"] != "manual" {
		t.Fatalf("rediscovery = %d %s", resp.StatusCode, raw)
	}
	f.reloadCache(t)
	if _, _, status := f.connect(t, f.ownerKey, id); status != fiber.StatusOK {
		t.Errorf("connect after rediscovery = %d", status)
	}

	// Going back to automatic client identification is a deliberate switch.
	resp = mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/discover", f.ownerKey, map[string]any{"reset_client": true})
	raw, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("reset = %d %s", resp.StatusCode, raw)
	}
	srv, err = f.database.GetMCPServer(ctx, id)
	if err != nil || srv.OAuthClientMode != "cimd" || srv.OAuthClientID != oauthPublicURL+"/oauth/client-metadata.json" || srv.OAuthClientSecretEnc != nil && *srv.OAuthClientSecretEnc != "" {
		t.Errorf("after reset_client: %+v, %v; want cimd with no secret", srv, err)
	}
	if srv.OAuthScopes != "custom scope" {
		t.Errorf("scopes after reset = %q, want the configured ones kept", srv.OAuthScopes)
	}
}

func TestOAuthUser_MetadataScopesApplyOnlyWhenNoneAreConfigured(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_ScopesDefault")
	w := f.world
	ctx := context.Background()
	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, map[string]any{
		"name": "auto", "alias": "auto", "url": w.as.URL + "/mcp", "auth_type": "oauth_user",
	})
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var created map[string]any
	if resp.StatusCode != fiber.StatusCreated || json.Unmarshal(raw, &created) != nil {
		t.Fatalf("create = %d %s", resp.StatusCode, raw)
	}
	id := created["id"].(string)
	if created["oauth_scopes"] != "read offline_access" {
		t.Fatalf("scopes without configuration = %v, want the metadata's", created["oauth_scopes"])
	}
	// The administrator narrows them; a PATCH of only the client id keeps that.
	if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_scopes": "read"}); status != fiber.StatusOK {
		t.Fatalf("set scopes = %d", status)
	}
	if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_id": "pre-registered"}); status != fiber.StatusOK {
		t.Fatalf("change client id = %d", status)
	}
	srv, err := f.database.GetMCPServer(ctx, id)
	if err != nil || srv.OAuthScopes != "read" {
		t.Errorf("scopes = %q, %v; the configured scopes were overwritten", srv.OAuthScopes, err)
	}
}

func TestOAuthUser_DiscoveryDoesNotOverwriteAServerChangedMeanwhile(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_DiscoverRace")
	f.handler.OAuthProbeCooldown = time.Nanosecond
	w := f.world
	ctx := context.Background()
	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/orgs/"+f.org1.ID+"/mcp-servers", f.orgAdminKey,
		map[string]any{"name": "shared", "alias": "shared", "url": w.as.URL + "/mcp", "auth_type": "oauth_user", "oauth_client_id": "manual-client", "oauth_client_secret": "manual-secret"})
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var created map[string]any
	if resp.StatusCode != fiber.StatusCreated || json.Unmarshal(raw, &created) != nil {
		t.Fatalf("create = %d %s", resp.StatusCode, raw)
	}
	id := created["id"].(string)

	entered, release := w.holdMetadata()
	type result struct {
		status int
		body   string
	}
	done := make(chan result, 1)
	go func() {
		// Closed also when a helper ends this goroutine with t.Fatalf, so
		// nothing waits for a result that cannot come.
		defer close(done)
		r := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/discover", f.orgAdminKey, map[string]any{"reset_client": true})
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		done <- result{r.StatusCode, string(b)}
	}()
	// Before the test ends, let the request through and wait for its goroutine.
	t.Cleanup(func() {
		release()
		for range done {
		}
	})
	select {
	case <-entered:
	case got := <-done:
		t.Fatalf("discovery ended before it read the metadata: %d %s", got.status, got.body)
	}

	// While discovery runs, the server is switched to client credentials with a secret of its own.
	patch := map[string]any{
		"auth_type": "oauth", "url": w.as.URL + "/mcp", "oauth_token_url": "https://cc.example/token",
		"oauth_client_id": "cc-client", "oauth_client_secret": "cc-secret",
	}
	if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.orgAdminKey, patch); status != fiber.StatusOK {
		t.Fatalf("switch to client credentials = %d", status)
	}
	release()
	got, ok := <-done
	if !ok {
		t.Fatal("the discovery request did not finish")
	}
	if got.status != fiber.StatusConflict || !strings.Contains(got.body, "server_changed") {
		t.Fatalf("discovery = %d %s, want 409 server_changed", got.status, got.body)
	}
	srv, err := f.database.GetMCPServer(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if srv.AuthType != "oauth" || srv.OAuthClientID != "cc-client" || srv.OAuthTokenURL != "https://cc.example/token" ||
		srv.OAuthClientSecretEnc == nil || *srv.OAuthClientSecretEnc == "" {
		t.Errorf("discovery overwrote the concurrent update: %+v", srv)
	}
}

func TestOAuthUser_MovingToAnotherProviderReplacesDiscoveredScopesOnly(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_ScopeProvenance")
	first := f.world
	second := newOAuthWorld(t)
	second.mu.Lock()
	second.scopes = []string{"write"}
	second.mu.Unlock()
	ctx := context.Background()
	create := func(alias string, extra map[string]any) string {
		body := map[string]any{"name": alias, "alias": alias, "url": first.as.URL + "/mcp", "auth_type": "oauth_user"}
		for k, v := range extra {
			body[k] = v
		}
		resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, body)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var m map[string]any
		if resp.StatusCode != fiber.StatusCreated || json.Unmarshal(raw, &m) != nil {
			t.Fatalf("create %s = %d %s", alias, resp.StatusCode, raw)
		}
		return m["id"].(string)
	}
	discovered := create("discovered", nil)
	configured := create("configured", map[string]any{"oauth_scopes": "custom"})
	f.reloadCache(t)

	for _, id := range []string{discovered, configured} {
		if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"url": second.as.URL + "/mcp"}); status != fiber.StatusOK {
			t.Fatalf("move = %d", status)
		}
	}
	f.reloadCache(t)
	d, err := f.database.GetMCPServer(ctx, discovered)
	if err != nil || d.OAuthScopes != "write offline_access" || !d.OAuthScopesFromDiscovery {
		t.Fatalf("discovered scopes after the move = %q (from discovery %v), %v; want the new provider's", d.OAuthScopes, d.OAuthScopesFromDiscovery, err)
	}
	c, err := f.database.GetMCPServer(ctx, configured)
	if err != nil || c.OAuthScopes != "custom" || c.OAuthScopesFromDiscovery {
		t.Fatalf("configured scopes after the move = %q (from discovery %v), %v; want them kept", c.OAuthScopes, c.OAuthScopesFromDiscovery, err)
	}

	// The sign-in sends the new provider's scopes.
	authURL, _, status := f.connect(t, f.ownerKey, discovered)
	if status != fiber.StatusOK {
		t.Fatalf("connect = %d", status)
	}
	u, _ := url.Parse(authURL)
	if got := u.Query().Get("scope"); got != "write offline_access" || !strings.HasPrefix(authURL, second.as.URL) {
		t.Errorf("authorization url %s sends scope %q, want the new provider's", authURL, got)
	}

	// An explicit scope in a later request makes them configured.
	if status := f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+discovered, f.ownerKey, map[string]any{"oauth_scopes": "write"}); status != fiber.StatusOK {
		t.Fatalf("set scopes = %d", status)
	}
	if d, _ = f.database.GetMCPServer(ctx, discovered); d.OAuthScopes != "write" || d.OAuthScopesFromDiscovery {
		t.Errorf("explicit scopes: %q (from discovery %v)", d.OAuthScopes, d.OAuthScopesFromDiscovery)
	}
}

func TestOAuthUser_ClientRegistrationPreference(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_ClientRegistration")
	w := f.world
	f.handler.OAuthProbeCooldown = time.Nanosecond
	w.mu.Lock()
	w.cimd, w.dcr = true, true
	w.mu.Unlock()
	ctx := context.Background()
	metaURL := oauthPublicURL + "/oauth/client-metadata.json"

	call := func(method, path, key string, body map[string]any) (int, map[string]any) {
		resp := mcpServerRequest(t, f.app, method, path, key, body)
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return resp.StatusCode, m
	}
	create := func(alias string, extra map[string]any) (int, map[string]any) {
		body := map[string]any{"name": alias, "alias": alias, "url": w.as.URL + "/mcp", "auth_type": "oauth_user"}
		for k, v := range extra {
			body[k] = v
		}
		return call(http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey, body)
	}
	check := func(extra map[string]any) (int, map[string]any) {
		body := map[string]any{"url": w.as.URL + "/mcp"}
		for k, v := range extra {
			body[k] = v
		}
		return call(http.MethodPost, "/api/v1/mcp-servers/oauth-check", f.sysAdminKey, body)
	}
	setPrivate := func() {
		f.metaResolver.addrs = []string{"192.168.178.10"}
		f.enableOAuth(oauthPublicURL)
	}
	setPublic := func() {
		f.metaResolver.addrs = []string{"93.184.216.34"}
		f.enableOAuth(oauthPublicURL)
	}

	t.Run("oauth-check reports mode, reachability and reason", func(t *testing.T) {
		status, m := check(nil)
		if status != fiber.StatusOK || m["client_mode"] != "cimd" || m["client_metadata_public"] != true || m["oauth_client_registration"] != "auto" {
			t.Fatalf("public auto: %d %v", status, m)
		}
		status, m = check(map[string]any{"oauth_client_registration": "dcr"})
		if status != fiber.StatusOK || m["client_mode"] != "dcr" || m["oauth_client_registration"] != "dcr" {
			t.Fatalf("dcr: %d %v", status, m)
		}
		setPrivate()
		defer setPublic()
		status, m = check(nil)
		if status != fiber.StatusOK || m["client_mode"] != "dcr" || m["client_metadata_public"] != false || !strings.Contains(fmt.Sprint(m["client_mode_reason"]), "not publicly reachable") {
			t.Fatalf("private auto: %d %v", status, m)
		}
		status, m = check(map[string]any{"oauth_client_registration": "cimd"})
		if status != fiber.StatusOK || m["client_mode"] != "cimd" {
			t.Fatalf("private cimd: %d %v", status, m)
		}
		if status, _ = check(map[string]any{"oauth_client_registration": "bogus"}); status != fiber.StatusBadRequest {
			t.Errorf("unknown preference = %d, want 400", status)
		}
	})

	t.Run("create validates and returns the preference", func(t *testing.T) {
		if status, _ := create("bad", map[string]any{"oauth_client_registration": "bogus"}); status != fiber.StatusBadRequest {
			t.Errorf("unknown preference = %d, want 400", status)
		}
		status, m := create("none-type", map[string]any{"auth_type": "none", "oauth_client_registration": "dcr"})
		if status != fiber.StatusBadRequest {
			t.Errorf("preference on a non oauth_user server = %d, want 400: %v", status, m)
		}
		status, m = create("dflt", nil)
		if status != fiber.StatusCreated || m["oauth_client_registration"] != "auto" || m["oauth_client_mode"] != "cimd" {
			t.Fatalf("default: %d %v", status, m)
		}
		status, m = create("viadcr", map[string]any{"oauth_client_registration": "dcr"})
		if status != fiber.StatusCreated || m["oauth_client_registration"] != "dcr" || m["oauth_client_mode"] != "dcr" || m["oauth_client_id"] != "dcr-client-1" {
			t.Fatalf("dcr: %d %v", status, m)
		}
	})

	t.Run("auto with a private document registers dynamically", func(t *testing.T) {
		setPrivate()
		defer setPublic()
		status, m := create("autoprivate", nil)
		if status != fiber.StatusCreated || m["oauth_client_mode"] != "dcr" || m["oauth_client_registration"] != "auto" {
			t.Fatalf("auto private: %d %v", status, m)
		}
	})

	t.Run("a metadata-only server with a private document is refused with the fixes", func(t *testing.T) {
		w.mu.Lock()
		w.dcr = false
		w.mu.Unlock()
		setPrivate()
		defer func() {
			w.mu.Lock()
			w.dcr = true
			w.mu.Unlock()
			setPublic()
		}()
		status, m := create("cimdonly", nil)
		if status != fiber.StatusBadRequest || errorCode(m) != "oauth_client_required" ||
			!strings.Contains(fmt.Sprint(m["error"]), "oauth_client_metadata_url") {
			t.Fatalf("status = %d, body = %v", status, m)
		}
		if status, m = create("cimdforced", map[string]any{"oauth_client_registration": "cimd"}); status != fiber.StatusCreated || m["oauth_client_mode"] != "cimd" {
			t.Fatalf("explicit cimd: %d %v", status, m)
		}
	})

	t.Run("changing the preference rediscovers and drops tokens when the client changes", func(t *testing.T) {
		status, m := create("switch", nil)
		if status != fiber.StatusCreated || m["oauth_client_mode"] != "cimd" {
			t.Fatalf("create: %d %v", status, m)
		}
		id := m["id"].(string)
		f.reloadCache(t)
		f.signIn(t, f.ownerKey, id, "owner-account")
		if _, err := f.database.GetMCPUserToken(ctx, id, f.owner.ID); err != nil {
			t.Fatalf("no tokens after sign-in: %v", err)
		}
		f.restoreKeys()

		if status, _ = call(http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_registration": "bogus"}); status != fiber.StatusBadRequest {
			t.Errorf("unknown preference = %d, want 400", status)
		}
		// An unchanged preference does nothing.
		if status, _ = call(http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_registration": "auto"}); status != fiber.StatusOK {
			t.Fatalf("same preference = %d", status)
		}
		if _, err := f.database.GetMCPUserToken(ctx, id, f.owner.ID); err != nil {
			t.Errorf("an unchanged preference disconnected the user: %v", err)
		}

		status, m = call(http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_registration": "dcr"})
		if status != fiber.StatusOK || m["oauth_client_registration"] != "dcr" || m["oauth_client_mode"] != "dcr" || m["oauth_client_id"] == metaURL || m["oauth_client_id"] == "" {
			t.Fatalf("to dcr: %d %v", status, m)
		}
		if _, err := f.database.GetMCPUserToken(ctx, id, f.owner.ID); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("tokens survived a change of client: %v", err)
		}

		// Leaving dynamic registration for the metadata document replaces the
		// client; switching the preference to auto with a private document
		// lands on the registered client again without registering anew.
		status, m = call(http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_registration": "cimd"})
		if status != fiber.StatusOK || m["oauth_client_mode"] != "cimd" || m["oauth_client_id"] != metaURL {
			t.Fatalf("to cimd: %d %v", status, m)
		}
		status, m = call(http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_registration": "dcr"})
		if status != fiber.StatusOK || m["oauth_client_mode"] != "dcr" {
			t.Fatalf("to dcr again: %d %v", status, m)
		}
		f.reloadCache(t)
		f.signIn(t, f.ownerKey, id, "owner-account")
		f.restoreKeys()
		w.mu.Lock()
		before := w.registrations
		w.mu.Unlock()
		setPrivate()
		defer setPublic()
		status, m = call(http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_registration": "auto"})
		w.mu.Lock()
		after := w.registrations
		w.mu.Unlock()
		if status != fiber.StatusOK || m["oauth_client_mode"] != "dcr" || after != before {
			t.Errorf("to auto: %d %v, registrations %d -> %d", status, m, before, after)
		}
		if _, err := f.database.GetMCPUserToken(ctx, id, f.owner.ID); err != nil {
			t.Errorf("keeping the same client disconnected the user: %v", err)
		}
	})

	t.Run("discover applies a given preference and reports the outcome", func(t *testing.T) {
		status, m := create("disc", nil)
		if status != fiber.StatusCreated {
			t.Fatalf("create: %d %v", status, m)
		}
		id := m["id"].(string)
		status, m = call(http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/discover", f.ownerKey, map[string]any{"oauth_client_registration": "dcr"})
		if status != fiber.StatusOK || m["client_mode"] != "dcr" || m["oauth_client_registration"] != "dcr" || m["client_metadata_public"] != true {
			t.Fatalf("discover: %d %v", status, m)
		}
		got, err := f.database.GetMCPServer(ctx, id)
		if err != nil || got.OAuthClientRegistration != "dcr" || got.OAuthClientMode != "dcr" {
			t.Errorf("stored = %+v, %v", got, err)
		}
		if status, _ = call(http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/discover", f.ownerKey, map[string]any{"oauth_client_registration": "bogus"}); status != fiber.StatusBadRequest {
			t.Errorf("unknown preference = %d, want 400", status)
		}
		// Without a body the stored preference stays.
		status, m = call(http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/discover", f.ownerKey, nil)
		if status != fiber.StatusOK || m["oauth_client_registration"] != "dcr" || m["client_mode"] != "dcr" {
			t.Errorf("rediscover: %d %v", status, m)
		}
	})
}

func TestOAuthUser_SwitchingToMetadataDocumentDropsTheRegisteredSecret(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_DropSecret")
	w := f.world
	w.mu.Lock()
	w.cimd, w.dcr, w.dcrSecret = true, true, true
	w.mu.Unlock()
	ctx := context.Background()

	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey,
		map[string]any{"name": "sec", "alias": "sec", "url": w.as.URL + "/mcp", "auth_type": "oauth_user", "oauth_client_registration": "dcr"})
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var created map[string]any
	if resp.StatusCode != fiber.StatusCreated || json.Unmarshal(raw, &created) != nil || created["has_oauth_client_secret"] != true {
		t.Fatalf("create = %d %s, want a dcr server with a secret", resp.StatusCode, raw)
	}
	id := created["id"].(string)

	resp = mcpServerRequest(t, f.app, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_registration": "cimd"})
	raw, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var patched map[string]any
	if resp.StatusCode != fiber.StatusOK || json.Unmarshal(raw, &patched) != nil || patched["oauth_client_mode"] != "cimd" || patched["has_oauth_client_secret"] != false {
		t.Fatalf("switch to cimd = %d %s, want cimd without a secret", resp.StatusCode, raw)
	}
	srv, err := f.database.GetMCPServer(ctx, id)
	if err != nil || (srv.OAuthClientSecretEnc != nil && *srv.OAuthClientSecretEnc != "") {
		t.Fatalf("stored secret after the switch: %v, %v", srv, err)
	}

	f.reloadCache(t)
	w.mu.Lock()
	w.tokenAuth = nil
	w.mu.Unlock()
	f.signIn(t, f.ownerKey, id, "owner-account")
	w.mu.Lock()
	seen := append([]string(nil), w.tokenAuth...)
	w.mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("no token request was made")
	}
	for _, a := range seen {
		if a != "|" {
			t.Errorf("token request carried client authentication: %q", a)
		}
	}

	// Discovery on a metadata-document server with a leftover secret also drops it.
	if _, err := f.database.SQL().ExecContext(ctx, "UPDATE mcp_servers SET oauth_client_secret_enc = 'stale' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	f.handler.OAuthProbeCooldown = time.Nanosecond
	if status := f.status(t, http.MethodPost, "/api/v1/mcp-servers/"+id+"/oauth/discover", f.ownerKey, nil); status != fiber.StatusOK {
		t.Fatalf("discover = %d", status)
	}
	if srv, err = f.database.GetMCPServer(ctx, id); err != nil || (srv.OAuthClientSecretEnc != nil && *srv.OAuthClientSecretEnc != "") {
		t.Errorf("discover kept the stale secret: %v, %v", srv, err)
	}
}

func TestOAuthUser_PatchRediscoveryDoesNotOverwriteAServerChangedMeanwhile(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_PatchRace")
	w := f.world
	w.mu.Lock()
	w.cimd, w.dcr = true, true
	w.mu.Unlock()
	ctx := context.Background()
	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/me/mcp-servers", f.ownerKey,
		map[string]any{"name": "race", "alias": "race", "url": w.as.URL + "/mcp", "auth_type": "oauth_user"})
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var created map[string]any
	if resp.StatusCode != fiber.StatusCreated || json.Unmarshal(raw, &created) != nil {
		t.Fatalf("create = %d %s", resp.StatusCode, raw)
	}
	id := created["id"].(string)

	w.mu.Lock()
	before := w.registrations
	w.mu.Unlock()
	entered, release := w.holdMetadata()
	done := make(chan int, 1)
	go func() {
		// Closed also when f.status ends this goroutine with t.Fatalf.
		defer close(done)
		done <- f.status(t, http.MethodPatch, "/api/v1/mcp-servers/"+id, f.ownerKey, map[string]any{"oauth_client_registration": "dcr"})
	}()
	// Before the test ends, let the request through and wait for its goroutine.
	t.Cleanup(func() {
		release()
		for range done {
		}
	})
	select {
	case <-entered:
	case status := <-done:
		t.Fatalf("patch ended before it read the metadata: %d", status)
	}
	// A concurrent change advances the generation while the rediscovery runs.
	if _, err := f.database.SQL().ExecContext(ctx, "UPDATE mcp_servers SET oauth_generation = oauth_generation + 1 WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	release()
	if status := <-done; status != fiber.StatusConflict {
		t.Fatalf("patch = %d, want 409", status)
	}
	srv, err := f.database.GetMCPServer(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if srv.OAuthClientRegistration != "auto" || srv.OAuthClientMode != "cimd" {
		t.Errorf("the rediscovery was applied to a changed server: %+v", srv)
	}
	if _, err := f.database.GetMCPOAuthClient(ctx, id, w.as.URL); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("the registration this request made was not rolled back: %v", err)
	}
	w.mu.Lock()
	registrations := w.registrations
	w.mu.Unlock()
	if registrations != before+1 {
		t.Errorf("registrations %d -> %d, want exactly one made by the request", before, registrations)
	}
}

func TestOAuthUser_CheckContract(t *testing.T) {
	t.Parallel()
	f := newOAuthFixture(t, "TestOAuthUser_CheckContract")
	f.handler.OAuthProbeCooldown = time.Nanosecond
	w := f.world
	check := func(extra map[string]any) (int, map[string]any) {
		body := map[string]any{"url": w.as.URL + "/mcp"}
		for k, v := range extra {
			body[k] = v
		}
		resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/mcp-servers/oauth-check", f.sysAdminKey, body)
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return resp.StatusCode, m
	}

	// Neither registration nor metadata documents: no mode applies.
	w.mu.Lock()
	w.cimd, w.dcr = false, false
	w.mu.Unlock()
	status, m := check(nil)
	if status != fiber.StatusBadRequest || errorCode(m) != "oauth_client_required" {
		t.Errorf("no mode: %d %v, want 400 oauth_client_required", status, m)
	}
	details, _ := m["error"].(map[string]any)["details"].(map[string]any)
	if details["issuer"] != w.as.URL || details["redirect_uri"] != oauthPublicURL+"/api/v1/mcp/oauth/callback" {
		t.Errorf("no mode: details = %v, want the issuer and the redirect uri to register", details)
	}
	// A manual client id wins, as it does on save.
	status, m = check(map[string]any{"oauth_client_id": "my-client", "oauth_client_registration": "dcr"})
	if status != fiber.StatusOK || m["client_mode"] != "manual" {
		t.Errorf("manual: %d %v", status, m)
	}

	// Metadata documents only, with a private document: the error names the fixes
	// and neither it nor the reason reveals the document URL or host.
	w.mu.Lock()
	w.cimd = true
	w.mu.Unlock()
	f.metaResolver.addrs = []string{"192.168.178.10"}
	f.enableOAuth(oauthPublicURL)
	status, m = check(nil)
	errBody, _ := m["error"].(map[string]any)
	text := fmt.Sprint(errBody["message"])
	if status != fiber.StatusBadRequest || !strings.Contains(text, "oauth_client_metadata_url") {
		t.Fatalf("private cimd-only: %d %v", status, m)
	}
	if strings.Contains(text, "example") || strings.Contains(text, "client-metadata.json") || strings.Contains(text, "http") {
		t.Errorf("the error leaks the document URL or host: %s", text)
	}
	f.metaResolver.addrs = []string{"93.184.216.34"}
	f.enableOAuth(oauthPublicURL)
}
