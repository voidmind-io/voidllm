package userauth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/dbtest"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

const publicURL = "https://voidllm.example"

type env struct {
	t     *testing.T
	prov  *provider
	db    *db.DB
	svc   *userauth.Service
	org   *db.Org
	alice *db.User
	bob   *db.User
	key   []byte
	logs  *bytes.Buffer

	mu     sync.Mutex
	events []userauth.Event
}

func newEnv(t *testing.T, p *provider) *env {
	t.Helper()
	ctx := context.Background()
	database := dbtest.Open(t)

	e := &env{t: t, prov: p, db: database, key: bytes.Repeat([]byte{7}, 32), logs: &bytes.Buffer{}}
	org, err := database.CreateOrg(ctx, db.CreateOrgParams{Name: "Org", Slug: "org"})
	if err != nil {
		t.Fatalf("create org: %v", err)
	}
	e.org = org
	mkUser := func(email string) *db.User {
		u, uErr := database.CreateUser(ctx, db.CreateUserParams{Email: email, DisplayName: email})
		if uErr != nil {
			t.Fatalf("create user: %v", uErr)
		}
		if _, mErr := database.CreateOrgMembership(ctx, db.CreateOrgMembershipParams{OrgID: org.ID, UserID: u.ID, Role: "member"}); mErr != nil {
			t.Fatalf("membership: %v", mErr)
		}
		return u
	}
	e.alice = mkUser("alice@example.test")
	e.bob = mkUser("bob@example.test")

	e.svc = userauth.NewService(userauth.Config{
		DB:            database,
		EncryptionKey: e.key,
		HTTPClient:    p.srv.Client(),
		PublicURL:     publicURL, Resolver: publicResolver{},
		Log: slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		OnEvent: func(ev userauth.Event) {
			e.mu.Lock()
			e.events = append(e.events, ev)
			e.mu.Unlock()
		},
	})
	return e
}

func (e *env) eventKinds() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	kinds := make([]string, len(e.events))
	for i, ev := range e.events {
		kinds[i] = ev.Kind
	}
	return kinds
}

// addServer discovers the provider and stores a shared (org scoped) server for
// it; clientID, when non-empty, selects manual mode.
func (e *env) addServer(alias, clientID, clientSecret string) *db.MCPServer {
	e.t.Helper()
	ctx := context.Background()
	disc, err := e.svc.Discover(ctx, e.prov.url()+"/mcp")
	if err != nil {
		e.t.Fatalf("discover: %v", err)
	}
	choice, err := e.svc.ChooseClientMode(ctx, disc, clientID, "")
	mode := choice.Mode
	if err != nil {
		e.t.Fatalf("choose mode: %v", err)
	}
	id := e.svc.ClientMetadataURL()
	if mode == userauth.ClientModeManual {
		id = clientID
	}
	orgID := e.org.ID
	params := db.CreateMCPServerParams{
		Name: alias, Alias: alias, URL: e.prov.url() + "/mcp", AuthType: mcp.AuthTypeOAuthUser,
		OrgID: &orgID, OAuthClientMode: mode, OAuthIssuer: disc.Issuer, OAuthAuthorizationEndpoint: disc.AuthorizationEndpoint,
		OAuthTokenURL: disc.TokenEndpoint, OAuthRevocationEndpoint: disc.RevocationEndpoint, OAuthResource: disc.Resource,
		OAuthScopes: disc.Scopes, OAuthClientID: id,
		OAuthRedirectURI: e.svc.RedirectURIFor(disc.Issuer, disc.IssParameterSupported),
	}
	srv, err := e.db.CreateMCPServer(ctx, params)
	if err != nil {
		e.t.Fatalf("create server: %v", err)
	}
	if clientSecret != "" {
		enc, encErr := crypto.EncryptString(clientSecret, e.key, []byte("mcp_server:"+srv.ID))
		if encErr != nil {
			e.t.Fatal(encErr)
		}
		srv, err = e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{
			OAuthClientSecretEnc: &enc, ExpectedURL: &srv.URL, ExpectedOAuthTokenURL: &srv.OAuthTokenURL, ExpectedAuthType: &srv.AuthType,
		})
		if err != nil {
			e.t.Fatalf("store secret: %v", err)
		}
	}
	return srv
}

// browser follows the authorization URL like a browser would and returns the
// callback parameters the provider redirects to.
func (e *env) browser(authURL, loginAs string) url.Values {
	e.t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		e.t.Fatal(err)
	}
	q := u.Query()
	q.Set("login_as", loginAs)
	u.RawQuery = q.Encode()
	client := *e.prov.srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Get(u.String())
	if err != nil {
		e.t.Fatalf("authorize: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	loc, err := resp.Location()
	if err != nil {
		e.t.Fatalf("authorize redirect: %v", err)
	}
	return loc.Query()
}

// signIn runs the whole flow for user and returns the completion.
func (e *env) signIn(srv *db.MCPServer, user *db.User, loginAs string) *userauth.Completion {
	e.t.Helper()
	begin, err := e.svc.Begin(context.Background(), srv, user.ID, e.org.ID, "/mcp-servers")
	if err != nil {
		e.t.Fatalf("begin: %v", err)
	}
	cb := e.browser(begin.AuthorizationURL, loginAs)
	return e.svc.Complete(context.Background(), userauth.CallbackParams{
		State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: begin.BrowserBinding,
	})
}

func mustConnect(t *testing.T, c *userauth.Completion) {
	t.Helper()
	if c.ErrorCode != "" {
		t.Fatalf("sign-in failed with code %q", c.ErrorCode)
	}
}

func TestDiscover_WellKnownAndChallenge(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	p.issParam = true
	e := newEnv(t, p)

	d, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if d.Resource != p.url()+"/mcp" || d.Issuer != p.url() || d.TokenEndpoint != p.url()+"/token" ||
		d.AuthorizationEndpoint != p.url()+"/authorize" || d.RevocationEndpoint != p.url()+"/revoke" {
		t.Fatalf("unexpected discovery: %+v", d)
	}
	if !d.CIMDSupported || !d.IssParameterSupported {
		t.Errorf("flags not parsed: %+v", d)
	}
	if want := "family:read family:write offline_access"; d.Scopes != want {
		t.Errorf("Scopes = %q, want %q", d.Scopes, want)
	}
}

func TestDiscover_ChallengeMetadataURLAndScope(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.route("/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="x", resource_metadata="`+p.url()+`/meta/prm.json", scope="only:this"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	p.route("/meta/prm.json", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"resource": p.url() + "/mcp", "authorization_servers": []string{p.url()}, "scopes_supported": []string{"ignored"}})
	})
	// The well-known location is absent; only the challenge can lead to it.
	p.route("/.well-known/oauth-protected-resource", http.NotFound)
	e := newEnv(t, p)
	d, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if d.Scopes != "only:this offline_access" {
		t.Errorf("Scopes = %q, want challenge scope plus offline_access", d.Scopes)
	}
}

func TestDiscover_PathInsertedAndRootFallback(t *testing.T) {
	t.Parallel()
	t.Run("path inserted wins", func(t *testing.T) {
		p := newProvider(t)
		p.route("/.well-known/oauth-protected-resource/tenant/mcp", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{"resource": p.url() + "/tenant/mcp", "authorization_servers": []string{p.url()}})
		})
		e := newEnv(t, p)
		d, err := e.svc.Discover(context.Background(), p.url()+"/tenant/mcp")
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if d.Resource != p.url()+"/tenant/mcp" {
			t.Errorf("Resource = %q", d.Resource)
		}
	})
	t.Run("root fallback for the exact resource", func(t *testing.T) {
		p := newProvider(t)
		e := newEnv(t, p)
		// The default root document names /mcp, which is the server URL.
		d, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if d.Resource != p.url()+"/mcp" {
			t.Errorf("Resource = %q", d.Resource)
		}
	})
	t.Run("a resource at another path of the same origin is refused (RFC 9728 section 3.3)", func(t *testing.T) {
		p := newProvider(t)
		e := newEnv(t, p)
		// The root document names /mcp while the server URL is /entwickler/mcp.
		if _, err := e.svc.Discover(context.Background(), p.url()+"/entwickler/mcp"); !errors.Is(err, userauth.ErrDiscoveryFailed) {
			t.Fatalf("err = %v, want ErrDiscoveryFailed", err)
		}
	})
}

func TestDiscover_NoResourceMetadataUsesOwnOrigin(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.route("/.well-known/oauth-protected-resource", http.NotFound)
	e := newEnv(t, p)
	d, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if d.Issuer != p.url() || d.Resource != p.url()+"/mcp" {
		t.Errorf("unexpected discovery: %+v", d)
	}
}

func TestDiscover_CrossOriginAuthorizationServerOnlyViaMetadata(t *testing.T) {
	t.Parallel()
	as := newProvider(t)
	rs := newProvider(t)
	rs.route("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"resource": rs.url() + "/mcp", "authorization_servers": []string{as.url()}})
	})
	e := newEnv(t, rs)
	// The authorization server is on another origin; the client must trust the
	// certificates of both test servers.
	e.svc = userauth.NewService(userauth.Config{
		DB: e.db, EncryptionKey: e.key, HTTPClient: bothTrusting(t, as, rs), PublicURL: publicURL, Resolver: publicResolver{},
	})
	d, err := e.svc.Discover(context.Background(), rs.url()+"/mcp")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if d.Issuer != as.url() || d.Resource != rs.url()+"/mcp" {
		t.Errorf("unexpected discovery: %+v", d)
	}

	// Without the metadata listing it, the server's own origin is the only
	// authorization server consulted.
	rs.route("/.well-known/oauth-protected-resource", http.NotFound)
	rs.route("/.well-known/oauth-authorization-server", http.NotFound)
	rs.route("/.well-known/openid-configuration", http.NotFound)
	if _, err := e.svc.Discover(context.Background(), rs.url()+"/mcp"); err == nil {
		t.Fatal("discovery succeeded although no metadata of the own origin exists")
	}
}

func TestDiscover_Rejections(t *testing.T) {
	t.Parallel()
	cases := map[string]func(p *provider){
		"resource on another origin": func(p *provider) {
			p.route("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{"resource": "https://other.example/mcp", "authorization_servers": []string{p.url()}})
			})
		},
		"metadata without authorization servers": func(p *provider) {
			p.route("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{"resource": p.url() + "/mcp"})
			})
		},
		"issuer mismatch": func(p *provider) {
			p.route("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, p.asMetadata("https://evil.example"))
			})
		},
		"no PKCE S256": func(p *provider) { p.noS256 = true },
		"plain http authorization server": func(p *provider) {
			p.route("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{"resource": p.url() + "/mcp", "authorization_servers": []string{"http://" + strings.TrimPrefix(p.url(), "https://")}})
			})
		},
		"oversized metadata": func(p *provider) {
			p.route("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(bytes.Repeat([]byte(" "), 2<<20))
			})
		},
		"redirecting metadata": func(p *provider) {
			p.route("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/elsewhere", http.StatusFound)
			})
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)
			setup(p)
			e := newEnv(t, p)
			_, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
			if !errors.Is(err, userauth.ErrDiscoveryFailed) {
				t.Fatalf("err = %v, want ErrDiscoveryFailed", err)
			}
		})
	}
	t.Run("plain http server url", func(t *testing.T) {
		p := newProvider(t)
		e := newEnv(t, p)
		if _, err := e.svc.Discover(context.Background(), "http://example.test/mcp"); !errors.Is(err, userauth.ErrDiscoveryFailed) {
			t.Fatalf("err = %v, want ErrDiscoveryFailed", err)
		}
	})
}

func TestDiscover_IssuerWithPathAndOIDCFallback(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	issuer := p.url() + "/tenant1"
	p.route("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"resource": p.url() + "/mcp", "authorization_servers": []string{issuer}})
	})
	// Only the OpenID Connect location with path appended exists.
	p.route("/tenant1/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, p.asMetadata(issuer))
	})
	e := newEnv(t, p)
	d, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if d.Issuer != issuer {
		t.Errorf("Issuer = %q, want %q", d.Issuer, issuer)
	}
}

func TestClientIdentity_ModeOrderAndCIMDDocument(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	p.registration = true
	e := newEnv(t, p)
	d, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	if c, _ := e.svc.ChooseClientMode(context.Background(), d, "my-client", ""); c.Mode != userauth.ClientModeManual {
		t.Errorf("with a client id: mode = %q, want manual", c.Mode)
	}
	if c, _ := e.svc.ChooseClientMode(context.Background(), d, "", ""); c.Mode != userauth.ClientModeCIMD {
		t.Errorf("cimd and registration: mode = %q, want cimd", c.Mode)
	}
	d.CIMDSupported = false
	if c, _ := e.svc.ChooseClientMode(context.Background(), d, "", ""); c.Mode != userauth.ClientModeDCR {
		t.Errorf("registration only: mode = %q, want dcr", c.Mode)
	}
	d.RegistrationEndpoint = ""
	if _, err := e.svc.ChooseClientMode(context.Background(), d, "", ""); !errors.Is(err, userauth.ErrNoClientIdentity) {
		t.Errorf("neither: err = %v, want ErrNoClientIdentity", err)
	}

	doc, err := e.svc.ClientMetadataDocument()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"client_id":"https://voidllm.example/oauth/client-metadata.json"`,
		`"client_name":"VoidLLM"`,
		`"redirect_uris":["https://voidllm.example/api/v1/mcp/oauth/callback"]`,
		`"grant_types":["authorization_code","refresh_token"]`,
		`"response_types":["code"]`,
		`"token_endpoint_auth_method":"none"`,
	} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("client metadata document lacks %s: %s", want, doc)
		}
	}
}

func TestRegisterClient_DCR(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.registration = true
	e := newEnv(t, p)
	// Create the server row first (registration is stored per server).
	d, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	orgID := e.org.ID
	srv, err := e.db.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
		Name: "dcr", Alias: "dcr", URL: p.url() + "/mcp", AuthType: mcp.AuthTypeOAuthUser, OrgID: &orgID,
	})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := e.svc.RegisterClient(context.Background(), srv.ID, d)
	if err != nil {
		t.Fatalf("RegisterClient: %v", err)
	}
	if reg.ClientID != "dcr-client-1" {
		t.Errorf("ClientID = %q", reg.ClientID)
	}
	if len(p.registered) != 1 {
		t.Fatalf("registrations = %d, want 1", len(p.registered))
	}
	if uris, _ := p.registered[0]["redirect_uris"].([]any); len(uris) != 1 || uris[0] != e.svc.RedirectURI() {
		t.Errorf("redirect_uris = %v", p.registered[0]["redirect_uris"])
	}
	stored, err := e.db.GetMCPOAuthClient(context.Background(), srv.ID, d.Issuer)
	if err != nil {
		t.Fatalf("stored client: %v", err)
	}
	if stored.RegistrationAccessTokenEnc == nil || strings.Contains(*stored.RegistrationAccessTokenEnc, "reg-token-secret") {
		t.Errorf("registration access token is not stored encrypted")
	}
	// A second call reuses the registration.
	if _, err := e.svc.RegisterClient(context.Background(), srv.ID, d); err != nil {
		t.Fatal(err)
	}
	if len(p.registered) != 1 {
		t.Errorf("registrations = %d after reuse, want 1", len(p.registered))
	}
}

func TestFlow_CIMD_PKCEResourceAndEncryptedStorage(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	p.issParam = true
	e := newEnv(t, p)
	srv := e.addServer("cimd", "", "")
	if srv.OAuthClientMode != userauth.ClientModeCIMD || srv.OAuthClientID != e.svc.ClientMetadataURL() {
		t.Fatalf("server not in cimd mode: %q %q", srv.OAuthClientMode, srv.OAuthClientID)
	}

	begin, err := e.svc.Begin(context.Background(), srv, e.alice.ID, e.org.ID, "/mcp-servers")
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	u, _ := url.Parse(begin.AuthorizationURL)
	q := u.Query()
	for key, want := range map[string]string{
		"response_type": "code", "client_id": e.svc.ClientMetadataURL(), "redirect_uri": e.svc.RedirectURI(),
		"code_challenge_method": "S256", "resource": p.url() + "/mcp", "scope": "family:read family:write offline_access",
	} {
		if q.Get(key) != want {
			t.Errorf("authorization parameter %s = %q, want %q", key, q.Get(key), want)
		}
	}
	if q.Get("state") != begin.State || q.Get("code_challenge") == "" {
		t.Errorf("state or challenge missing")
	}

	cb := e.browser(begin.AuthorizationURL, "alice")
	done := e.svc.Complete(context.Background(), userauth.CallbackParams{
		State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: begin.BrowserBinding,
	})
	mustConnect(t, done)
	if done.ServerID != srv.ID || done.UserID != e.alice.ID || done.RedirectPath != "/mcp-servers" {
		t.Errorf("completion = %+v", done)
	}

	form := p.lastTokenForm()
	if form.Get("code_verifier") == "" || form.Get("resource") != p.url()+"/mcp" || form.Get("redirect_uri") != e.svc.RedirectURI() ||
		form.Get("client_id") != e.svc.ClientMetadataURL() || form.Get("grant_type") != "authorization_code" {
		t.Errorf("token request = %v", form)
	}
	if got := p.tokenAuths[len(p.tokenAuths)-1]; got != "" {
		t.Errorf("a public client sent an Authorization header: %q", got)
	}

	tok, err := e.svc.AccessToken(context.Background(), srv.ID, e.alice.ID, bindingOf(srv))
	if err != nil {
		t.Fatalf("AccessToken: %v", err)
	}
	if p.subjectOf(tok) != "alice" {
		t.Errorf("token %q was not issued to alice", tok)
	}

	// The stored columns hold ciphertext only, bound to server and user.
	row, err := e.db.GetMCPUserToken(context.Background(), srv.ID, e.alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(row.AccessTokenEnc, tok) || row.RefreshTokenEnc == nil || strings.Contains(*row.RefreshTokenEnc, "rt-") {
		t.Errorf("tokens are not stored encrypted")
	}
	if _, err := crypto.DecryptString(row.AccessTokenEnc, e.key, []byte("mcp_user_token:"+srv.ID+":"+e.bob.ID)); err == nil {
		t.Errorf("ciphertext decrypts under another user's AAD")
	}
	if row.Binding.Issuer != p.url() || row.Binding.Resource != p.url()+"/mcp" || row.Binding.ClientID != e.svc.ClientMetadataURL() ||
		row.Binding.TokenURL != p.url()+"/token" || row.Binding.ServerURL != srv.URL {
		t.Errorf("binding = %+v", row.Binding)
	}
	if kinds := e.eventKinds(); len(kinds) != 1 || kinds[0] != userauth.EventConnect {
		t.Errorf("events = %v, want one connect", kinds)
	}
}

func TestFlow_ManualClientUsesBasicAuth(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true // manual still wins
	e := newEnv(t, p)
	srv := e.addServer("manual", "my-client", "my-secret")
	if srv.OAuthClientMode != userauth.ClientModeManual {
		t.Fatalf("mode = %q", srv.OAuthClientMode)
	}
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	form := p.lastTokenForm()
	if form.Get("client_id") != "" {
		t.Errorf("client_id in body with a client secret: %q", form.Get("client_id"))
	}
	auth := p.tokenAuths[len(p.tokenAuths)-1]
	if !strings.HasPrefix(auth, "Basic ") {
		t.Errorf("Authorization = %q, want Basic", auth)
	}
}

func TestCallback_StateRules(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("states", "", "")
	ctx := context.Background()

	start := func(user *db.User) (*userauth.BeginResult, url.Values) {
		b, err := e.svc.Begin(ctx, srv, user.ID, e.org.ID, "/mcp-servers")
		if err != nil {
			t.Fatal(err)
		}
		return b, e.browser(b.AuthorizationURL, "alice")
	}

	t.Run("replay is refused", func(t *testing.T) {
		b, cb := start(e.alice)
		params := userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding}
		mustConnect(t, e.svc.Complete(ctx, params))
		if c := e.svc.Complete(ctx, params); c.ErrorCode != userauth.CodeInvalidState {
			t.Errorf("replay code = %q, want invalid_state", c.ErrorCode)
		}
	})
	t.Run("expired is refused", func(t *testing.T) {
		b, cb := start(e.alice)
		if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_oauth_states SET expires_at = ?", db.FormatTimestamp(time.Now().Add(-time.Minute))); err != nil {
			t.Fatal(err)
		}
		c := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding})
		if c.ErrorCode != userauth.CodeInvalidState {
			t.Errorf("expired code = %q, want invalid_state", c.ErrorCode)
		}
	})
	t.Run("unknown state is refused", func(t *testing.T) {
		if c := e.svc.Complete(ctx, userauth.CallbackParams{State: "nope", Code: "x", BrowserBinding: "nope"}); c.ErrorCode != userauth.CodeInvalidState {
			t.Errorf("code = %q", c.ErrorCode)
		}
		if c := e.svc.Complete(ctx, userauth.CallbackParams{Code: "x"}); c.ErrorCode != userauth.CodeInvalidState {
			t.Errorf("missing state code = %q", c.ErrorCode)
		}
	})
	t.Run("another browser is refused and the state is burned", func(t *testing.T) {
		// The cookie value is independent of the state: presenting the state
		// itself, nothing, or another value never completes the sign-in.
		for _, which := range []string{"someone-elses", "", "state"} {
			b, cb := start(e.alice)
			binding := which
			if which == "state" {
				binding = b.State
			}
			bad := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: binding})
			if bad.ErrorCode != userauth.CodeBrowserMismatch {
				t.Errorf("binding %q: code = %q, want browser_mismatch", which, bad.ErrorCode)
			}
			p := userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding}
			if c := e.svc.Complete(ctx, p); c.ErrorCode != userauth.CodeInvalidState {
				t.Errorf("binding %q: reuse after a mismatch: code = %q, want invalid_state", which, c.ErrorCode)
			}
		}
		b, cb := start(e.alice)
		if b.BrowserBinding == b.State || len(b.BrowserBinding) < 43 {
			t.Errorf("the browser binding is not an independent 32-byte value: %q", b.BrowserBinding)
		}
		mustConnect(t, e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding}))
	})
	t.Run("tokens go to the user the state was created for", func(t *testing.T) {
		b, cb := start(e.bob)
		mustConnect(t, e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding}))
		if _, err := e.db.GetMCPUserToken(ctx, srv.ID, e.bob.ID); err != nil {
			t.Errorf("bob has no token: %v", err)
		}
	})
	t.Run("provider error and denial map to fixed codes", func(t *testing.T) {
		b, cb := start(e.alice)
		c := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Error: "access_denied", Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding})
		if c.ErrorCode != userauth.CodeAccessDenied {
			t.Errorf("code = %q, want access_denied", c.ErrorCode)
		}
		b, cb = start(e.alice)
		c = e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Error: "server_error<script>", Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding})
		if c.ErrorCode != userauth.CodeProviderError {
			t.Errorf("code = %q, want provider_error", c.ErrorCode)
		}
	})
	t.Run("failed exchange stores nothing", func(t *testing.T) {
		p.mu.Lock()
		p.exchangeFails = true
		p.mu.Unlock()
		defer func() { p.mu.Lock(); p.exchangeFails = false; p.mu.Unlock() }()
		if _, err := e.db.DeleteMCPUserToken(ctx, srv.ID, e.alice.ID); err != nil {
			t.Fatal(err)
		}
		c := e.signIn(srv, e.alice, "alice")
		if c.ErrorCode != userauth.CodeExchangeFailed {
			t.Errorf("code = %q, want exchange_failed", c.ErrorCode)
		}
		if _, err := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("a token exists after a failed exchange: %v", err)
		}
	})
}

func TestCallback_IssuerChecks(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	p.issParam = true
	e := newEnv(t, p)
	srv := e.addServer("iss", "", "")
	ctx := context.Background()

	begin := func() (*userauth.BeginResult, url.Values) {
		b, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
		if err != nil {
			t.Fatal(err)
		}
		return b, e.browser(b.AuthorizationURL, "alice")
	}
	b, cb := begin()
	c := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: "https://evil.example", BrowserBinding: b.BrowserBinding})
	if c.ErrorCode != userauth.CodeIssuerMismatch {
		t.Errorf("wrong iss: code = %q, want issuer_mismatch", c.ErrorCode)
	}
	b, cb = begin()
	c = e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), BrowserBinding: b.BrowserBinding})
	if c.ErrorCode != userauth.CodeIssuerMismatch {
		t.Errorf("missing iss although promised: code = %q, want issuer_mismatch", c.ErrorCode)
	}
	b, cb = begin()
	mustConnect(t, e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding}))
}

func TestBegin_Preconditions(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("pre", "", "")
	ctx := context.Background()

	stale := *srv
	stale.OAuthTokenURL = p.url() + "/other-token"
	if _, err := e.svc.Begin(ctx, &stale, e.alice.ID, e.org.ID, "/x"); !errors.Is(err, userauth.ErrServerNotReady) {
		t.Errorf("changed endpoints: err = %v, want ErrServerNotReady", err)
	}
	bare := *srv
	bare.OAuthIssuer = ""
	if _, err := e.svc.Begin(ctx, &bare, e.alice.ID, e.org.ID, "/x"); !errors.Is(err, userauth.ErrServerNotReady) {
		t.Errorf("undiscovered: err = %v, want ErrServerNotReady", err)
	}
	off := userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client()})
	if _, err := off.Begin(ctx, srv, e.alice.ID, e.org.ID, "/x"); !errors.Is(err, userauth.ErrNotEnabled) {
		t.Errorf("no public url: err = %v, want ErrNotEnabled", err)
	}
}

func TestTokens_RefreshRotationAndSingleflight(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	p.rotate = true
	e := newEnv(t, p)
	srv := e.addServer("rotate", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	firstRow, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	first, _ := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))

	// Make the stored token look expired.
	past := db.FormatTimestamp(time.Now().Add(-time.Minute))
	if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", past); err != nil {
		t.Fatal(err)
	}
	// Drop the in-memory copy by connecting a fresh service over the same store.
	e.svc = userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{}})

	var wg sync.WaitGroup
	results := make([]string, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
			if err != nil {
				t.Errorf("AccessToken: %v", err)
			}
			results[i] = tok
		}()
	}
	wg.Wait()
	for _, tok := range results {
		if tok == "" || tok == first || p.subjectOf(tok) != "alice" {
			t.Fatalf("unexpected token %q", tok)
		}
	}
	if p.refreshHits > 2 {
		t.Errorf("refresh requests = %d for 8 concurrent callers", p.refreshHits)
	}
	form := p.lastTokenForm()
	if form.Get("grant_type") != "refresh_token" || form.Get("resource") != p.url()+"/mcp" || form.Get("client_id") != e.svc.ClientMetadataURL() {
		t.Errorf("refresh request = %v", form)
	}
	row, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if row.RefreshTokenEnc == nil || *row.RefreshTokenEnc == *firstRow.RefreshTokenEnc {
		t.Errorf("the rotated refresh token was not stored")
	}
	if row.Status != db.MCPUserTokenConnected {
		t.Errorf("status = %q", row.Status)
	}
}

func TestTokens_RefreshWithoutRotationKeepsRefreshToken(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("norotate", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	before, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", db.FormatTimestamp(time.Now().Add(10*time.Second))); err != nil {
		t.Fatal(err)
	}
	e.svc = userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{}})
	// 10 s left is inside the 30 s skew: the token must be refreshed.
	if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv)); err != nil {
		t.Fatal(err)
	}
	after, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if *after.RefreshTokenEnc != *before.RefreshTokenEnc {
		t.Errorf("the refresh token changed although none was issued")
	}
	if after.AccessTokenEnc == before.AccessTokenEnc {
		t.Errorf("the access token was not replaced")
	}
}

func TestTokens_RefreshFailure(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("fail", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	expire := func() {
		if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", db.FormatTimestamp(time.Now().Add(-time.Minute))); err != nil {
			t.Fatal(err)
		}
		e.svc = userauth.NewService(userauth.Config{
			DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{},
			OnEvent: func(ev userauth.Event) { e.mu.Lock(); e.events = append(e.events, ev); e.mu.Unlock() },
		})
	}

	// A server error is transient: the user stays connected.
	p.mu.Lock()
	p.refreshStatus, p.refreshError = http.StatusInternalServerError, "server_error"
	p.mu.Unlock()
	expire()
	_, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
	if err == nil || errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Fatalf("transient failure: err = %v, want a plain error", err)
	}
	row, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if row.Status != db.MCPUserTokenConnected {
		t.Errorf("status after transient failure = %q", row.Status)
	}

	// invalid_grant is final: refresh_failed and the connect error.
	p.mu.Lock()
	p.refreshStatus, p.refreshError = http.StatusBadRequest, "invalid_grant"
	p.mu.Unlock()
	_, err = e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
	if !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Fatalf("definitive failure: err = %v, want ErrUserAuthRequired", err)
	}
	row, _ = e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if row.Status != db.MCPUserTokenRefreshFailed {
		t.Errorf("status = %q, want refresh_failed", row.Status)
	}
	if kinds := e.eventKinds(); kinds[len(kinds)-1] != userauth.EventRefreshFailed {
		t.Errorf("events = %v, want a refresh_failed event last", kinds)
	}
	hits := p.refreshHits
	if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv)); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Errorf("after failure: err = %v", err)
	}
	if p.refreshHits != hits {
		t.Errorf("a refresh was attempted again for a failed connection")
	}
	conn, _ := e.svc.Connection(ctx, srv, e.alice.ID)
	if conn.Status != userauth.StateRefreshFailed {
		t.Errorf("connection status = %q", conn.Status)
	}

	// Signing in again repairs it.
	p.mu.Lock()
	p.refreshStatus = 0
	p.mu.Unlock()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv)); err != nil {
		t.Errorf("after reconnect: %v", err)
	}
}

func TestTokens_RefreshRejectedReplacesToken(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("rejected", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	old, _ := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))

	fresh, err := e.svc.RefreshRejected(ctx, srv.ID, e.alice.ID, old, bindingOf(srv))
	if err != nil {
		t.Fatalf("RefreshRejected: %v", err)
	}
	if fresh == old || p.subjectOf(fresh) != "alice" {
		t.Errorf("token was not replaced: %q", fresh)
	}
	hits := p.refreshHits
	// A request that was rejected with the old token must not refresh again.
	again, err := e.svc.RefreshRejected(ctx, srv.ID, e.alice.ID, old, bindingOf(srv))
	if err != nil || again != fresh || p.refreshHits != hits {
		t.Errorf("second RefreshRejected = %q, %v (refreshes %d -> %d)", again, err, hits, p.refreshHits)
	}
}

func TestTokens_PerUserIsolation(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("iso", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))

	if _, err := e.svc.AccessToken(ctx, srv.ID, e.bob.ID, bindingOf(srv)); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Fatalf("bob without a token: err = %v, want ErrUserAuthRequired", err)
	}
	mustConnect(t, e.signIn(srv, e.bob, "bob"))
	a, _ := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
	b, _ := e.svc.AccessToken(ctx, srv.ID, e.bob.ID, bindingOf(srv))
	if a == b || p.subjectOf(a) != "alice" || p.subjectOf(b) != "bob" {
		t.Errorf("tokens mixed up: alice=%q (%s) bob=%q (%s)", a, p.subjectOf(a), b, p.subjectOf(b))
	}
	// Disconnecting one user leaves the other.
	if existed, err := e.svc.Disconnect(ctx, srv, e.alice.ID); err != nil || !existed {
		t.Fatalf("Disconnect = %v, %v", existed, err)
	}
	if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv)); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Errorf("alice after disconnect: %v", err)
	}
	if got, err := e.svc.AccessToken(ctx, srv.ID, e.bob.ID, bindingOf(srv)); err != nil || got != b {
		t.Errorf("bob after alice disconnected: %q, %v", got, err)
	}
}

func TestTokens_BindingChangeInvalidates(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	ctx := context.Background()

	changes := map[string]func(srv *db.MCPServer) db.UpdateMCPServerParams{
		"url": func(*db.MCPServer) db.UpdateMCPServerParams {
			u := p.url() + "/mcp2"
			return db.UpdateMCPServerParams{URL: &u}
		},
		"issuer": func(*db.MCPServer) db.UpdateMCPServerParams {
			v := "https://other.example"
			return db.UpdateMCPServerParams{OAuthIssuer: &v}
		},
		"token url": func(*db.MCPServer) db.UpdateMCPServerParams {
			v := p.url() + "/token2"
			return db.UpdateMCPServerParams{OAuthTokenURL: &v}
		},
		"client id": func(*db.MCPServer) db.UpdateMCPServerParams {
			v := "another-client"
			return db.UpdateMCPServerParams{OAuthClientID: &v}
		},
		"resource": func(*db.MCPServer) db.UpdateMCPServerParams {
			v := p.url() + "/other"
			return db.UpdateMCPServerParams{OAuthResource: &v}
		},
		"auth type": func(*db.MCPServer) db.UpdateMCPServerParams {
			v := "none"
			return db.UpdateMCPServerParams{AuthType: &v}
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, p)
			srv := e.addServer("bind", "", "")
			mustConnect(t, e.signIn(srv, e.alice, "alice"))
			if _, err := e.db.UpdateMCPServer(ctx, srv.ID, change(srv)); err != nil {
				t.Fatalf("update: %v", err)
			}
			if _, err := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID); !errors.Is(err, db.ErrNotFound) {
				t.Errorf("token survived a change of %s: %v", name, err)
			}
		})
	}

	t.Run("unrelated change keeps tokens", func(t *testing.T) {
		e := newEnv(t, p)
		srv := e.addServer("keep", "", "")
		mustConnect(t, e.signIn(srv, e.alice, "alice"))
		name := "renamed"
		if _, err := e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{Name: &name}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID); err != nil {
			t.Errorf("token lost on rename: %v", err)
		}
	})

	t.Run("a token with a stale binding is unusable", func(t *testing.T) {
		e := newEnv(t, p)
		srv := e.addServer("stale", "", "")
		mustConnect(t, e.signIn(srv, e.alice, "alice"))
		if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET binding_resource = 'https://old.example/mcp'"); err != nil {
			t.Fatal(err)
		}
		e.svc = userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{}})
		if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv)); !errors.Is(err, mcp.ErrUserAuthRequired) {
			t.Errorf("err = %v, want ErrUserAuthRequired", err)
		}
	})
}

func TestDisconnect_RevokesAndDeletes(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("revoke", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))

	existed, err := e.svc.Disconnect(ctx, srv, e.alice.ID)
	if err != nil || !existed {
		t.Fatalf("Disconnect = %v, %v", existed, err)
	}
	if len(p.revoked) != 1 || p.revoked[0].Get("token_type_hint") != "refresh_token" || !strings.HasPrefix(p.revoked[0].Get("token"), "rt-alice") {
		t.Errorf("revocation request = %v", p.revoked)
	}
	if _, err := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("row still present: %v", err)
	}
	if kinds := e.eventKinds(); kinds[len(kinds)-1] != userauth.EventDisconnect {
		t.Errorf("events = %v", kinds)
	}
	if existed, _ := e.svc.Disconnect(ctx, srv, e.alice.ID); existed {
		t.Errorf("second disconnect reported a connection")
	}

	// Revocation is best effort: a failing endpoint does not keep the tokens.
	p.route("/revoke", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	if existed, err := e.svc.Disconnect(ctx, srv, e.alice.ID); err != nil || !existed {
		t.Errorf("Disconnect with failing revocation = %v, %v", existed, err)
	}
}

func TestCascadeAndCleanup(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	ctx := context.Background()

	t.Run("deleting the server removes tokens", func(t *testing.T) {
		srv := e.addServer("gone", "", "")
		mustConnect(t, e.signIn(srv, e.alice, "alice"))
		if err := e.db.DeleteMCPServer(ctx, srv.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("token survived server deletion: %v", err)
		}
	})
	t.Run("deleting the user removes tokens", func(t *testing.T) {
		srv := e.addServer("userdel", "", "")
		mustConnect(t, e.signIn(srv, e.bob, "bob"))
		if err := e.db.DeleteUser(ctx, e.bob.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.GetMCPUserToken(ctx, srv.ID, e.bob.ID); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("token survived user deletion: %v", err)
		}
	})
	t.Run("cleanup removes old states and orphaned tokens", func(t *testing.T) {
		srv := e.addServer("cleanup", "", "")
		if _, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); err != nil {
			t.Fatal(err)
		}
		old := db.FormatTimestamp(time.Now().Add(-3 * time.Hour))
		if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_oauth_states SET expires_at = ?", old); err != nil {
			t.Fatal(err)
		}
		// An orphaned token: the server is soft-deleted behind the service's back.
		mustConnect(t, e.signIn(srv, e.alice, "alice"))
		if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_servers SET deleted_at = ? WHERE id = ?", old, srv.ID); err != nil {
			t.Fatal(err)
		}
		e.svc.Cleanup(ctx)
		var states, tokens int
		_ = e.db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_oauth_states WHERE server_id = ? AND expires_at <= ?", srv.ID, old).Scan(&states)
		_ = e.db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_user_tokens WHERE server_id = ?", srv.ID).Scan(&tokens)
		if states != 0 || tokens != 0 {
			t.Errorf("after cleanup: %d states, %d tokens remain", states, tokens)
		}
	})
}

func TestLogsNeverContainSecrets(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	p.issParam = true
	e := newEnv(t, p)
	srv := e.addServer("logs", "", "")
	ctx := context.Background()

	var secrets []string
	collect := func(vals ...string) { secrets = append(secrets, vals...) }

	// A successful sign-in, a failed exchange, a refused refresh, a revocation.
	begin, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
	if err != nil {
		t.Fatal(err)
	}
	cb := e.browser(begin.AuthorizationURL, "alice")
	collect(begin.State, cb.Get("code"))
	mustConnect(t, e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: begin.BrowserBinding}))
	access, _ := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
	collect(access)
	p.mu.Lock()
	for rt := range p.refreshes {
		secrets = append(secrets, rt)
	}
	p.exchangeFails = true
	p.mu.Unlock()
	secrets = append(secrets, "secret-provider-text", "invalid_grant")
	if c := e.signIn(srv, e.bob, "bob"); c.ErrorCode != userauth.CodeExchangeFailed {
		t.Fatalf("code = %q", c.ErrorCode)
	}
	p.mu.Lock()
	p.exchangeFails = false
	p.refreshStatus, p.refreshError = http.StatusBadRequest, "invalid_grant"
	p.mu.Unlock()
	if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", db.FormatTimestamp(time.Now().Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	e.svc = userauth.NewService(userauth.Config{
		DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{},
		Log: slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	_, _ = e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
	_, _ = e.svc.Disconnect(ctx, srv, e.alice.ID)

	logged := e.logs.String()
	if logged == "" {
		t.Fatal("no log output captured; the test would prove nothing")
	}
	if hit := containsAny(logged, secrets...); hit != "" {
		t.Errorf("log output contains secret %q:\n%s", hit, logged)
	}
	for _, token := range []string{"at-alice", "rt-alice", "code_verifier", "client_secret"} {
		if strings.Contains(logged, token) {
			t.Errorf("log output contains %q:\n%s", token, logged)
		}
	}
}

func TestErrorsNeverContainResponseContent(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.route("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<html>secret-body-marker</html>")
	})
	e := newEnv(t, p)
	_, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
	if err == nil || strings.Contains(err.Error(), "secret-body-marker") {
		t.Fatalf("err = %v", err)
	}
}

// bindingOf is the binding a transport for srv passes to the token source.
func bindingOf(srv *db.MCPServer) mcp.UserBinding {
	b := srv.OAuthUserBinding()
	return mcp.UserBinding{Issuer: b.Issuer, TokenURL: b.TokenURL, ClientID: b.ClientID, Resource: b.Resource, ServerURL: b.ServerURL}
}

func TestCallback_MixUpDefence(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("mixup", "", "")
	ctx := context.Background()
	begin := func() (*userauth.BeginResult, url.Values) {
		b, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
		if err != nil {
			t.Fatal(err)
		}
		return b, e.browser(b.AuthorizationURL, "alice")
	}
	tokenRequests := func() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.tokenForms) }

	t.Run("a wrong iss on an error response is a mismatch, not the error", func(t *testing.T) {
		b, cb := begin()
		c := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Error: "access_denied", Iss: "https://evil.example", BrowserBinding: b.BrowserBinding})
		if c.ErrorCode != userauth.CodeIssuerMismatch {
			t.Errorf("code = %q, want issuer_mismatch", c.ErrorCode)
		}
	})
	t.Run("a missing iss on an error response is a mismatch", func(t *testing.T) {
		b, cb := begin()
		c := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Error: "server_error", BrowserBinding: b.BrowserBinding})
		if c.ErrorCode != userauth.CodeIssuerMismatch {
			t.Errorf("code = %q, want issuer_mismatch", c.ErrorCode)
		}
	})
	t.Run("iss is compared exactly, without case folding", func(t *testing.T) {
		b, cb := begin()
		before := tokenRequests()
		c := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: strings.ToUpper(p.url()), BrowserBinding: b.BrowserBinding})
		if c.ErrorCode != userauth.CodeIssuerMismatch || tokenRequests() != before {
			t.Errorf("code = %q, token requests %d -> %d; the code must not be exchanged", c.ErrorCode, before, tokenRequests())
		}
	})
	t.Run("a response on an issuer-specific callback is refused when iss is promised", func(t *testing.T) {
		b, cb := begin()
		c := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), IssuerKey: userauth.IssuerKey(p.url()), BrowserBinding: b.BrowserBinding})
		if c.ErrorCode != userauth.CodeIssuerMismatch {
			t.Errorf("code = %q, want issuer_mismatch", c.ErrorCode)
		}
	})
}

func TestCallback_PinnedTransactionAndStaleStates(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("pinned", "", "")
	ctx := context.Background()
	mutations := map[string]string{
		"token endpoint": "UPDATE mcp_servers SET oauth_token_url = 'https://evil.example/token' WHERE id = ?",
		"client id":      "UPDATE mcp_servers SET oauth_client_id = 'someone-else' WHERE id = ?",
		"resource":       "UPDATE mcp_servers SET oauth_resource = 'https://evil.example/mcp' WHERE id = ?",
		"issuer":         "UPDATE mcp_servers SET oauth_issuer = 'https://evil.example' WHERE id = ?",
		"scopes":         "UPDATE mcp_servers SET oauth_scopes = 'admin' WHERE id = ?",
		"generation":     "UPDATE mcp_servers SET oauth_generation = oauth_generation + 1 WHERE id = ?",
	}
	for name, stmt := range mutations {
		t.Run(name, func(t *testing.T) {
			b, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
			if err != nil {
				t.Fatal(err)
			}
			cb := e.browser(b.AuthorizationURL, "alice")
			// Changed behind the service's back, as another instance's update would.
			if _, err := e.db.SQL().ExecContext(ctx, stmt, srv.ID); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := e.db.SQL().ExecContext(ctx,
					"UPDATE mcp_servers SET oauth_token_url = ?, oauth_client_id = ?, oauth_resource = ?, oauth_issuer = ?, oauth_scopes = ?, oauth_generation = ? WHERE id = ?",
					srv.OAuthTokenURL, srv.OAuthClientID, srv.OAuthResource, srv.OAuthIssuer, srv.OAuthScopes, srv.OAuthGeneration, srv.ID); err != nil {
					t.Fatal(err)
				}
			}()
			p.mu.Lock()
			before := len(p.tokenForms)
			p.mu.Unlock()
			c := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding})
			if c.ErrorCode != userauth.CodeServerChanged {
				t.Errorf("code = %q, want server_changed", c.ErrorCode)
			}
			p.mu.Lock()
			after := len(p.tokenForms)
			p.mu.Unlock()
			if after != before {
				t.Errorf("the code was exchanged although the server changed")
			}
		})
	}

	t.Run("begin cannot create a state from a stale snapshot", func(t *testing.T) {
		stale := *srv
		resource := p.url() + "/other"
		updated, err := e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{OAuthResource: &resource})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			orig := srv.OAuthResource
			if _, err := e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{OAuthResource: &orig}); err != nil {
				t.Fatal(err)
			}
		}()
		if updated.OAuthGeneration == stale.OAuthGeneration {
			t.Fatal("the update did not advance the generation")
		}
		if _, err := e.svc.Begin(ctx, &stale, e.alice.ID, e.org.ID, "/mcp-servers"); !errors.Is(err, userauth.ErrServerNotReady) {
			t.Errorf("err = %v, want ErrServerNotReady", err)
		}
	})
	t.Run("a state started before a binding change cannot complete after it", func(t *testing.T) {
		cur, err := e.db.GetMCPServer(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		b, cb := func() (*userauth.BeginResult, url.Values) {
			b, err := e.svc.Begin(ctx, cur, e.alice.ID, e.org.ID, "/mcp-servers")
			if err != nil {
				t.Fatal(err)
			}
			return b, e.browser(b.AuthorizationURL, "alice")
		}()
		resource := p.url() + "/changed"
		if _, err := e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{OAuthResource: &resource}); err != nil {
			t.Fatal(err)
		}
		c := e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: b.BrowserBinding})
		if c.ErrorCode == "" {
			t.Error("the sign-in completed across a binding change")
		}
		orig := srv.OAuthResource
		if _, err := e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{OAuthResource: &orig}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestFlow_WithoutIssUsesIssuerSpecificRedirect(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	p.issParam = false
	p.registration = true
	e := newEnv(t, p)
	ctx := context.Background()
	d, err := e.svc.Discover(ctx, p.url()+"/mcp")
	if err != nil {
		t.Fatal(err)
	}

	// The metadata document is one fixed client and needs iss: without it the
	// choice falls to registration, or to a manual client.
	if c, _ := e.svc.ChooseClientMode(context.Background(), d, "", ""); c.Mode != userauth.ClientModeDCR {
		t.Errorf("cimd without iss, registration offered: mode = %q, want dcr", c.Mode)
	}
	d.RegistrationEndpoint = ""
	if _, err := e.svc.ChooseClientMode(context.Background(), d, "", ""); !errors.Is(err, userauth.ErrNoClientIdentity) || !strings.Contains(err.Error(), "iss") {
		t.Errorf("cimd without iss and without registration: err = %v, want a clear error naming iss", err)
	}
	if c, _ := e.svc.ChooseClientMode(context.Background(), d, "my-client", ""); c.Mode != userauth.ClientModeManual {
		t.Errorf("manual client: mode = %q", c.Mode)
	}

	wantRedirect := publicURL + "/api/v1/mcp/oauth/callback/" + userauth.IssuerKey(p.url())
	if got := e.svc.RedirectURIFor(p.url(), false); got != wantRedirect {
		t.Fatalf("RedirectURIFor = %q, want %q", got, wantRedirect)
	}
	if got := e.svc.RedirectURIFor(p.url(), true); got != e.svc.RedirectURI() {
		t.Errorf("RedirectURIFor with iss = %q", got)
	}

	srv := e.addServer("noiss", "my-client", "")
	begin, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(begin.AuthorizationURL)
	if u.Query().Get("redirect_uri") != wantRedirect {
		t.Errorf("redirect_uri = %q, want %q", u.Query().Get("redirect_uri"), wantRedirect)
	}
	cb := e.browser(begin.AuthorizationURL, "alice")
	params := userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), BrowserBinding: begin.BrowserBinding}

	wrongKey := params
	wrongKey.IssuerKey = userauth.IssuerKey("https://other-as.example")
	if c := e.svc.Complete(ctx, wrongKey); c.ErrorCode != userauth.CodeIssuerMismatch {
		t.Errorf("another issuer's callback: code = %q, want issuer_mismatch", c.ErrorCode)
	}
	begin, _ = e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
	cb = e.browser(begin.AuthorizationURL, "alice")
	plain := userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), BrowserBinding: begin.BrowserBinding}
	if c := e.svc.Complete(ctx, plain); c.ErrorCode != userauth.CodeIssuerMismatch {
		t.Errorf("the plain callback without iss: code = %q, want issuer_mismatch", c.ErrorCode)
	}
	begin, _ = e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
	cb = e.browser(begin.AuthorizationURL, "alice")
	good := userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), IssuerKey: userauth.IssuerKey(p.url()), BrowserBinding: begin.BrowserBinding}
	mustConnect(t, e.svc.Complete(ctx, good))
	if got := p.lastTokenForm().Get("redirect_uri"); got != wantRedirect {
		t.Errorf("the code was exchanged with redirect_uri %q, want %q", got, wantRedirect)
	}

	// Dynamic registration registers the issuer-specific redirect URI.
	p.mu.Lock()
	p.registered = nil
	p.mu.Unlock()
	orgID := e.org.ID
	dcr, err := e.db.CreateMCPServer(ctx, db.CreateMCPServerParams{Name: "d", Alias: "d", URL: p.url() + "/mcp", AuthType: mcp.AuthTypeOAuthUser, OrgID: &orgID})
	if err != nil {
		t.Fatal(err)
	}
	d2, _ := e.svc.Discover(ctx, p.url()+"/mcp")
	if _, err := e.svc.RegisterClient(ctx, dcr.ID, d2); err != nil {
		t.Fatal(err)
	}
	if uris, _ := p.registered[0]["redirect_uris"].([]any); len(uris) != 1 || uris[0] != wantRedirect {
		t.Errorf("registered redirect_uris = %v, want [%s]", p.registered[0]["redirect_uris"], wantRedirect)
	}
}

func TestTokens_TwoInstancesRefreshOnce(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	p.rotate = true
	e := newEnv(t, p)
	srv := e.addServer("lease", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", db.FormatTimestamp(time.Now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.refreshDelay = 300 * time.Millisecond
	p.mu.Unlock()
	newInstance := func() *userauth.Service {
		return userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{}})
	}
	a, b := newInstance(), newInstance()

	var wg sync.WaitGroup
	got := make([]string, 2)
	errs := make([]error, 2)
	for i, svc := range []*userauth.Service{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
		}()
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || p.subjectOf(got[i]) != "alice" {
			t.Fatalf("instance %d: %q, %v", i, got[i], errs[i])
		}
	}
	if got[0] != got[1] {
		t.Errorf("the instances use different tokens: %q and %q", got[0], got[1])
	}
	if p.refreshHits != 1 {
		t.Errorf("token endpoint refresh requests = %d, want exactly 1 across both instances", p.refreshHits)
	}
	row, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if row.Status != db.MCPUserTokenConnected {
		t.Errorf("status = %q; a losing instance must not mark the grant failed", row.Status)
	}
}

func TestTokens_ExpiredLeaseOfADeadInstanceIsTakenOver(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("deadlease", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	if _, err := e.db.SQL().ExecContext(ctx,
		"UPDATE mcp_user_tokens SET expires_at = ?, refresh_lease_owner = 'dead', refresh_lease_until = ?",
		db.FormatTimestamp(time.Now().Add(-time.Minute)), db.FormatTimestamp(time.Now().Add(-time.Second))); err != nil {
		t.Fatal(err)
	}
	e.svc = userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{}})
	if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv)); err != nil {
		t.Fatalf("AccessToken: %v", err)
	}
}

func TestTokens_ReleasedOnlyForTheTransportsBinding(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("bound", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv)); err != nil {
		t.Fatal(err)
	}
	// The token is now in memory; a transport for another destination still
	// gets nothing, from memory or from the database.
	for name, mutate := range map[string]func(*mcp.UserBinding){
		"server url": func(b *mcp.UserBinding) { b.ServerURL = "https://elsewhere.example/mcp" },
		"issuer":     func(b *mcp.UserBinding) { b.Issuer = "https://elsewhere.example" },
		"token url":  func(b *mcp.UserBinding) { b.TokenURL = "https://elsewhere.example/token" },
		"client id":  func(b *mcp.UserBinding) { b.ClientID = "other" },
		"resource":   func(b *mcp.UserBinding) { b.Resource = "https://elsewhere.example/mcp" },
		"empty":      func(b *mcp.UserBinding) { *b = mcp.UserBinding{} },
	} {
		b := bindingOf(srv)
		mutate(&b)
		if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, b); !errors.Is(err, mcp.ErrUserAuthRequired) {
			t.Errorf("%s: err = %v, want ErrUserAuthRequired", name, err)
		}
		if _, err := e.svc.RefreshRejected(ctx, srv.ID, e.alice.ID, "x", b); !errors.Is(err, mcp.ErrUserAuthRequired) {
			t.Errorf("%s: RefreshRejected err = %v, want ErrUserAuthRequired", name, err)
		}
	}
}

func TestRunCleanup_PurgesPeriodically(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("periodic", "", "")
	ctx := context.Background()
	if _, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_oauth_states SET expires_at = ?", db.FormatTimestamp(time.Now().Add(-3*time.Hour))); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { e.svc.RunCleanup(runCtx, 20*time.Millisecond); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		_ = e.db.SQL().QueryRowContext(ctx, "SELECT COUNT(*) FROM mcp_oauth_states").Scan(&n)
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the periodic cleanup did not purge the expired state")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestTokens_ReconnectUnderANewBindingDuringARefreshGivesTheOldCallerNothing(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("rebind", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", db.FormatTimestamp(time.Now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	e.svc = userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{}})
	p.mu.Lock()
	p.refreshDelay = 500 * time.Millisecond
	p.mu.Unlock()

	type result struct {
		tok string
		err error
	}
	done := make(chan result, 1)
	oldBinding := bindingOf(srv)
	go func() {
		tok, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, oldBinding)
		done <- result{tok, err}
	}()
	time.Sleep(150 * time.Millisecond) // the refresh with the old binding is at the provider

	resource := p.url() + "/mcp-v2"
	if _, err := e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{OAuthResource: &resource}); err != nil {
		t.Fatal(err)
	}
	srv2, err := e.db.GetMCPServer(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	mustConnect(t, e.signIn(srv2, e.alice, "alice"))

	got := <-done
	if got.tok != "" || !errors.Is(got.err, mcp.ErrUserAuthRequired) {
		t.Fatalf("the caller of the old binding got %q, %v; want nothing and ErrUserAuthRequired", got.tok, got.err)
	}
	if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, oldBinding); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Errorf("the old binding later: err = %v", err)
	}
	if _, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv2)); err != nil {
		t.Errorf("the new binding: %v", err)
	}
}

func TestTokens_OvertakenLeaseHolderCannotWrite(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("takeover", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	before, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", db.FormatTimestamp(time.Now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	newInstance := func() *userauth.Service {
		return userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{}, RefreshLeaseTTL: 150 * time.Millisecond})
	}
	slow, fast := newInstance(), newInstance()
	p.mu.Lock()
	p.refreshDelays = []time.Duration{800 * time.Millisecond} // the first holder stalls at the provider
	p.mu.Unlock()

	slowResult := make(chan string, 1)
	go func() {
		tok, err := slow.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
		if err != nil {
			t.Errorf("slow holder: %v", err)
		}
		slowResult <- tok
	}()
	time.Sleep(350 * time.Millisecond) // its lease has expired
	fastTok, err := fast.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
	if err != nil {
		t.Fatalf("taking over: %v", err)
	}
	slowTok := <-slowResult

	if slowTok != fastTok {
		t.Errorf("the overtaken holder returned %q, want the stored token %q", slowTok, fastTok)
	}
	row, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if row.Version != before.Version+1 {
		t.Errorf("version = %d, want %d: the overtaken holder's write must lose", row.Version, before.Version+1)
	}
	if p.refreshHits != 2 {
		t.Errorf("refresh requests = %d, want 2 (both holders reached the provider)", p.refreshHits)
	}
	if row.Status != db.MCPUserTokenConnected {
		t.Errorf("status = %q", row.Status)
	}
}

func TestTokens_DisconnectAndReconnectDuringARefreshIsNeverOverwrittenOrFailed(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"refresh succeeds", "refresh is refused"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			p := newProvider(t)
			p.cimd = true
			e := newEnv(t, p)
			srv := e.addServer("recreate", "", "")
			ctx := context.Background()
			mustConnect(t, e.signIn(srv, e.alice, "alice"))
			old, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
			if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", db.FormatTimestamp(time.Now().Add(-time.Minute))); err != nil {
				t.Fatal(err)
			}
			e.svc = userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{}})
			p.mu.Lock()
			p.refreshDelay = 500 * time.Millisecond
			if mode == "refresh is refused" {
				p.refreshStatus, p.refreshError = http.StatusBadRequest, "invalid_grant"
			}
			p.mu.Unlock()

			type outcome struct {
				tok string
				err error
			}
			done := make(chan outcome, 1)
			go func() {
				tok, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
				done <- outcome{tok, err}
			}()
			time.Sleep(150 * time.Millisecond)
			if existed, err := e.svc.Disconnect(ctx, srv, e.alice.ID); err != nil || !existed {
				t.Fatalf("Disconnect = %v, %v", existed, err)
			}
			mustConnect(t, e.signIn(srv, e.alice, "alice"))
			fresh, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
			if fresh.ID == old.ID {
				t.Fatal("the reconnect after a disconnect kept the row id")
			}
			if got := <-done; got.tok != "" || !errors.Is(got.err, mcp.ErrUserAuthRequired) {
				t.Errorf("the refresh that ran across a disconnect and reconnect returned %q, %v; want nothing and ErrUserAuthRequired", got.tok, got.err)
			}

			after, err := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.ID != fresh.ID || after.Version != fresh.Version || after.AccessTokenEnc != fresh.AccessTokenEnc {
				t.Errorf("the new grant was overwritten by the old refresh: %+v", after)
			}
			if after.Status != db.MCPUserTokenConnected {
				t.Errorf("status = %q; the old refresh must not mark the new grant failed", after.Status)
			}
		})
	}
}

func TestFlow_UpdateDuringTheExchangeLeavesNoGrant(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"resource", "client secret"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			p := newProvider(t)
			p.cimd = true
			e := newEnv(t, p)
			srv := e.addServer("midflight", "my-client", "s3cret")
			ctx := context.Background()
			begin, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
			if err != nil {
				t.Fatal(err)
			}
			cb := e.browser(begin.AuthorizationURL, "alice")
			p.mu.Lock()
			p.exchangeDelay = 500 * time.Millisecond
			p.mu.Unlock()

			result := make(chan *userauth.Completion, 1)
			go func() {
				result <- e.svc.Complete(ctx, userauth.CallbackParams{State: cb.Get("state"), Code: cb.Get("code"), Iss: cb.Get("iss"), BrowserBinding: begin.BrowserBinding})
			}()
			time.Sleep(150 * time.Millisecond) // the code is being exchanged

			var update db.UpdateMCPServerParams
			if change == "resource" {
				resource := p.url() + "/other"
				update.OAuthResource = &resource
			} else {
				enc, encErr := crypto.EncryptString("rotated-secret", e.key, []byte("mcp_server:"+srv.ID))
				if encErr != nil {
					t.Fatal(encErr)
				}
				update = db.UpdateMCPServerParams{OAuthClientSecretEnc: &enc, ExpectedURL: &srv.URL, ExpectedOAuthTokenURL: &srv.OAuthTokenURL, ExpectedAuthType: &srv.AuthType}
			}
			if _, err := e.db.UpdateMCPServer(ctx, srv.ID, update); err != nil {
				t.Fatal(err)
			}
			if c := <-result; c.ErrorCode != userauth.CodeServerChanged {
				t.Errorf("code = %q, want server_changed", c.ErrorCode)
			}
			if _, err := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID); !errors.Is(err, db.ErrNotFound) {
				t.Errorf("a grant was stored although the server changed during the exchange: %v", err)
			}
		})
	}
}

func TestRegisterClient_ReregistersWhenTheRedirectURIChanges(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = false
	p.registration = true
	e := newEnv(t, p)
	ctx := context.Background()
	orgID := e.org.ID
	srv, err := e.db.CreateMCPServer(ctx, db.CreateMCPServerParams{Name: "r", Alias: "r", URL: p.url() + "/mcp", AuthType: mcp.AuthTypeOAuthUser, OrgID: &orgID})
	if err != nil {
		t.Fatal(err)
	}
	register := func(svc *userauth.Service) *userauth.RegisteredClient {
		d, err := svc.Discover(ctx, p.url()+"/mcp")
		if err != nil {
			t.Fatal(err)
		}
		reg, err := svc.RegisterClient(ctx, srv.ID, d)
		if err != nil {
			t.Fatal(err)
		}
		return reg
	}
	registrations := func() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.registered) }

	if reg := register(e.svc); !reg.Created || registrations() != 1 {
		t.Fatalf("first registration: created = %v, registrations = %d", reg.Created, registrations())
	}
	if reg := register(e.svc); reg.Created || registrations() != 1 {
		t.Errorf("same redirect URI: created = %v, registrations = %d, want a reused registration", reg.Created, registrations())
	}

	other := userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: "https://other-host.example"})
	if reg := register(other); !reg.Created || registrations() != 2 {
		t.Errorf("changed public_url: created = %v, registrations = %d, want a new registration", reg.Created, registrations())
	}
	stored, err := e.db.GetMCPOAuthClient(ctx, srv.ID, p.url())
	if err != nil || stored.RedirectURI != "https://other-host.example/api/v1/mcp/oauth/callback" {
		t.Errorf("stored redirect_uri = %q, %v", stored.RedirectURI, err)
	}

	// Toggling iss support changes the redirect URI of the issuer.
	p.mu.Lock()
	p.issParam = false
	p.mu.Unlock()
	third := register(e.svc)
	if !third.Created || registrations() != 3 {
		t.Errorf("iss no longer returned: created = %v, registrations = %d, want a new registration", third.Created, registrations())
	}
	last := p.registered[2]["redirect_uris"].([]any)
	if last[0] != e.svc.RedirectURIFor(p.url(), false) {
		t.Errorf("registered redirect URI = %v", last)
	}
	// Rolling the last registration back removes exactly it and restores the
	// one it replaced; a reused registration is never rolled back.
	if err := (&userauth.RegisteredClient{}).RollBack(ctx, e.svc); err != nil {
		t.Fatal(err)
	}
	if err := third.RollBack(ctx, e.svc); err != nil {
		t.Fatal(err)
	}
	restored, err := e.db.GetMCPOAuthClient(ctx, srv.ID, p.url())
	if err != nil || restored.RedirectURI != "https://other-host.example/api/v1/mcp/oauth/callback" {
		t.Errorf("after the roll back: %+v, %v; want the replaced registration restored", restored, err)
	}
}

func TestDiscover_ResourceMustEqualTheConfiguredURLExactly(t *testing.T) {
	t.Parallel()
	for name, resource := range map[string]func(p *provider) string{
		"trailing slash": func(p *provider) string { return p.url() + "/mcp/" },
		"host case":      func(p *provider) string { return strings.Replace(p.url(), "127.0.0.1", "127.0.0.01", 1) + "/mcp" },
		"query":          func(p *provider) string { return p.url() + "/mcp?x=1" },
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)
			p.route("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, map[string]any{"resource": resource(p), "authorization_servers": []string{p.url()}})
			})
			e := newEnv(t, p)
			if _, err := e.svc.Discover(context.Background(), p.url()+"/mcp"); !errors.Is(err, userauth.ErrDiscoveryFailed) {
				t.Fatalf("err = %v, want ErrDiscoveryFailed", err)
			}
		})
	}
	t.Run("the configured URL is what is sent as the resource", func(t *testing.T) {
		p := newProvider(t)
		e := newEnv(t, p)
		d, err := e.svc.Discover(context.Background(), p.url()+"/mcp")
		if err != nil || d.Resource != p.url()+"/mcp" {
			t.Fatalf("Discover = %+v, %v", d, err)
		}
	})
}

func TestTokens_LeaseOwnerFencesAWriteAtTheSameVersion(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("sameversion", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	before, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if _, err := e.db.SQL().ExecContext(ctx, "UPDATE mcp_user_tokens SET expires_at = ?", db.FormatTimestamp(time.Now().Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	newInstance := func() *userauth.Service {
		return userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: publicURL, Resolver: publicResolver{}, RefreshLeaseTTL: 150 * time.Millisecond})
	}
	first, second := newInstance(), newInstance()
	p.mu.Lock()
	p.refreshDelays = []time.Duration{600 * time.Millisecond, 1200 * time.Millisecond}
	p.mu.Unlock()

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_, _ = first.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
	}()
	time.Sleep(300 * time.Millisecond) // the first lease has expired
	secondDone := make(chan string, 1)
	go func() {
		tok, _ := second.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
		secondDone <- tok
	}()
	<-firstDone // the first holder's response arrived; the second is still at the provider
	mid, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if mid.Version != before.Version || mid.AccessTokenEnc != before.AccessTokenEnc {
		t.Fatalf("the overtaken holder wrote although another instance holds the lease at the same version: %+v", mid)
	}
	tok := <-secondDone
	after, _ := e.db.GetMCPUserToken(ctx, srv.ID, e.alice.ID)
	if tok == "" || after.Version != before.Version+1 {
		t.Errorf("the lease holder's write did not land: token %q, version %d", tok, after.Version)
	}
}

func TestBegin_RefusesARedirectURINoRegistrationNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("manual client", func(t *testing.T) {
		p := newProvider(t)
		p.cimd = true
		e := newEnv(t, p)
		srv := e.addServer("manual-redirect", "my-client", "")
		if rows := countClientRows(t, e); rows != 0 {
			t.Fatalf("a manual client left %d registration rows; there is nothing to register", rows)
		}
		if _, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); err != nil {
			t.Fatalf("a manual client: %v", err)
		}
		// The authorization server stops returning iss: the redirect URI a
		// sign-in sends changes, and the administrator has not registered it.
		p.mu.Lock()
		p.issParam = false
		p.mu.Unlock()
		_, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers")
		if !errors.Is(err, userauth.ErrServerNotReady) || !strings.Contains(err.Error(), "redirect URI changed") {
			t.Fatalf("err = %v, want ErrServerNotReady naming the changed redirect URI", err)
		}
		// Rediscovery records the new redirect URI for the administrator to register.
		d, err := e.svc.Discover(ctx, p.url()+"/mcp")
		if err != nil {
			t.Fatal(err)
		}
		redirect := e.svc.RedirectURIFor(d.Issuer, d.IssParameterSupported)
		srv, err = e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{OAuthRedirectURI: &redirect})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); err != nil {
			t.Errorf("after rediscovery: %v", err)
		}
		// A new public URL changes the redirect URI as well.
		moved := userauth.NewService(userauth.Config{DB: e.db, EncryptionKey: e.key, HTTPClient: p.srv.Client(), PublicURL: "https://moved.example"})
		if _, err := moved.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); !errors.Is(err, userauth.ErrServerNotReady) {
			t.Errorf("a new public url: err = %v, want ErrServerNotReady", err)
		}
	})

	t.Run("dynamically registered client", func(t *testing.T) {
		p := newProvider(t)
		p.cimd = false
		p.registration = true
		e := newEnv(t, p)
		d, err := e.svc.Discover(ctx, p.url()+"/mcp")
		if err != nil {
			t.Fatal(err)
		}
		orgID := e.org.ID
		srv, err := e.db.CreateMCPServer(ctx, db.CreateMCPServerParams{
			Name: "dcr", Alias: "dcr", URL: p.url() + "/mcp", AuthType: mcp.AuthTypeOAuthUser, OrgID: &orgID, OAuthClientMode: userauth.ClientModeDCR,
			OAuthIssuer: d.Issuer, OAuthAuthorizationEndpoint: d.AuthorizationEndpoint, OAuthTokenURL: d.TokenEndpoint, OAuthResource: d.Resource, OAuthScopes: d.Scopes,
		})
		if err != nil {
			t.Fatal(err)
		}
		reg, err := e.svc.RegisterClient(ctx, srv.ID, d)
		if err != nil {
			t.Fatal(err)
		}
		srv, err = e.db.UpdateMCPServer(ctx, srv.ID, db.UpdateMCPServerParams{OAuthClientID: &reg.ClientID, KeepOAuthClients: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); err != nil {
			t.Fatalf("a registered client: %v", err)
		}
		p.mu.Lock()
		p.issParam = false
		p.mu.Unlock()
		if _, err := e.svc.Begin(ctx, srv, e.alice.ID, e.org.ID, "/mcp-servers"); !errors.Is(err, userauth.ErrServerNotReady) {
			t.Errorf("a redirect URI the registration does not name: err = %v, want ErrServerNotReady", err)
		}
	})
}

func TestTokens_RefreshRejectedResultIsNotHandedOutAfterAReconnect(t *testing.T) {
	t.Parallel()
	p := newProvider(t)
	p.cimd = true
	e := newEnv(t, p)
	srv := e.addServer("rejected-epoch", "", "")
	ctx := context.Background()
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	old, err := e.svc.AccessToken(ctx, srv.ID, e.alice.ID, bindingOf(srv))
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.refreshDelay = 500 * time.Millisecond
	p.mu.Unlock()

	type outcome struct {
		tok string
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		tok, err := e.svc.RefreshRejected(ctx, srv.ID, e.alice.ID, old, bindingOf(srv))
		done <- outcome{tok, err}
	}()
	time.Sleep(150 * time.Millisecond)
	if _, err := e.svc.Disconnect(ctx, srv, e.alice.ID); err != nil {
		t.Fatal(err)
	}
	mustConnect(t, e.signIn(srv, e.alice, "alice"))
	if got := <-done; got.tok != "" || !errors.Is(got.err, mcp.ErrUserAuthRequired) {
		t.Errorf("RefreshRejected across a reconnect returned %q, %v; want nothing and ErrUserAuthRequired", got.tok, got.err)
	}
}

func countClientRows(t *testing.T, e *env) int {
	t.Helper()
	var n int
	if err := e.db.SQL().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM mcp_oauth_clients").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// publicResolver resolves every host to a public documentation address, so
// the client metadata document counts as publicly reachable.
type publicResolver struct{}

func (publicResolver) LookupHost(context.Context, string) ([]string, error) {
	return []string{"93.184.216.34"}, nil
}

// The connect event belongs to the organization of the server. A global server
// has none, wherever the sign-in was started from.
func TestFlow_ConnectEventCarriesTheServerOrg(t *testing.T) {
	t.Parallel()
	for _, global := range []bool{false, true} {
		t.Run(fmt.Sprintf("global=%t", global), func(t *testing.T) {
			t.Parallel()
			p := newProvider(t)
			p.cimd = true
			e := newEnv(t, p)
			srv := e.addServer("events", "", "")
			want := e.org.ID
			if global {
				want = ""
				if _, err := e.db.SQL().Exec("UPDATE mcp_servers SET org_id = NULL WHERE id = ?", srv.ID); err != nil {
					t.Fatalf("make global: %v", err)
				}
				var err error
				if srv, err = e.db.GetMCPServer(context.Background(), srv.ID); err != nil {
					t.Fatalf("reload server: %v", err)
				}
			}
			mustConnect(t, e.signIn(srv, e.alice, "alice"))

			e.mu.Lock()
			defer e.mu.Unlock()
			if len(e.events) != 1 || e.events[0].OrgID != want {
				t.Errorf("events = %+v, want one with org %q", e.events, want)
			}
		})
	}
}
