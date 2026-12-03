package admin_test

import (
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func TestTokensPerMinute_OrgTeamMembershipRoundTrip(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:TestTPMRoundTrip?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Tpm Org", "tpm-org")
	adminKey := mustCreateSystemAdminCallerKey(t, database, keyCache, org.ID)

	do := func(method, path string, body map[string]any) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, path, bodyJSON(t, body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+adminKey)
		resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 300 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s %s status = %d: %s", method, path, resp.StatusCode, b)
		}
		var out map[string]any
		decodeBody(t, resp.Body, &out)
		return out
	}

	created := do("POST", "/api/v1/orgs", map[string]any{"name": "N", "slug": "tpm-org-2", "tokens_per_minute": 5_000_000_000})
	if got := created["tokens_per_minute"]; got != float64(5_000_000_000) {
		t.Errorf("created org tokens_per_minute = %v", got)
	}
	updated := do("PATCH", "/api/v1/orgs/"+org.ID, map[string]any{"tokens_per_minute": 1200})
	if got := updated["tokens_per_minute"]; got != float64(1200) {
		t.Errorf("updated org tokens_per_minute = %v", got)
	}
	untouched := do("PATCH", "/api/v1/orgs/"+org.ID, map[string]any{"name": "Renamed"})
	if got := untouched["tokens_per_minute"]; got != float64(1200) {
		t.Errorf("tokens_per_minute after unrelated PATCH = %v, want 1200", got)
	}

	team := do("POST", "/api/v1/orgs/"+org.ID+"/teams", map[string]any{"name": "T", "slug": "tpm-team", "tokens_per_minute": 300})
	if got := team["tokens_per_minute"]; got != float64(300) {
		t.Errorf("created team tokens_per_minute = %v", got)
	}
	teamID, _ := team["id"].(string)
	team = do("PATCH", "/api/v1/orgs/"+org.ID+"/teams/"+teamID, map[string]any{"tokens_per_minute": 0})
	if got := team["tokens_per_minute"]; got != float64(0) {
		t.Errorf("team tokens_per_minute after reset = %v", got)
	}
}

func TestTokensPerMinute_KeyAuthorization(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:TestTPMKeyAuth?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "O", "tpm-keyauth")
	user := mustCreateUser(t, database, "tpm-keyauth@example.com", "U")
	team := mustCreateTeam(t, database, org.ID, "T", "tpm-keyauth-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	// Loading the admin key rebuilds the key cache, so it comes first.
	adminKey := mustCreateSystemAdminCallerKey(t, database, keyCache, org.ID)
	memberKey := addTestKeyWithUser(t, keyCache, auth.RoleMember, org.ID, user.ID)
	target := mustCreateAPIKeyDirect(t, database, org.ID, &team.ID, &user.ID, user.ID, 0)

	send := func(method, path, key string, body map[string]any) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, bodyJSON(t, body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer resp.Body.Close()
		var out map[string]any
		decodeBody(t, resp.Body, &out)
		return resp.StatusCode, out
	}

	create := map[string]any{"name": "K", "key_type": keygen.KeyTypeUser, "team_id": team.ID, "tokens_per_minute": 100}
	if status, _ := send("POST", keysURL(org.ID), memberKey, create); status != fiber.StatusForbidden {
		t.Errorf("member create with tokens_per_minute: status = %d, want 403", status)
	}
	create["user_id"] = user.ID
	status, out := send("POST", keysURL(org.ID), adminKey, create)
	if status != fiber.StatusCreated {
		t.Fatalf("admin create status = %d, want 201", status)
	}
	if got := out["tokens_per_minute"]; got != float64(100) {
		t.Errorf("created key tokens_per_minute = %v, want 100", got)
	}
	if status, _ := send("POST", keysURL(org.ID), adminKey, map[string]any{"name": "K", "key_type": keygen.KeyTypeUser, "tokens_per_minute": -1}); status != fiber.StatusBadRequest {
		t.Errorf("negative create status = %d, want 400", status)
	}

	patchURL := keysURL(org.ID) + "/" + target.ID
	if status, _ := send("PATCH", patchURL, memberKey, map[string]any{"tokens_per_minute": 50}); status != fiber.StatusForbidden {
		t.Errorf("member PATCH tokens_per_minute status = %d, want 403", status)
	}
	if status, _ := send("PATCH", patchURL, memberKey, map[string]any{"tokens_per_minute": 0}); status != fiber.StatusOK {
		t.Errorf("member PATCH with unchanged tokens_per_minute status = %d, want 200", status)
	}
	status, out = send("PATCH", patchURL, adminKey, map[string]any{"tokens_per_minute": 50})
	if status != fiber.StatusOK || out["tokens_per_minute"] != float64(50) {
		t.Errorf("admin PATCH status = %d, tokens_per_minute = %v, want 200 and 50", status, out["tokens_per_minute"])
	}
}

func TestTokensPerMinute_TeamAdminCannotChangeTeamLimit(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:TestTPMTeamGate?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "O", "tpm-teamgate")
	user := mustCreateUser(t, database, "tpm-teamgate@example.com", "U")
	team := mustCreateTeam(t, database, org.ID, "T", "tpm-teamgate-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	teamAdminKey := addTestKeyWithTeam(t, keyCache, auth.RoleTeamAdmin, org.ID, team.ID, user.ID)

	req := httptest.NewRequest("PATCH", "/api/v1/orgs/"+org.ID+"/teams/"+team.ID, bodyJSON(t, map[string]any{"tokens_per_minute": 10}))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+teamAdminKey)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != fiber.StatusForbidden {
		t.Errorf("team admin PATCH tokens_per_minute status = %d, want 403", resp.StatusCode)
	}
}

func TestTokensPerMinute_RejectsAboveMaximum(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:TestTPMMax?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "O", "tpm-max")
	team := mustCreateTeam(t, database, org.ID, "T", "tpm-max-team")
	adminKey := mustCreateSystemAdminCallerKey(t, database, keyCache, org.ID)

	cases := []struct {
		name, method, path string
		body               map[string]any
	}{
		{"create org", "POST", "/api/v1/orgs", map[string]any{"name": "N", "slug": "tpm-max-2"}},
		{"update org", "PATCH", "/api/v1/orgs/" + org.ID, map[string]any{}},
		{"create team", "POST", "/api/v1/orgs/" + org.ID + "/teams", map[string]any{"name": "T2", "slug": "tpm-max-t2"}},
		{"update team", "PATCH", "/api/v1/orgs/" + org.ID + "/teams/" + team.ID, map[string]any{}},
		{"create key", "POST", keysURL(org.ID), map[string]any{"name": "K", "key_type": keygen.KeyTypeTeam, "team_id": team.ID}},
	}
	for _, tc := range cases {
		for _, v := range []int64{1_000_000_000_001, 9_000_000_000_000_000_000} {
			body := map[string]any{"tokens_per_minute": v}
			for k, x := range tc.body {
				body[k] = x
			}
			req := httptest.NewRequest(tc.method, tc.path, bodyJSON(t, body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+adminKey)
			resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
			if err != nil {
				t.Fatalf("app.Test: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != fiber.StatusBadRequest {
				t.Errorf("%s with %d: status = %d, want 400", tc.name, v, resp.StatusCode)
			}
		}
	}

	// The maximum itself is accepted.
	req := httptest.NewRequest("PATCH", "/api/v1/orgs/"+org.ID, bodyJSON(t, map[string]any{"tokens_per_minute": 1_000_000_000_000}))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+adminKey)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("maximum value: status = %d, want 200", resp.StatusCode)
	}
}
