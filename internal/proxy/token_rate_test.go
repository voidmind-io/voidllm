package proxy

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func tpmApp(t *testing.T, info auth.KeyInfo) (*ProxyHandler, *ratelimit.RateLimiter, string, func(path string) *http.Response) {
	t.Helper()
	app, h, key := limitApp(t, info)
	rl := ratelimit.NewRateLimiter()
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
			now := time.Now().UTC()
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
