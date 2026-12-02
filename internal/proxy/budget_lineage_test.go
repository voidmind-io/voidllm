package proxy_test

import (
	"net/http"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
)

// blEnv builds an env whose original key has a 20 token daily budget and a
// model whose every response uses exactly 20 tokens.
func blEnv(t *testing.T) *nhEnv {
	t.Helper()
	up := jsonUpstream(t, http.StatusOK, ceChatJSON(10, 10))
	return newNHEnv(t, nhOpts{
		budgetCounter: true,
		budgetClock:   ceClock,
		rateLimiter:   true,
		models:        []config.ModelConfig{oaiModel("gpt", "openai", up.srv.URL)},
		mutateKey:     func(k *auth.KeyInfo) { k.DailyTokenLimit = 20 },
	})
}

// blPost sends a chat request authenticated with raw.
func blPost(t *testing.T, env *nhEnv, raw string) int {
	t.Helper()
	status, _, _ := env.do(t, "/v1/chat/completions", ceChatBody("gpt", false),
		map[string]string{"Authorization": "Bearer " + raw})
	return status
}

// blSpent blocks until the budget of the lineage root has recorded 20 tokens.
func blSpent(t *testing.T, env *nhEnv, root string) {
	t.Helper()
	waitFor(t, "tokens recorded on the lineage budget", func() bool {
		snap, err := env.tc.Snapshot(t.Context(), []string{ratelimit.KeyScope(root)})
		return err == nil && snap[ratelimit.KeyScope(root)].Daily.Tokens >= 20
	})
}

// TestBudgetLineage_RotatedKeyStaysOverBudget verifies that a key rotated
// from an over-budget key, and a second rotation of that key, are rejected
// right away, while an unrelated key with the same limit is served.
func TestBudgetLineage_RotatedKeyStaysOverBudget(t *testing.T) {
	t.Parallel()
	env := blEnv(t)

	if got := blPost(t, env, env.key); got != http.StatusOK {
		t.Fatalf("first request: status %d, want 200", got)
	}
	blSpent(t, env, env.info.ID)

	lineage := func(k *auth.KeyInfo) {
		k.DailyTokenLimit = 20
		k.BudgetKeyID = env.info.ID
	}
	second, _ := env.addKey(t, "nh-second", lineage)
	third, _ := env.addKey(t, "nh-third", lineage)
	unrelated, _ := env.addKey(t, "nh-unrelated", func(k *auth.KeyInfo) { k.DailyTokenLimit = 20 })

	if got := blPost(t, env, env.key); got != http.StatusTooManyRequests {
		t.Errorf("original key: status %d, want 429", got)
	}
	if got := blPost(t, env, second); got != http.StatusTooManyRequests {
		t.Errorf("rotated key: status %d, want 429", got)
	}
	if got := blPost(t, env, third); got != http.StatusTooManyRequests {
		t.Errorf("twice rotated key: status %d, want 429", got)
	}
	if got := blPost(t, env, unrelated); got != http.StatusOK {
		t.Errorf("unrelated key: status %d, want 200", got)
	}
}

// TestBudgetLineage_GraceUsageCountsTowardSharedBudget verifies that usage of
// the new key exhausts the budget of the old key during its grace period, and
// that the event is stored under the real key ID.
func TestBudgetLineage_GraceUsageCountsTowardSharedBudget(t *testing.T) {
	t.Parallel()
	env := blEnv(t)

	rotated, _ := env.addKey(t, "nh-rotated", func(k *auth.KeyInfo) {
		k.DailyTokenLimit = 20
		k.BudgetKeyID = env.info.ID
	})
	if got := blPost(t, env, rotated); got != http.StatusOK {
		t.Fatalf("rotated key request: status %d, want 200", got)
	}
	blSpent(t, env, env.info.ID)

	if got := blPost(t, env, env.key); got != http.StatusTooManyRequests {
		t.Errorf("old key in grace period: status %d, want 429", got)
	}

	waitFor(t, "usage event stored", func() bool { return len(env.queryRows(t)) == 1 })
	if rows := env.queryRows(t); rows[0].keyID != "nh-rotated" {
		t.Errorf("usage event key_id = %q, want nh-rotated", rows[0].keyID)
	}
	snap, err := env.tc.Snapshot(t.Context(), []string{ratelimit.KeyScope("nh-rotated")})
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if got := snap[ratelimit.KeyScope("nh-rotated")].Daily.Tokens; got != 0 {
		t.Errorf("counter under the new key's own ID = %d tokens, want 0", got)
	}
}

// TestBudgetLineage_RequestRateLimitStaysPerKey verifies that the request
// rate limit is not shared across a rotation.
func TestBudgetLineage_RequestRateLimitStaysPerKey(t *testing.T) {
	t.Parallel()
	up := jsonUpstream(t, http.StatusOK, ceChatJSON(1, 1))
	env := newNHEnv(t, nhOpts{
		budgetCounter: true,
		budgetClock:   ceClock,
		rateLimiter:   true,
		models:        []config.ModelConfig{oaiModel("gpt", "openai", up.srv.URL)},
		mutateKey:     func(k *auth.KeyInfo) { k.RequestsPerMinute = 1 },
	})
	rotated, _ := env.addKey(t, "nh-rotated", func(k *auth.KeyInfo) {
		k.RequestsPerMinute = 1
		k.BudgetKeyID = env.info.ID
	})

	if got := blPost(t, env, env.key); got != http.StatusOK {
		t.Fatalf("old key first request: status %d, want 200", got)
	}
	if got := blPost(t, env, env.key); got != http.StatusTooManyRequests {
		t.Errorf("old key second request: status %d, want 429", got)
	}
	if got := blPost(t, env, rotated); got != http.StatusOK {
		t.Errorf("rotated key first request: status %d, want 200 (own request counter)", got)
	}
}
