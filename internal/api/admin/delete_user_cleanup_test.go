package admin_test

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
)

func TestDeleteUser_CleansUpMembershipsAndKeys(t *testing.T) {
	t.Parallel()

	app, database, keyCache := setupTestApp(t, "file:TestDeleteUser_Cleanup?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Cleanup Org", "cleanup-org")
	team := mustCreateTeam(t, database, org.ID, "Cleanup Team", "cleanup-team")
	keep := mustCreateUser(t, database, "cleanup-keep@example.com", "Keep")
	gone := mustCreateUser(t, database, "cleanup-gone@example.com", "Gone")
	for _, u := range []*db.User{keep, gone} {
		mustCreateMembership(t, database, org.ID, u.ID, "member")
		mustCreateTeamMembership(t, database, team.ID, u.ID, "member")
	}
	goneKey := createUserKeyInDB(t, database, org.ID, gone.ID)
	keepKey := createUserKeyInDB(t, database, org.ID, keep.ID)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := auth.LoadKeysIntoCache(context.Background(), database, keyCache, log); err != nil {
		t.Fatalf("LoadKeysIntoCache: %v", err)
	}
	// Cache-only admin keys are added after the reload, which replaces the cache.
	sysKey := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")

	if got := doGet(t, app, "/api/v1/me", goneKey); got != fiber.StatusOK {
		t.Fatalf("pre-delete /me = %d, want 200", got)
	}
	members, err := database.CountOrgMembers(context.Background(), org.ID)
	if err != nil || members != 2 {
		t.Fatalf("CountOrgMembers = %d, %v; want 2", members, err)
	}

	req := httptest.NewRequest("DELETE", "/api/v1/users/"+gone.ID, nil)
	req.Header.Set("Authorization", "Bearer "+sysKey)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != fiber.StatusNoContent {
		t.Fatalf("DELETE status = %d, want 204", resp.StatusCode)
	}

	// The delete handler reloads the key cache from the database, dropping
	// cache-only keys, so the reader key is added afterwards.
	adminKey := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, keep.ID)

	if got := doGet(t, app, "/api/v1/me", goneKey); got != fiber.StatusUnauthorized {
		t.Errorf("deleted user's key /me = %d, want 401", got)
	}
	if got := doGet(t, app, "/api/v1/me", keepKey); got != fiber.StatusOK {
		t.Errorf("other user's key /me = %d, want 200", got)
	}

	for _, url := range []string{
		"/api/v1/orgs/" + org.ID + "/members",
		teamMemberURL(org.ID, team.ID),
	} {
		got := getJSON(t, app, url, adminKey)
		raw, _ := got["data"].([]any)
		if len(raw) != 1 {
			t.Errorf("GET %s returned %d members, want 1", url, len(raw))
		}
		for _, item := range raw {
			if m, _ := item.(map[string]any); m["user_id"] == gone.ID {
				t.Errorf("GET %s still lists the deleted user", url)
			}
		}
	}

	if members, err = database.CountOrgMembers(context.Background(), org.ID); err != nil || members != 1 {
		t.Errorf("CountOrgMembers after delete = %d, %v; want 1", members, err)
	}
	teamMembers, err := database.CountTeamMembers(context.Background(), team.ID)
	if err != nil || teamMembers != 1 {
		t.Errorf("CountTeamMembers after delete = %d, %v; want 1", teamMembers, err)
	}

	stats := getJSON(t, app, "/api/v1/dashboard/stats", adminKey)
	if got, _ := stats["total_members"].(float64); got != 1 {
		t.Errorf("dashboard total_members = %v, want 1", stats["total_members"])
	}
}

func TestLogin_DeletedUserGetsNoSession(t *testing.T) {
	t.Parallel()

	const email = "login-deleted@example.com"
	app, database, _ := setupTestApp(t, "file:TestLogin_DeletedUser?mode=memory&cache=private")
	user := setupLocalUser(t, database, "login-deleted-org", email, "Deleted Login", "hunter2batteries")
	if _, _, err := database.DeleteUserAndCleanup(context.Background(), user.ID); err != nil {
		t.Fatalf("DeleteUserAndCleanup: %v", err)
	}
	if got := doLoginStatus(t, app, email, "hunter2batteries"); got != fiber.StatusUnauthorized {
		t.Errorf("login status = %d, want 401", got)
	}
	var n int
	if err := database.SQL().QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM api_keys WHERE user_id = ?", user.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("api_keys rows for deleted user = %d, %v; want 0", n, err)
	}
}
