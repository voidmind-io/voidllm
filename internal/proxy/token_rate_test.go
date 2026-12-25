package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/internal/usage"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func tpmApp(t *testing.T, info auth.KeyInfo) (*ProxyHandler, *ratelimit.RateLimiter, string, func(path string) *http.Response) {
	t.Helper()
	app, h, key := limitApp(t, info)
	rl := ratelimit.NewRateLimiterWithClock(limitTestClock)
	h.TokenRate = rl
	return h, rl, key, func(path string) *http.Response { return postLimited(t, app, path, key) }
}

func TestTokenRateRejection_Shape(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			info := auth.KeyInfo{ID: "tpm-key", KeyType: keygen.KeyTypeUser, OrgID: "tpm-org", Role: auth.RoleMember, TokensPerMinute: 100}
			_, rl, _, post := tpmApp(t, info)
			rl.AddTokens(ratelimit.Scopes{KeyID: "tpm-key", OrgID: "tpm-org"}, ratelimit.ScopeKey, 100)

			resp := post(path)
			if resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429", resp.StatusCode)
			}
			if got := resp.Header.Get("x-should-retry"); got != "" {
				t.Errorf("x-should-retry = %q, want unset", got)
			}
			secs, err := strconv.Atoi(resp.Header.Get("Retry-After"))
			if err != nil || secs < 1 || secs > 60 {
				t.Errorf("Retry-After = %q, want 1..60", resp.Header.Get("Retry-After"))
			}
			now := limitTestNow
			if want := int(now.Truncate(time.Minute).Add(time.Minute).Sub(now).Seconds()); secs < want-2 || secs > want+2 {
				t.Errorf("Retry-After = %d, want about %d (time to the minute boundary)", secs, want)
			}
			var body struct {
				Error map[string]string `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.Error["code"] != "tpm_limit_exceeded" || body.Error["message"] != "token rate limit exceeded" {
				t.Errorf("error = %v", body.Error)
			}
		})
	}
}

func TestTokenRateRejection_MessagesKeepsAnthropicEnvelope(t *testing.T) {
	t.Parallel()
	info := auth.KeyInfo{ID: "tpm-key", KeyType: keygen.KeyTypeUser, OrgID: "tpm-org", Role: auth.RoleMember, TokensPerMinute: 10}
	_, rl, _, post := tpmApp(t, info)
	rl.AddTokens(ratelimit.Scopes{KeyID: "tpm-key", OrgID: "tpm-org"}, ratelimit.ScopeKey, 10)

	resp := post("/v1/messages")
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
	var body struct {
		Type  string            `json:"type"`
		Error map[string]string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Type != "error" || body.Error["type"] != "rate_limit_error" || body.Error["message"] != "token rate limit exceeded" {
		t.Errorf("body = %+v, want anthropic rate_limit_error envelope", body)
	}
}

func TestTokenRateRejection_InheritedFromTeamAndOrg(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		info  auth.KeyInfo
		scope ratelimit.ScopeMask
	}{
		{"user", auth.KeyInfo{UserTokensPerMinute: 5}, ratelimit.ScopeUser},
		{"team", auth.KeyInfo{TeamTokensPerMinute: 5}, ratelimit.ScopeTeam},
		{"org", auth.KeyInfo{OrgTokensPerMinute: 5}, ratelimit.ScopeOrg},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			info := tt.info
			info.ID, info.KeyType, info.OrgID, info.Role = "inh-key", keygen.KeyTypeUser, "inh-org", auth.RoleMember
			info.UserID, info.TeamID = "inh-user", "inh-team"
			_, rl, _, post := tpmApp(t, info)
			rl.AddTokens(ratelimit.Scopes{KeyID: "inh-key", UserID: "inh-user", TeamID: "inh-team", OrgID: "inh-org"}, tt.scope, 5)
			if resp := post("/v1/chat/completions"); resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("status = %d, want 429", resp.StatusCode)
			}
		})
	}
}

func TestTokenRate_NoLimitNoRejection(t *testing.T) {
	t.Parallel()
	info := auth.KeyInfo{ID: "free-key", KeyType: keygen.KeyTypeUser, OrgID: "free-org", Role: auth.RoleMember}
	_, rl, _, post := tpmApp(t, info)
	rl.AddTokens(ratelimit.Scopes{KeyID: "free-key", OrgID: "free-org"}, ratelimit.ScopeKey|ratelimit.ScopeOrg, 1_000_000)
	// The upstream is unreachable, so a request that passes the limit checks
	// ends in a gateway error, never 429.
	if resp := post("/v1/chat/completions"); resp.StatusCode == http.StatusTooManyRequests {
		t.Fatalf("status = 429 without a token rate limit")
	}
}

func TestUsageEventCarriesTokenRateScopes(t *testing.T) {
	t.Parallel()
	info := &auth.KeyInfo{ID: "k", OrgID: "o", UserID: "u", TeamID: "t", TokensPerMinute: 1, TeamTokensPerMinute: 1}
	got := scopeLimitsFromKeyInfo(info).TokenRateScopes(scopesFromKeyInfo(info))
	if want := ratelimit.ScopeKey | ratelimit.ScopeTeam; got != want {
		t.Errorf("mask = %b, want %b", got, want)
	}
	if got := scopeLimitsFromKeyInfo(&auth.KeyInfo{ID: "k", OrgID: "o"}).TokenRateScopes(ratelimit.Scopes{KeyID: "k", OrgID: "o"}); got != 0 {
		t.Errorf("mask without limits = %b, want 0", got)
	}
}

// tpmUpstream answers every request with a chat completion that used 100
// tokens, 20 of them read from the prompt cache.
func tpmUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c","object":"chat.completion","model":"test-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":60,"completion_tokens":40,"total_tokens":100,"prompt_tokens_details":{"cached_tokens":20}}}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// tpmHandlerBackend is a token rate implementation under test, with a request
// to check the clock-dependent state against.
type tpmHandlerBackend interface {
	ratelimit.TokenRateChecker
	ratelimit.TokenRateRecorder
}

func TestTokenRate_EndToEndThroughHandler(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 3, 10, 12, 0, 20, 0, time.UTC)
	backends := map[string]func(t *testing.T, clock func() time.Time) tpmHandlerBackend{
		"memory": func(t *testing.T, clock func() time.Time) tpmHandlerBackend {
			return ratelimit.NewRateLimiterWithClock(clock)
		},
		"redis": func(t *testing.T, clock func() time.Time) tpmHandlerBackend {
			mr := miniredis.RunT(t)
			mr.SetTime(start)
			client, err := voidredis.New("redis://"+mr.Addr(), "e2e")
			if err != nil {
				t.Fatalf("voidredis.New: %v", err)
			}
			t.Cleanup(func() { _ = client.Close() })
			return ratelimit.NewRedisCheckerWithClock(client, slog.New(slog.NewTextHandler(io.Discard, nil)), clock)
		},
	}
	for name, mk := range backends {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			upstream := tpmUpstream(t)
			d := openCostFormulaDB(t)
			ul := usage.NewLogger(d, config.UsageConfig{BufferSize: 16, FlushInterval: time.Hour},
				slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
			ul.Start()
			t.Cleanup(ul.Stop)

			var nowNanos atomic.Int64
			nowNanos.Store(start.UnixNano())
			backend := mk(t, func() time.Time { return time.Unix(0, nowNanos.Load()).UTC() })
			ul.SetTokenRateRecorder(backend)
			h := testProxyHandler(t, upstream.URL)
			h.UsageLogger = ul
			h.TokenRate = backend
			info := auth.KeyInfo{ID: "e2e-key", KeyType: keygen.KeyTypeUser, OrgID: "e2e-org", Role: auth.RoleMember, TokensPerMinute: 100}
			app, key := testAppWithAuth(t, h, info)

			// Each request counts 80 tokens (100 minus 20 cache reads). With
			// the cache reads counted the second request would be rejected.
			for i := 1; i <= 2; i++ {
				if resp := postLimited(t, app, "/v1/chat/completions", key); resp.StatusCode != http.StatusOK {
					t.Fatalf("request %d: status = %d, want 200", i, resp.StatusCode)
				}
			}
			resp := postLimited(t, app, "/v1/chat/completions", key)
			if resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("request 3: status = %d, want 429 (160 tokens counted of 100)", resp.StatusCode)
			}
			if got := resp.Header.Get("Retry-After"); got != "40" {
				t.Errorf("Retry-After = %q, want 40 (20s into the minute)", got)
			}

			// The next minute starts over.
			nowNanos.Add(int64(time.Minute))
			if resp := postLimited(t, app, "/v1/chat/completions", key); resp.StatusCode != http.StatusOK {
				t.Fatalf("next minute: status = %d, want 200", resp.StatusCode)
			}
		})
	}
}
