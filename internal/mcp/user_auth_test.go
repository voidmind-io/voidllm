package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// fakeTokenSource hands out one token per user and counts refreshes.
type fakeTokenSource struct {
	mu        sync.Mutex
	tokens    map[string]string // user -> current token
	refreshed map[string]string // user -> token a refresh yields
	asked     []string          // users AccessToken was called for
	refreshes int
	failFor   map[string]bool // users whose refresh fails
	// wantBinding, when set, is the only binding the source releases tokens for.
	wantBinding *mcp.UserBinding
	bindings    []mcp.UserBinding
}

func (s *fakeTokenSource) checkBinding(b mcp.UserBinding) error {
	s.bindings = append(s.bindings, b)
	if s.wantBinding != nil && *s.wantBinding != b {
		return errors.Join(mcp.ErrUserAuthRequired, errors.New("binding mismatch"))
	}
	return nil
}

func (s *fakeTokenSource) AccessToken(_ context.Context, _, userID string, b mcp.UserBinding) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkBinding(b); err != nil {
		return "", err
	}
	s.asked = append(s.asked, userID)
	tok, ok := s.tokens[userID]
	if !ok {
		return "", errors.Join(mcp.ErrUserAuthRequired, errors.New("not connected"))
	}
	return tok, nil
}

func (s *fakeTokenSource) RefreshRejected(_ context.Context, _, userID, rejected string, b mcp.UserBinding) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkBinding(b); err != nil {
		return "", err
	}
	s.refreshes++
	if s.failFor[userID] {
		return "", mcp.ErrUserAuthRequired
	}
	if s.tokens[userID] != rejected {
		return s.tokens[userID], nil
	}
	s.tokens[userID] = s.refreshed[userID]
	return s.tokens[userID], nil
}

// userUpstream is a modern-era MCP endpoint that accepts per-user bearer
// tokens and records which tokens reached it.
type userUpstream struct {
	srv   *httptest.Server
	mu    sync.Mutex
	valid map[string]string // token -> user
	seen  []string
	calls atomic.Int32
}

func newUserUpstream(t *testing.T, valid map[string]string) *userUpstream {
	t.Helper()
	u := &userUpstream{valid: valid}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.calls.Add(1)
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		u.mu.Lock()
		user, ok := u.valid[tok]
		u.seen = append(u.seen, tok)
		u.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://x.example/prm"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "server/discover":
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"probe-discover","result":{"supportedVersions":["2026-07-28"]}}`)
		case "tools/list":
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"tools":[{"name":"tool-of-` + user + `","description":"d","inputSchema":{"type":"object"}}]}}`))
		default:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"content":[{"type":"text","text":"hello ` + user + `"}]}}`))
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *userUpstream) seenTokens() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.seen...)
}

func newUserTransport(endpoint string) *mcp.HTTPTransport {
	return mcp.NewHTTPTransport(endpoint, mcp.AuthTypeOAuthUser, "", "", 5*time.Second, mcp.SSRFPolicy{AllowAll: true},
		"srv-1", nil, nil, mcp.ClientInfo{Name: "voidllm-test", Version: "test"}, "", testStreamIdleTimeout)
}

const toolCallRaw = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"t","arguments":{}}}`

func userCtx(src mcp.UserTokenSource, user string) context.Context {
	return mcp.WithUserAuth(context.Background(), mcp.UserAuth{UserID: user, OrgID: "org-1", Source: src})
}

func TestUserAuth_NoUserFailsClosedAndIsNeverCachedForOthers(t *testing.T) {
	t.Parallel()
	up := newUserUpstream(t, map[string]string{"tok-a": "a"})
	src := &fakeTokenSource{tokens: map[string]string{"a": "tok-a"}}
	tr := newUserTransport(up.srv.URL)
	t.Cleanup(func() { _ = tr.Close() })

	// A caller without a user (and one the source does not know) fails closed
	// and sends nothing upstream.
	if _, err := tr.Call(context.Background(), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s"); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Fatalf("no user: err = %v, want ErrUserAuthRequired", err)
	}
	if _, err := tr.Call(userCtx(src, "stranger"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s"); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Fatalf("unknown user: err = %v, want ErrUserAuthRequired", err)
	}
	if up.calls.Load() != 0 {
		t.Fatalf("%d requests reached the upstream without a credential", up.calls.Load())
	}

	// The failure was not cached as an era-probe verdict: the next, connected
	// caller succeeds immediately (the cache TTL is 5 seconds).
	res, err := tr.Call(userCtx(src, "a"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s")
	if err != nil {
		t.Fatalf("connected caller: %v", err)
	}
	if !strings.Contains(string(res.Body), "hello a") {
		t.Errorf("body = %s", res.Body)
	}
	for _, tok := range up.seenTokens() {
		if tok != "tok-a" {
			t.Errorf("unexpected token %q reached the upstream", tok)
		}
	}
}

func TestUserAuth_RejectedCredentialIsNotCachedAsProbeFailure(t *testing.T) {
	t.Parallel()
	up := newUserUpstream(t, map[string]string{"tok-good": "good"})
	src := &fakeTokenSource{
		tokens:    map[string]string{"bad": "tok-bad", "good": "tok-good"},
		refreshed: map[string]string{"bad": "tok-bad"},
	}
	tr := newUserTransport(up.srv.URL)
	t.Cleanup(func() { _ = tr.Close() })

	// The first caller's token is rejected even after a refresh; its probe 401
	// must not wedge the transport for the next user.
	if _, err := tr.Call(userCtx(src, "bad"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s"); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Fatalf("bad token: err = %v, want ErrUserAuthRequired", err)
	}
	if _, err := tr.Call(userCtx(src, "good"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s"); err != nil {
		t.Fatalf("good token right after: %v", err)
	}
}

func TestUserAuth_UpstreamRejectionRefreshesOnceAndRetries(t *testing.T) {
	t.Parallel()
	up := newUserUpstream(t, map[string]string{"tok-new": "a"})
	src := &fakeTokenSource{tokens: map[string]string{"a": "tok-old"}, refreshed: map[string]string{"a": "tok-new"}}
	tr := newUserTransport(up.srv.URL)
	t.Cleanup(func() { _ = tr.Close() })

	res, err := tr.Call(userCtx(src, "a"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s")
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !strings.Contains(string(res.Body), "hello a") {
		t.Errorf("body = %s", res.Body)
	}
	if src.refreshes != 1 {
		t.Errorf("refreshes = %d, want exactly 1", src.refreshes)
	}
	seen := up.seenTokens()
	if seen[0] != "tok-old" || seen[len(seen)-1] != "tok-new" {
		t.Errorf("tokens seen = %v, want the old one rejected and the refreshed one accepted", seen)
	}
}

func TestUserAuth_RefreshFailureAndSecondRejection(t *testing.T) {
	t.Parallel()
	up := newUserUpstream(t, map[string]string{})
	src := &fakeTokenSource{
		tokens:    map[string]string{"a": "tok-a", "b": "tok-b"},
		refreshed: map[string]string{"a": "tok-a2", "b": "tok-b2"},
		failFor:   map[string]bool{"a": true},
	}
	tr := newUserTransport(up.srv.URL)
	t.Cleanup(func() { _ = tr.Close() })

	_, err := tr.Call(userCtx(src, "a"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s")
	if !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Errorf("refresh failure: err = %v, want ErrUserAuthRequired", err)
	}
	_, err = tr.Call(userCtx(src, "b"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s")
	if !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Errorf("rejected after refresh: err = %v, want ErrUserAuthRequired", err)
	}
	if src.refreshes != 2 {
		t.Errorf("refreshes = %d, want one per caller", src.refreshes)
	}
}

func TestUserAuth_ForwardUsesCallersTokenAndRetries(t *testing.T) {
	t.Parallel()
	up := newUserUpstream(t, map[string]string{"tok-a-new": "a", "tok-b": "b"})
	src := &fakeTokenSource{
		tokens:    map[string]string{"a": "tok-a-old", "b": "tok-b"},
		refreshed: map[string]string{"a": "tok-a-new"},
	}
	tr := newUserTransport(up.srv.URL)
	t.Cleanup(func() { _ = tr.Close() })

	for user, want := range map[string]string{"a": "hello a", "b": "hello b"} {
		res, err := tr.Forward(userCtx(src, user), []byte(toolCallRaw), mcp.MapHeader{})
		if err != nil {
			t.Fatalf("Forward(%s): %v", user, err)
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.Status != http.StatusOK || !strings.Contains(string(body), want) {
			t.Errorf("Forward(%s) = %d %s, want %q", user, res.Status, body, want)
		}
	}
	if _, err := tr.Forward(context.Background(), []byte(toolCallRaw), mcp.MapHeader{}); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Errorf("Forward without a user: err = %v, want ErrUserAuthRequired", err)
	}
}

func TestUserAuth_ListToolsIsPerCallersToken(t *testing.T) {
	t.Parallel()
	up := newUserUpstream(t, map[string]string{"tok-a": "a", "tok-b": "b"})
	src := &fakeTokenSource{tokens: map[string]string{"a": "tok-a", "b": "tok-b"}}
	tr := newUserTransport(up.srv.URL)
	t.Cleanup(func() { _ = tr.Close() })

	for _, user := range []string{"a", "b"} {
		listing, err := tr.ListTools(userCtx(src, user))
		if err != nil {
			t.Fatalf("ListTools(%s): %v", user, err)
		}
		if len(listing.Tools) != 1 || listing.Tools[0].Name != "tool-of-"+user {
			t.Errorf("tools of %s = %+v", user, listing.Tools)
		}
	}
}

func TestProbeReachable(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		handler http.HandlerFunc
		wantErr bool
	}{
		"401 with bearer challenge": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://x.example/prm"`)
			w.WriteHeader(http.StatusUnauthorized)
		}, false},
		"200 without credential": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }, false},
		"401 without bearer challenge": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
			w.WriteHeader(http.StatusUnauthorized)
		}, true},
		"405": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusMethodNotAllowed) }, true},
		"500": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var gotAuth atomic.Value
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth.Store(r.Header.Get("Authorization"))
				tc.handler(w, r)
			}))
			t.Cleanup(srv.Close)
			tr := newUserTransport(srv.URL)
			t.Cleanup(func() { _ = tr.Close() })
			err := tr.ProbeReachable(context.Background())
			if (err != nil) != tc.wantErr {
				t.Errorf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got, _ := gotAuth.Load().(string); got != "" {
				t.Errorf("the probe sent a credential: %q", got)
			}
		})
	}
}

func TestUserToolCache_PerUserIsolationInvalidationAndBound(t *testing.T) {
	t.Parallel()
	var fetches atomic.Int32
	fetcher := func(_ context.Context, serverID, userID string) (*mcp.ToolListing, error) {
		fetches.Add(1)
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "tool-of-" + userID + "-" + serverID}}}, nil
	}
	c := mcp.NewUserToolCache(fetcher, time.Hour, 3)
	var notified []string
	var nmu sync.Mutex
	c.SetOnChange(func(serverID, userID string) {
		nmu.Lock()
		notified = append(notified, serverID+"/"+userID)
		nmu.Unlock()
	})
	ctx := context.Background()

	for _, user := range []string{"a", "b"} {
		tools, err := c.GetTools(ctx, "s1", user)
		if err != nil || len(tools) != 1 || tools[0].Name != "tool-of-"+user+"-s1" {
			t.Fatalf("GetTools(%s) = %+v, %v", user, tools, err)
		}
	}
	if _, err := c.GetTools(ctx, "s1", "a"); err != nil || fetches.Load() != 2 {
		t.Errorf("second read refetched: fetches = %d", fetches.Load())
	}
	if _, ok := c.Snapshot("s1", "c"); ok {
		t.Error("a user that never fetched has a snapshot")
	}
	if n := c.ToolCount("s1", "a"); n != 1 {
		t.Errorf("ToolCount = %d", n)
	}

	c.Invalidate("s1", "a")
	if _, ok := c.Snapshot("s1", "a"); ok {
		t.Error("Invalidate left the entry")
	}
	if _, ok := c.Snapshot("s1", "b"); !ok {
		t.Error("Invalidate of a removed b's entry too")
	}
	c.InvalidateServer("s1")
	if _, ok := c.Snapshot("s1", "b"); ok {
		t.Error("InvalidateServer left an entry")
	}
	nmu.Lock()
	if len(notified) < 3 {
		t.Errorf("notifications = %v, want first listings and invalidations", notified)
	}
	nmu.Unlock()

	// The cache is bounded: the oldest entry makes room.
	for _, user := range []string{"u1", "u2", "u3", "u4"} {
		if _, err := c.GetTools(ctx, "s2", user); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := c.Snapshot("s2", "u1"); ok {
		t.Error("the bound was not enforced")
	}
	if _, ok := c.Snapshot("s2", "u4"); !ok {
		t.Error("the newest entry was evicted")
	}
}

func TestNotifyScope_UserNarrowsServerScope(t *testing.T) {
	t.Parallel()
	checker := func(mcp.KeyIdentity, string, *mcp.NotifiedServerScope) bool { return true }
	scope := mcp.NotifyScope{ServerID: "s1", UserID: "u1"}
	if !scope.MatchesForTest(mcp.KeyIdentity{UserID: "u1"}, checker) {
		t.Error("the user's own subscriber was not matched")
	}
	if scope.MatchesForTest(mcp.KeyIdentity{UserID: "u2"}, checker) {
		t.Error("another user's subscriber was matched")
	}
	if !(mcp.NotifyScope{ServerID: "s1"}).MatchesForTest(mcp.KeyIdentity{UserID: "u2"}, checker) {
		t.Error("a server scope without a user no longer matches everyone with access")
	}
}

// hijackClose answers by dropping the connection without a response.
func hijackClose(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func TestUserAuth_RetryNetworkErrorDoesNotPanicAndIsClosedOnce(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"call", "forward"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if strings.Contains(string(body), "server/discover") {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"probe-discover","result":{"supportedVersions":["2026-07-28"]}}`)
					return
				}
				if hits.Add(1) == 1 {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				hijackClose(w) // the retry dies on the network
			}))
			t.Cleanup(srv.Close)
			src := &fakeTokenSource{tokens: map[string]string{"a": "old"}, refreshed: map[string]string{"a": "new"}}
			tr := mcp.NewHTTPTransport(srv.URL, mcp.AuthTypeOAuthUser, "", "", 5*time.Second, mcp.SSRFPolicy{AllowAll: true},
				"srv-1", nil, nil, mcp.ClientInfo{Name: "t", Version: "t"}, mcp.V20260728, testStreamIdleTimeout)
			t.Cleanup(func() { _ = tr.Close() })
			var err error
			if mode == "call" {
				_, err = tr.Call(userCtx(src, "a"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s")
			} else {
				var res *mcp.ForwardResult
				res, err = tr.Forward(userCtx(src, "a"), []byte(toolCallRaw), mcp.MapHeader{})
				if res != nil {
					_ = res.Body.Close()
				}
			}
			if err == nil {
				t.Fatal("a retry that failed on the network reported success")
			}
			if src.refreshes != 1 || hits.Load() != 2 {
				t.Errorf("refreshes = %d, upstream hits = %d, want 1 and 2", src.refreshes, hits.Load())
			}
		})
	}
}

func TestUserAuth_ForwardRefreshesAndRetriesOnce(t *testing.T) {
	t.Parallel()
	up := newUserUpstream(t, map[string]string{"tok-new": "a"})
	src := &fakeTokenSource{tokens: map[string]string{"a": "tok-old"}, refreshed: map[string]string{"a": "tok-new"}}
	tr := newUserTransport(up.srv.URL)
	t.Cleanup(func() { _ = tr.Close() })
	res, err := tr.Forward(userCtx(src, "a"), []byte(toolCallRaw), mcp.MapHeader{})
	if err != nil {
		t.Fatalf("Forward: %v", err)
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil || res.Status != http.StatusOK || !strings.Contains(string(body), "hello a") {
		t.Fatalf("Forward = %d %s (%v)", res.Status, body, err)
	}
	if src.refreshes != 1 {
		t.Errorf("refreshes = %d, want 1", src.refreshes)
	}
	// A refresh that keeps failing ends in the connect error, with no more than one retry.
	src2 := &fakeTokenSource{tokens: map[string]string{"b": "tok-b"}, refreshed: map[string]string{"b": "tok-b2"}}
	before := up.calls.Load()
	if _, err := tr.Forward(userCtx(src2, "b"), []byte(toolCallRaw), mcp.MapHeader{}); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Errorf("err = %v, want ErrUserAuthRequired", err)
	}
	if got := up.calls.Load() - before; got > 3 {
		t.Errorf("upstream requests for one rejected Forward = %d", got)
	}
}

// sessionUpstream is a legacy-era endpoint whose sessions belong to the token
// that initialized them: using a session with another token is a 404.
type sessionUpstream struct {
	srv  *httptest.Server
	mu   sync.Mutex
	made map[string]string // session id -> token
	next int
}

func newSessionUpstream(t *testing.T, valid map[string]string) *sessionUpstream {
	t.Helper()
	u := &sessionUpstream{made: map[string]string{}}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		user, ok := valid[tok]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "server/discover":
			w.WriteHeader(http.StatusNotFound)
		case "initialize":
			u.mu.Lock()
			u.next++
			sid := "sess-" + strings.Repeat("x", u.next)
			u.made[sid] = tok
			u.mu.Unlock()
			w.Header().Set("Mcp-Session-Id", sid)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"s","version":"1"}}}`))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		default:
			u.mu.Lock()
			owner := u.made[r.Header.Get("Mcp-Session-Id")]
			u.mu.Unlock()
			if owner != tok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if req.Method == "tools/list" {
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"tools":[{"name":"tool-of-` + user + `","inputSchema":{"type":"object"}}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) + `,"result":{"content":[{"type":"text","text":"hello ` + user + `"}]}}`))
		}
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func TestUserAuth_UpstreamSessionsAreNeverSharedAcrossUsers(t *testing.T) {
	t.Parallel()
	up := newSessionUpstream(t, map[string]string{"tok-a": "a", "tok-b": "b"})
	src := &fakeTokenSource{tokens: map[string]string{"a": "tok-a", "b": "tok-b"}}
	tr := mcp.NewHTTPTransport(up.srv.URL, mcp.AuthTypeOAuthUser, "", "", 5*time.Second, mcp.SSRFPolicy{AllowAll: true},
		"srv-1", nil, nil, mcp.ClientInfo{Name: "t", Version: "t"}, mcp.V20250326, testStreamIdleTimeout)
	t.Cleanup(func() { _ = tr.Close() })

	// ListTools runs first for A, then for B on the same transport: B must get
	// a session of its own (the upstream refuses A's session with B's token).
	for _, user := range []string{"a", "b", "a", "b"} {
		listing, err := tr.ListTools(userCtx(src, user))
		if err != nil {
			t.Fatalf("ListTools(%s): %v", user, err)
		}
		if len(listing.Tools) != 1 || listing.Tools[0].Name != "tool-of-"+user {
			t.Errorf("tools of %s = %+v", user, listing.Tools)
		}
		res, err := tr.Call(userCtx(src, user), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "caller-supplied-scope")
		if err != nil || !strings.Contains(string(res.Body), "hello "+user) {
			t.Errorf("Call(%s) = %v, %v", user, res, err)
		}
	}
	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.made) != 2 {
		t.Errorf("sessions initialized = %d, want one per user", len(up.made))
	}
	if _, err := tr.ListTools(context.Background()); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Errorf("ListTools without a user: err = %v, want ErrUserAuthRequired", err)
	}
}

func TestUserAuth_TokenIsOnlyReleasedForTheTransportsBinding(t *testing.T) {
	t.Parallel()
	up := newUserUpstream(t, map[string]string{"tok-a": "a"})
	bound := mcp.UserBinding{Issuer: "https://as.example", TokenURL: "https://as.example/token", ClientID: "c", Resource: up.srv.URL, ServerURL: up.srv.URL}
	src := &fakeTokenSource{tokens: map[string]string{"a": "tok-a"}, wantBinding: &bound}

	tr := newUserTransport(up.srv.URL)
	t.Cleanup(func() { _ = tr.Close() })
	tr.SetUserBinding(mcp.UserBinding{Issuer: "https://other.example", ServerURL: up.srv.URL})
	if _, err := tr.Call(userCtx(src, "a"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s"); !errors.Is(err, mcp.ErrUserAuthRequired) {
		t.Fatalf("mismatching binding: err = %v, want ErrUserAuthRequired", err)
	}
	if up.calls.Load() != 0 {
		t.Fatalf("a request was sent although the token's binding did not match: %d", up.calls.Load())
	}

	ok := newUserTransport(up.srv.URL)
	t.Cleanup(func() { _ = ok.Close() })
	ok.SetUserBinding(bound)
	if _, err := ok.Call(userCtx(src, "a"), &mcp.CallRequest{Raw: []byte(toolCallRaw)}, "s"); err != nil {
		t.Fatalf("matching binding: %v", err)
	}
}

func TestUserToolCache_CallersAfterAnInvalidationNeverJoinAnOlderFetch(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	var calls atomic.Int32
	fetcher := func(_ context.Context, serverID, userID string) (*mcp.ToolListing, error) {
		n := calls.Add(1)
		started <- struct{}{}
		if n == 1 {
			<-release // the first fetch is slow and carries the old state
			return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "stale"}}}, nil
		}
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "fresh"}}}, nil
	}
	c := mcp.NewUserToolCache(fetcher, time.Hour, 0)
	ctx := context.Background()

	var wg sync.WaitGroup
	var first []mcp.Tool
	wg.Add(1)
	go func() {
		defer wg.Done()
		first, _ = c.GetTools(ctx, "s1", "a")
	}()
	<-started
	c.Invalidate("s1", "a") // the upstream state changed while the fetch is in flight

	// A caller arriving after the invalidation starts a fetch of its own.
	tools, err := c.GetTools(ctx, "s1", "a")
	if err != nil || len(tools) != 1 || tools[0].Name != "fresh" {
		t.Fatalf("a caller after the invalidation got %+v, %v; want the fresh listing of its own fetch", tools, err)
	}
	close(release)
	wg.Wait()
	// The caller whose own fetch was invalidated in flight retries and gets the
	// current listing, not the stale one it was waiting for.
	if len(first) != 1 || first[0].Name != "fresh" {
		t.Errorf("the waiter of the invalidated fetch got %+v, want the fresh listing", first)
	}
	if calls.Load() != 2 {
		t.Errorf("fetches = %d, want 2: the late caller must not join the older one and the retry is served from the cache", calls.Load())
	}
	snap, ok := c.Snapshot("s1", "a")
	if !ok || len(snap) != 1 || snap[0].Name != "fresh" {
		t.Errorf("snapshot = %+v, %v; the older fetch must not overwrite the newer listing", snap, ok)
	}
}

func TestUserToolCache_SnapshotHonoursExpiry(t *testing.T) {
	t.Parallel()
	c := mcp.NewUserToolCache(func(context.Context, string, string) (*mcp.ToolListing, error) {
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "t"}}}, nil
	}, time.Hour, 0)
	if _, err := c.GetTools(context.Background(), "s", "u"); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Snapshot("s", "u"); !ok || c.ToolCount("s", "u") != 1 {
		t.Fatal("a fresh entry is not served")
	}
	mcp.AgeUserToolEntriesForTest(c, time.Hour)
	if _, ok := c.Snapshot("s", "u"); ok || c.ToolCount("s", "u") != 0 {
		t.Error("an expired entry is still served")
	}
}

func TestUserAuth_StreamingRejectionIsClosedWithoutDrainingAStalledBody(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "server/discover") {
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":"probe-discover","result":{"supportedVersions":["2026-07-28"]}}`)
			return
		}
		if hits.Add(1) == 1 {
			// 401 headers go out, then the body stalls.
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusUnauthorized)
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"hello a"}]}}`)
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	src := &fakeTokenSource{tokens: map[string]string{"a": "old"}, refreshed: map[string]string{"a": "new"}}
	tr := mcp.NewHTTPTransport(srv.URL, mcp.AuthTypeOAuthUser, "", "", 5*time.Second, mcp.SSRFPolicy{AllowAll: true},
		"srv-1", nil, nil, mcp.ClientInfo{Name: "t", Version: "t"}, mcp.V20260728, testStreamIdleTimeout)
	t.Cleanup(func() { _ = tr.Close() })

	type result struct {
		res *mcp.ForwardResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := tr.Forward(userCtx(src, "a"), []byte(toolCallRaw), mcp.MapHeader{})
		done <- result{res, err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("Forward: %v", got.err)
		}
		body, _ := io.ReadAll(got.res.Body)
		_ = got.res.Body.Close()
		if !strings.Contains(string(body), "hello a") || src.refreshes != 1 {
			t.Errorf("body = %s, refreshes = %d", body, src.refreshes)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the retry hung behind the stalled body of the rejected stream")
	}
}

func TestUserToolCache_InvalidationIsPerPair(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	started := make(chan struct{}, 8)
	var calls atomic.Int32
	fetcher := func(_ context.Context, serverID, userID string) (*mcp.ToolListing, error) {
		calls.Add(1)
		started <- struct{}{}
		if userID == "a" {
			<-release
		}
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "tool-" + userID}}}, nil
	}
	c := mcp.NewUserToolCache(fetcher, time.Hour, 0)
	ctx := context.Background()

	// Another user's invalidation does not touch a's fetch.
	done := make(chan []mcp.Tool, 1)
	go func() { tools, _ := c.GetTools(ctx, "s1", "a"); done <- tools }()
	<-started
	c.Invalidate("s1", "b")
	c.Invalidate("s2", "a") // nor does the same user on another server
	close(release)
	if tools := <-done; len(tools) != 1 || calls.Load() != 1 {
		t.Fatalf("tools = %+v after %d fetches; an invalidation of another pair must not repeat the fetch", tools, calls.Load())
	}
	if _, ok := c.Snapshot("s1", "a"); !ok {
		t.Error("the listing was not stored")
	}

	// A server wide invalidation reaches a fetch of a user that has no entry yet.
	release2 := make(chan struct{})
	c2 := mcp.NewUserToolCache(func(_ context.Context, _, userID string) (*mcp.ToolListing, error) {
		n := calls.Add(1)
		started <- struct{}{}
		if n == 2 {
			<-release2
		}
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: fmt.Sprintf("v%d", n)}}}, nil
	}, time.Hour, 0)
	calls.Store(1)
	go func() { tools, _ := c2.GetTools(ctx, "s9", "new-user"); done <- tools }()
	<-started
	c2.InvalidateServer("s9")
	close(release2)
	if tools := <-done; len(tools) != 1 || tools[0].Name != "v3" {
		t.Errorf("tools = %+v, want the listing of the repeated fetch (v3)", tools)
	}
}

func TestUserToolCache_GivesUpWhenInvalidatedAgainAndAgain(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var c *mcp.UserToolCache
	c = mcp.NewUserToolCache(func(_ context.Context, serverID, userID string) (*mcp.ToolListing, error) {
		calls.Add(1)
		c.Invalidate(serverID, userID) // the pair is invalidated while every fetch runs
		return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "never-current"}}}, nil
	}, time.Hour, 0)
	_, err := c.GetTools(context.Background(), "s1", "a")
	if !errors.Is(err, mcp.ErrToolListingInvalidated) {
		t.Fatalf("err = %v, want ErrToolListingInvalidated", err)
	}
	if calls.Load() != 3 {
		t.Errorf("fetches = %d, want exactly 3 attempts", calls.Load())
	}
	if _, ok := c.Snapshot("s1", "a"); ok {
		t.Error("a listing that was never current was stored")
	}
}
