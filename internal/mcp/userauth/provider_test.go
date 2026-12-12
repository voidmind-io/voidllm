package userauth_test

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// provider is a TLS test server that plays protected resource, authorization
// server and MCP endpoint at once, and records what it was sent.
type provider struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// routes override the defaults; a handler registered for a path wins.
	routes map[string]http.HandlerFunc
	// Behaviour switches.
	issParam     bool // authorization_response_iss_parameter_supported
	cimd         bool // client_id_metadata_document_supported
	registration bool // advertise a registration endpoint
	// registrationWithdrawn stops advertising the registration endpoint while
	// the provider runs, as a provider that dropped the feature would.
	registrationWithdrawn atomic.Bool
	revocation            bool // advertise a revocation endpoint
	rotate                bool // issue a new refresh token on refresh
	expiresIn             int  // expires_in of issued access tokens
	refreshDelay          time.Duration
	// refreshDelays delays the next refresh requests one by one, in order.
	refreshDelays []time.Duration
	exchangeDelay time.Duration
	refreshStatus int // when non-zero, the status of refresh grants
	refreshError  string
	exchangeFails bool
	noS256        bool
	offline       bool // list offline_access in scopes_supported
	// Recorded state.
	codes       map[string]codeGrant // code -> grant
	tokens      map[string]string    // access token -> subject
	refreshes   map[string]string    // refresh token -> subject
	tokenForms  []url.Values
	tokenAuths  []string
	revoked     []url.Values
	registered  []map[string]any
	authorizeQs []url.Values
	counter     int
	refreshHits int
}

type codeGrant struct {
	challenge string
	subject   string
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	p := &provider{
		t:          t,
		routes:     map[string]http.HandlerFunc{},
		codes:      map[string]codeGrant{},
		tokens:     map[string]string{},
		refreshes:  map[string]string{},
		revocation: true,
		issParam:   true,
		expiresIn:  3600,
		offline:    true,
	}
	p.srv = httptest.NewTLSServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *provider) url() string { return p.srv.URL }

func (p *provider) route(path string, h http.HandlerFunc) {
	p.mu.Lock()
	p.routes[path] = h
	p.mu.Unlock()
}

func (p *provider) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	h, ok := p.routes[r.URL.Path]
	p.mu.Unlock()
	if ok {
		h(w, r)
		return
	}
	switch r.URL.Path {
	case "/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp":
		writeJSON(w, map[string]any{
			"resource":              p.url() + "/mcp",
			"authorization_servers": []string{p.url()},
			"scopes_supported":      []string{"family:read", "family:write"},
		})
	case "/.well-known/oauth-authorization-server":
		writeJSON(w, p.asMetadata(p.url()))
	case "/mcp":
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+p.url()+`/.well-known/oauth-protected-resource"`)
		w.WriteHeader(http.StatusUnauthorized)
	case "/authorize":
		p.authorize(w, r)
	case "/token":
		p.token(w, r)
	case "/revoke":
		p.revoke(w, r)
	case "/register":
		p.register(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *provider) asMetadata(issuer string) map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	methods := []string{"S256"}
	if p.noS256 {
		methods = []string{"plain"}
	}
	scopes := []string{"family:read", "family:write"}
	if p.offline {
		scopes = append(scopes, "offline_access")
	}
	m := map[string]any{
		"issuer":                                         issuer,
		"authorization_endpoint":                         p.url() + "/authorize",
		"token_endpoint":                                 p.url() + "/token",
		"scopes_supported":                               scopes,
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               methods,
		"authorization_response_iss_parameter_supported": p.issParam,
		"client_id_metadata_document_supported":          p.cimd,
	}
	if p.revocation {
		m["revocation_endpoint"] = p.url() + "/revoke"
	}
	if p.registration && !p.registrationWithdrawn.Load() {
		m["registration_endpoint"] = p.url() + "/register"
	}
	return m
}

func (p *provider) next(prefix string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.counter++
	return fmt.Sprintf("%s-%d", prefix, p.counter)
}

// authorize issues a code for the subject named in the "login_as" query value
// of the authorization URL, which tests append; default "alice".
func (p *provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	subject := q.Get("login_as")
	if subject == "" {
		subject = "alice"
	}
	code := p.next("code")
	p.mu.Lock()
	p.codes[code] = codeGrant{challenge: q.Get("code_challenge"), subject: subject}
	p.authorizeQs = append(p.authorizeQs, q)
	iss := p.issParam
	p.mu.Unlock()
	back, _ := url.Parse(q.Get("redirect_uri"))
	bq := back.Query()
	bq.Set("code", code)
	bq.Set("state", q.Get("state"))
	if iss {
		bq.Set("iss", p.url())
	}
	back.RawQuery = bq.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (p *provider) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	form := r.PostForm
	p.mu.Lock()
	p.tokenForms = append(p.tokenForms, form)
	p.tokenAuths = append(p.tokenAuths, r.Header.Get("Authorization"))
	p.mu.Unlock()
	switch form.Get("grant_type") {
	case "authorization_code":
		p.mu.Lock()
		grant, ok := p.codes[form.Get("code")]
		delete(p.codes, form.Get("code"))
		fails := p.exchangeFails
		exchangeDelay := p.exchangeDelay
		p.mu.Unlock()
		time.Sleep(exchangeDelay)
		sum := sha256.Sum256([]byte(form.Get("code_verifier")))
		if fails || !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != grant.challenge {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"error": "invalid_grant", "error_description": "secret-provider-text"})
			return
		}
		p.issue(w, grant.subject, true)
	case "refresh_token":
		p.mu.Lock()
		p.refreshHits++
		status, errCode := p.refreshStatus, p.refreshError
		delay := p.refreshDelay
		if len(p.refreshDelays) > 0 {
			delay = p.refreshDelays[0]
			p.refreshDelays = p.refreshDelays[1:]
		}
		subject, ok := p.refreshes[form.Get("refresh_token")]
		rotate := p.rotate
		if rotate && ok {
			delete(p.refreshes, form.Get("refresh_token"))
		}
		p.mu.Unlock()
		time.Sleep(delay)
		if status != 0 {
			w.WriteHeader(status)
			writeJSON(w, map[string]any{"error": errCode})
			return
		}
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			writeJSON(w, map[string]any{"error": "invalid_grant"})
			return
		}
		p.issue(w, subject, rotate)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

// issue writes a token response for subject; withRefresh adds a new refresh token.
func (p *provider) issue(w http.ResponseWriter, subject string, withRefresh bool) {
	access := p.next("at-" + subject)
	p.mu.Lock()
	p.tokens[access] = subject
	expires := p.expiresIn
	p.mu.Unlock()
	resp := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": expires, "scope": "family:read family:write offline_access"}
	if withRefresh {
		refresh := p.next("rt-" + subject)
		p.mu.Lock()
		p.refreshes[refresh] = subject
		p.mu.Unlock()
		resp["refresh_token"] = refresh
	}
	writeJSON(w, resp)
}

func (p *provider) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p.mu.Lock()
	p.revoked = append(p.revoked, r.PostForm)
	p.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func (p *provider) register(w http.ResponseWriter, r *http.Request) {
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	p.mu.Lock()
	p.registered = append(p.registered, req)
	p.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, map[string]any{"client_id": "dcr-client-1", "registration_access_token": "reg-token-secret"})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// lastTokenForm returns the most recent request to the token endpoint.
func (p *provider) lastTokenForm() url.Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.tokenForms) == 0 {
		p.t.Fatal("no token request recorded")
	}
	return p.tokenForms[len(p.tokenForms)-1]
}

// hasSubjectToken reports whether tok is an access token issued to subject.
func (p *provider) subjectOf(tok string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tokens[tok]
}

func containsAny(s string, needles ...string) string {
	for _, n := range needles {
		if n != "" && strings.Contains(s, n) {
			return n
		}
	}
	return ""
}

// bothTrusting returns a client that trusts the certificates of a and b.
func bothTrusting(t *testing.T, a, b *provider) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AddCert(a.srv.Certificate())
	pool.AddCert(b.srv.Certificate())
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
}
