package mcp_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

// TestOAuthTokenManager_TokenRequestRedirect_NotFollowed verifies that a
// redirect answer to a token request is treated as a failure and the redirect
// target receives nothing.
func TestOAuthTokenManager_TokenRequestRedirect_NotFollowed(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	t.Cleanup(target.Close)

	for _, code := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect, http.StatusFound} {
		issuer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target.URL, code)
		}))
		t.Cleanup(issuer.Close)

		mgr := mcp.NewOAuthTokenManager(issuer.Client())
		if _, err := mgr.GetToken(context.Background(), "redirect-token", oauthTestConfig(issuer.URL)); err == nil {
			t.Fatalf("status %d: GetToken() error = nil, want failure", code)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("redirect target received %d requests, want 0", n)
	}
}

// TestOAuthTokenManager_DiscoveryRedirect_NotFollowed verifies the same for
// the discovery request.
func TestOAuthTokenManager_DiscoveryRedirect_NotFollowed(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(target.Close)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(server.Close)

	mgr := mcp.NewOAuthTokenManager(server.Client())
	cfg := mcp.OAuthConfig{ServerURL: server.URL, ClientID: "c", ClientSecret: "s"}
	if _, err := mgr.GetToken(context.Background(), "redirect-discovery", cfg); err == nil {
		t.Fatal("GetToken() error = nil, want failure")
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("redirect target received %d requests, want 0", n)
	}
}

// TestOAuthTokenManager_DiscoveredEndpointOtherOrigin_Rejected verifies that a
// discovered token endpoint on a different origin than the server (here: a
// different port on the same host) is refused and never receives a request.
func TestOAuthTokenManager_DiscoveredEndpointOtherOrigin_Rejected(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(other.Close)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"token_endpoint":"`+other.URL+`/token"}`)
	}))
	t.Cleanup(server.Close)

	mgr := mcp.NewOAuthTokenManager(other.Client())
	cfg := mcp.OAuthConfig{ServerURL: server.URL, ClientID: "c", ClientSecret: "s"}
	_, err := mgr.GetToken(context.Background(), "otherorigin", cfg)
	if err == nil || !strings.Contains(err.Error(), "not on the server origin") {
		t.Fatalf("GetToken() error = %v, want an origin rejection", err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("other origin received %d requests, want 0", n)
	}
}

// TestOAuthTokenManager_DiscoveryOverPlainHTTP_Refused verifies discovery is
// not attempted for a server URL that is not https.
func TestOAuthTokenManager_DiscoveryOverPlainHTTP_Refused(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(server.Close)

	mgr := mcp.NewOAuthTokenManager(server.Client())
	cfg := mcp.OAuthConfig{ServerURL: server.URL, ClientID: "c", ClientSecret: "s"}
	if _, err := mgr.GetToken(context.Background(), "plain-discovery", cfg); err == nil {
		t.Fatal("GetToken() error = nil, want refusal")
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("server received %d requests, want 0", n)
	}
}

// TestOAuthTokenManager_ConfigChangeDuringGrant_NeverSharesToken starts a
// grant for one configuration, changes the configuration while it is in
// flight, and verifies the new configuration gets its own token, and that
// after Evict the late result of the old grant is not cached.
func TestOAuthTokenManager_ConfigChangeDuringGrant_NeverSharesToken(t *testing.T) {
	t.Parallel()

	var oldGrants atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		secret := r.PostForm.Get("client_secret")
		if secret == "old-secret" {
			if oldGrants.Add(1) == 1 {
				started <- struct{}{}
				<-release
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"token-for-`+secret+`","expires_in":3600}`)
	}))
	t.Cleanup(srv.Close)

	mgr := mcp.NewOAuthTokenManager(srv.Client())
	oldCfg := oauthTestConfig(srv.URL)
	oldCfg.ClientSecret = "old-secret"
	newCfg := oldCfg
	newCfg.ClientSecret = "new-secret"

	var wg sync.WaitGroup
	var oldTok string
	wg.Add(1)
	go func() {
		defer wg.Done()
		oldTok, _ = mgr.GetToken(context.Background(), "srv", oldCfg)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("old grant did not start")
	}

	mgr.Evict("srv")
	got, err := mgr.GetToken(context.Background(), "srv", newCfg)
	if err != nil {
		t.Fatalf("GetToken(new): %v", err)
	}
	if got != "token-for-new-secret" {
		t.Errorf("new configuration received %q, want its own token", got)
	}

	close(release)
	wg.Wait()
	if oldTok != "token-for-old-secret" {
		t.Errorf("old grant returned %q", oldTok)
	}

	// The late old grant must not have been cached: the old configuration
	// asks again and performs a fresh grant. The new configuration keeps its
	// own cached token.
	again, err := mgr.GetToken(context.Background(), "srv", newCfg)
	if err != nil || again != "token-for-new-secret" {
		t.Errorf("GetToken(new) again = %q, %v", again, err)
	}
	if _, err := mgr.GetToken(context.Background(), "srv", oldCfg); err != nil {
		t.Fatalf("GetToken(old) again: %v", err)
	}
	if n := oldGrants.Load(); n != 2 {
		t.Errorf("old configuration grants = %d, want 2 (late result not cached)", n)
	}
}

// TestOAuthTokenManager_CachedTokenNotServedForChangedConfig verifies a cached
// token is bound to the configuration it was granted for.
func TestOAuthTokenManager_CachedTokenNotServedForChangedConfig(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"token-for-`+r.PostForm.Get("client_id")+`","expires_in":3600}`)
	}))
	t.Cleanup(srv.Close)

	mgr := mcp.NewOAuthTokenManager(srv.Client())
	a := oauthTestConfig(srv.URL)
	a.ClientID = "client-a"
	b := a
	b.ClientID = "client-b"

	if tok, _ := mgr.GetToken(context.Background(), "srv", a); tok != "token-for-client-a" {
		t.Fatalf("first token = %q", tok)
	}
	if tok, _ := mgr.GetToken(context.Background(), "srv", b); tok != "token-for-client-b" {
		t.Errorf("changed configuration received %q, want its own token", tok)
	}
}

// TestOAuthTokenManager_PlainHTTPTokenURL_Refused verifies an explicit token
// URL that is not HTTPS is refused before any request is sent.
func TestOAuthTokenManager_PlainHTTPTokenURL_Refused(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	t.Cleanup(srv.Close)

	mgr := mcp.NewOAuthTokenManager(srv.Client())
	if _, err := mgr.GetToken(context.Background(), "plain", oauthTestConfig(srv.URL)); err == nil {
		t.Fatal("GetToken() error = nil, want a refusal for a non-https token url")
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("token endpoint received %d requests, want 0", n)
	}
}

// TestOAuthTokenManager_EvictedCallerNeverSharesLaterGrant verifies a caller
// registered before an Evict does not share its grant with a caller that
// arrives after it, even with an identical configuration.
func TestOAuthTokenManager_EvictedCallerNeverSharesLaterGrant(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			started <- struct{}{}
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"grant-`+string(rune('0'+n))+`","expires_in":3600}`)
	}))
	t.Cleanup(srv.Close)

	mgr := mcp.NewOAuthTokenManager(srv.Client())
	cfg := oauthTestConfig(srv.URL)

	done := make(chan string, 1)
	go func() {
		tok, _ := mgr.GetToken(context.Background(), "srv", cfg)
		done <- tok
	}()
	<-started
	mgr.Evict("srv")
	got, err := mgr.GetToken(context.Background(), "srv", cfg)
	if err != nil || got != "grant-2" {
		t.Fatalf("caller after Evict = %q, %v, want its own grant-2", got, err)
	}
	close(release)
	if old := <-done; old != "grant-1" {
		t.Errorf("caller before Evict = %q, want grant-1", old)
	}
}
