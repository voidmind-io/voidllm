package proxy_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// TestBudgetLineage_EndToEndThroughRotateEndpoint rotates a real key through
// the admin endpoint and sends the following requests through the proxy with
// the cache entries the admin handler wrote, so the hand-off of BudgetKeyID
// through the cache is covered. It then lowers and raises the new key's limit
// through the admin PATCH endpoint and checks the old key follows.
func TestBudgetLineage_EndToEndThroughRotateEndpoint(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	up := jsonUpstream(t, http.StatusOK, ceChatJSON(10, 10))
	env := newNHEnv(t, nhOpts{
		budgetCounter: true,
		models:        []config.ModelConfig{oaiModel("gpt", "openai", up.srv.URL)},
	})

	org, err := env.d.CreateOrg(ctx, db.CreateOrgParams{Name: "O", Slug: "lineage-e2e"})
	if err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	user, err := env.d.CreateUser(ctx, db.CreateUserParams{Email: "e2e@example.com", DisplayName: "U"})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	team, err := env.d.CreateTeam(ctx, db.CreateTeamParams{OrgID: org.ID, Name: "T", Slug: "lineage-e2e-team"})
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}

	oldRaw, err := keygen.Generate(keygen.KeyTypeTeam)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	oldKey, err := env.d.CreateAPIKey(ctx, db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(oldRaw, nhHMACSecret), KeyHint: keygen.Hint(oldRaw), KeyType: keygen.KeyTypeTeam,
		Name: "team key", OrgID: org.ID, TeamID: &team.ID, CreatedBy: user.ID, DailyTokenLimit: 20,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	rec, err := env.d.LoadActiveKey(ctx, oldKey.ID)
	if err != nil {
		t.Fatalf("LoadActiveKey: %v", err)
	}
	ki, _ := auth.KeyInfoFromRecord(*rec)
	env.keys.Set(rec.KeyHash, ki)

	// The admin and its key are stored: a key update reloads the key cache from
	// the database.
	sysAdmin, err := env.d.CreateUser(ctx, db.CreateUserParams{Email: "e2e-admin@example.com", DisplayName: "A", IsSystemAdmin: true})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	adminRaw, err := keygen.Generate(keygen.KeyTypeUser)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	adminKey, err := env.d.CreateAPIKey(ctx, db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(adminRaw, nhHMACSecret), KeyHint: keygen.Hint(adminRaw), KeyType: keygen.KeyTypeUser,
		Name: "admin key", OrgID: org.ID, UserID: &sysAdmin.ID, CreatedBy: sysAdmin.ID,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	adminRec, err := env.d.LoadActiveKey(ctx, adminKey.ID)
	if err != nil {
		t.Fatalf("LoadActiveKey: %v", err)
	}
	adminInfo, _ := auth.KeyInfoFromRecord(*adminRec)
	env.keys.Set(adminRec.KeyHash, adminInfo)
	adminApp := fiber.New()
	handler := &admin.Handler{
		DB: env.d, HMACSecret: nhHMACSecret, KeyCache: env.keys,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	admin.RegisterRoutes(adminApp, handler, env.keys, nhHMACSecret, nil)
	adminCall := func(method, path, body string) (int, []byte) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+adminRaw)
		req.Header.Set("Content-Type", "application/json")
		resp, callErr := adminApp.Test(req, fiber.TestConfig{Timeout: 5_000_000_000})
		if callErr != nil {
			t.Fatalf("admin %s %s: %v", method, path, callErr)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}

	if got := blPost(t, env, oldRaw); got != http.StatusOK {
		t.Fatalf("request before rotation: status %d, want 200", got)
	}
	blSpent(t, env, oldKey.ID)

	status, body := adminCall(http.MethodPost, "/api/v1/orgs/"+org.ID+"/keys/"+oldKey.ID+"/rotate", "")
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("rotate: status %d body %s", status, body)
	}
	var rotated struct {
		NewKey struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		} `json:"new_key"`
	}
	if err := json.Unmarshal(body, &rotated); err != nil || rotated.NewKey.Key == "" {
		t.Fatalf("rotate response: %v: %s", err, body)
	}
	newRaw := rotated.NewKey.Key

	if got := blPost(t, env, newRaw); got != http.StatusTooManyRequests {
		t.Errorf("rotated key: status %d, want 429 (budget carried over)", got)
	}
	if got := blPost(t, env, oldRaw); got != http.StatusTooManyRequests {
		t.Errorf("old key in grace period: status %d, want 429", got)
	}
	snap, err := env.tc.Snapshot(ctx, []string{ratelimit.KeyScope(rotated.NewKey.ID)})
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if got := snap[ratelimit.KeyScope(rotated.NewKey.ID)].Daily.Tokens; got != 0 {
		t.Errorf("counter under the new key's own ID = %d tokens, want 0", got)
	}

	// Raising the limit on the new key applies to the old key as well.
	status, body = adminCall(http.MethodPatch, "/api/v1/orgs/"+org.ID+"/keys/"+rotated.NewKey.ID, `{"daily_token_limit":1000}`)
	if status != http.StatusOK {
		t.Fatalf("patch: status %d body %s", status, body)
	}
	if got := blPost(t, env, oldRaw); got != http.StatusOK {
		t.Errorf("old key after raising the lineage limit: status %d, want 200", got)
	}
	// Lowering it again limits both keys by the new value.
	status, body = adminCall(http.MethodPatch, "/api/v1/orgs/"+org.ID+"/keys/"+rotated.NewKey.ID, `{"daily_token_limit":30}`)
	if status != http.StatusOK {
		t.Fatalf("patch: status %d body %s", status, body)
	}
	waitFor(t, "second request counted", func() bool {
		s, snapErr := env.tc.Snapshot(ctx, []string{ratelimit.KeyScope(oldKey.ID)})
		return snapErr == nil && s[ratelimit.KeyScope(oldKey.ID)].Daily.Tokens >= 40
	})
	if got := blPost(t, env, oldRaw); got != http.StatusTooManyRequests {
		t.Errorf("old key after lowering the lineage limit: status %d, want 429", got)
	}
	if got := blPost(t, env, newRaw); got != http.StatusTooManyRequests {
		t.Errorf("new key after lowering the lineage limit: status %d, want 429", got)
	}
}
