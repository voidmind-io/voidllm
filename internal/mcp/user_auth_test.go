package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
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
}

func (s *fakeTokenSource) AccessToken(_ context.Context, _, userID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, userID)
	tok, ok := s.tokens[userID]
	if !ok {
		return "", errors.Join(mcp.ErrUserAuthRequired, errors.New("not connected"))
	}
	return tok, nil
}

func (s *fakeTokenSource) RefreshRejected(_ context.Context, _, userID, rejected string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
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
	return mcp.NewHTTPTransport(endpoint, mcp.AuthTypeOAuthUser, "", "", 5*time.Second, true,
		"srv-1", nil, nil, mcp.ClientInfo{Name: "voidllm-test", Version: "test"}, "", testStreamIdleTimeout)
}

const toolCallRaw = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"t","arguments":{}}}`

func userCtx(src mcp.UserTokenSource, user string) context.Context {
	return mcp.WithUserAuth(context.Background(), mcp.UserAuth{UserID: user, Source: src})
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
