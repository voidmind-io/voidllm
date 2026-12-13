package admin_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// kavWorld is a fixture with one org, two teams and callers of every role.
type kavWorld struct {
	*keyScopeWorld
	otherTeam *db.Team
	userA     *db.User
	adminKey  string
	memberKey string
	tAdminKey string
	outsider  string
	keyCache  *cache.Cache[string, auth.KeyInfo]
}

func newKAVWorld(t *testing.T, name string) *kavWorld {
	t.Helper()
	app, database, keyCache := setupTestAppWithRegistry(t, "file:KAV_"+name+"?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "O", "kav-org-"+name)
	team := mustCreateTeam(t, database, org.ID, "T", "kav-team-"+name)
	other := mustCreateTeam(t, database, org.ID, "T2", "kav-team2-"+name)
	admin := mustCreateUser(t, database, "kav-admin-"+name+"@example.com", "Admin")
	member := mustCreateUser(t, database, "kav-member-"+name+"@example.com", "Member")
	tadmin := mustCreateUser(t, database, "kav-tadmin-"+name+"@example.com", "TeamAdmin")
	outsider := mustCreateUser(t, database, "kav-out-"+name+"@example.com", "Outsider")
	mustCreateMembership(t, database, org.ID, admin.ID, auth.RoleOrgAdmin)
	mustCreateMembership(t, database, org.ID, member.ID, auth.RoleMember)
	mustCreateMembership(t, database, org.ID, tadmin.ID, auth.RoleTeamAdmin)
	mustCreateMembership(t, database, org.ID, outsider.ID, auth.RoleMember)
	mustCreateTeamMembership(t, database, team.ID, member.ID, auth.RoleMember)
	mustCreateTeamMembership(t, database, team.ID, tadmin.ID, auth.RoleTeamAdmin)

	userKey := func(role, userID string) string {
		return addTestKeyInfo(t, keyCache, auth.KeyInfo{KeyType: keygen.KeyTypeSession, Role: role, OrgID: org.ID, UserID: userID})
	}
	return &kavWorld{
		keyScopeWorld: &keyScopeWorld{app: app, database: database, org: org, team: team},
		otherTeam:     other,
		userA:         member,
		adminKey:      userKey(auth.RoleOrgAdmin, admin.ID),
		memberKey:     userKey(auth.RoleMember, member.ID),
		tAdminKey:     userKey(auth.RoleTeamAdmin, tadmin.ID),
		outsider:      userKey(auth.RoleMember, outsider.ID),
		keyCache:      keyCache,
	}
}

func TestCreateServiceAccount_TeamScopeMatrix(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		caller func(w *kavWorld) string
		team   func(w *kavWorld) *string
		want   int
	}{
		{"member own team", func(w *kavWorld) string { return w.memberKey }, func(w *kavWorld) *string { return &w.team.ID }, http.StatusCreated},
		{"member foreign team", func(w *kavWorld) string { return w.memberKey }, func(w *kavWorld) *string { return &w.otherTeam.ID }, http.StatusForbidden},
		{"member no team", func(w *kavWorld) string { return w.memberKey }, func(w *kavWorld) *string { return nil }, http.StatusForbidden},
		{"non-member of any team", func(w *kavWorld) string { return w.outsider }, func(w *kavWorld) *string { return &w.team.ID }, http.StatusForbidden},
		{"team admin own team", func(w *kavWorld) string { return w.tAdminKey }, func(w *kavWorld) *string { return &w.team.ID }, http.StatusCreated},
		{"team admin foreign team", func(w *kavWorld) string { return w.tAdminKey }, func(w *kavWorld) *string { return &w.otherTeam.ID }, http.StatusForbidden},
		{"team admin no team", func(w *kavWorld) string { return w.tAdminKey }, func(w *kavWorld) *string { return nil }, http.StatusForbidden},
		{"org admin any team", func(w *kavWorld) string { return w.adminKey }, func(w *kavWorld) *string { return &w.otherTeam.ID }, http.StatusCreated},
		{"org admin org scoped", func(w *kavWorld) string { return w.adminKey }, func(w *kavWorld) *string { return nil }, http.StatusCreated},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newKAVWorld(t, "sa_"+strings.ReplaceAll(tc.name, " ", "_"))
			body := map[string]any{"name": "bot"}
			if team := tc.team(w); team != nil {
				body["team_id"] = *team
			}
			status, resp := w.do(t, "POST", saURL(w.org.ID), tc.caller(w), body)
			if status != tc.want {
				t.Errorf("status = %d, want %d; body: %s", status, tc.want, resp)
			}
		})
	}
}

func TestCreateAPIKey_RejectsMismatchedOwnerFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		caller func(w *kavWorld) string
		body   func(w *kavWorld, saID string) map[string]any
		want   int
	}{
		{"admin user_key with sa id", func(w *kavWorld) string { return w.adminKey }, func(w *kavWorld, sa string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeUser, "user_id": w.userA.ID, "service_account_id": sa}
		}, http.StatusBadRequest},
		{"member user_key with sa id", func(w *kavWorld) string { return w.memberKey }, func(w *kavWorld, sa string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeUser, "service_account_id": sa}
		}, http.StatusBadRequest},
		{"member user_key plain", func(w *kavWorld) string { return w.memberKey }, func(w *kavWorld, _ string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeUser}
		}, http.StatusCreated},
		{"admin team_key with sa id", func(w *kavWorld) string { return w.adminKey }, func(w *kavWorld, sa string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeTeam, "team_id": w.team.ID, "service_account_id": sa}
		}, http.StatusBadRequest},
		{"admin team_key with user id", func(w *kavWorld) string { return w.adminKey }, func(w *kavWorld, _ string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeTeam, "team_id": w.team.ID, "user_id": w.userA.ID}
		}, http.StatusBadRequest},
		{"admin sa_key with user id", func(w *kavWorld) string { return w.adminKey }, func(w *kavWorld, sa string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeSA, "service_account_id": sa, "user_id": w.userA.ID}
		}, http.StatusBadRequest},
		{"admin sa_key with team id", func(w *kavWorld) string { return w.adminKey }, func(w *kavWorld, sa string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeSA, "service_account_id": sa, "team_id": w.team.ID}
		}, http.StatusBadRequest},
		{"admin sa_key plain", func(w *kavWorld) string { return w.adminKey }, func(w *kavWorld, sa string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeSA, "service_account_id": sa}
		}, http.StatusCreated},
		{"member sa_key", func(w *kavWorld) string { return w.memberKey }, func(w *kavWorld, sa string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeSA, "service_account_id": sa}
		}, http.StatusForbidden},
		{"team admin team_key", func(w *kavWorld) string { return w.tAdminKey }, func(w *kavWorld, _ string) map[string]any {
			return map[string]any{"name": "k", "key_type": keygen.KeyTypeTeam, "team_id": w.team.ID}
		}, http.StatusForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newKAVWorld(t, "ck_"+strings.ReplaceAll(tc.name, " ", "_"))
			sa := mustCreateServiceAccountHTTP(t, w.database, w.org.ID, w.userA.ID, "sa", &w.team.ID)
			status, resp := w.do(t, "POST", keysURL(w.org.ID), tc.caller(w), tc.body(w, sa.ID))
			if status != tc.want {
				t.Errorf("status = %d, want %d; body: %s", status, tc.want, resp)
			}
		})
	}
}

func TestSAKeys_NotReachableByMembers(t *testing.T) {
	t.Parallel()
	w := newKAVWorld(t, "sa_keys_hidden")
	sa := mustCreateServiceAccountHTTP(t, w.database, w.org.ID, w.userA.ID, "sa", &w.team.ID)
	plaintext, err := keygen.Generate(keygen.KeyTypeSA)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	saKey, err := w.database.CreateAPIKey(context.Background(), db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(plaintext, testHMACSecret), KeyHint: keygen.Hint(plaintext),
		KeyType: keygen.KeyTypeSA, Name: "sa-key", OrgID: w.org.ID, ServiceAccountID: &sa.ID, CreatedBy: w.userA.ID,
	})
	if err != nil {
		t.Fatalf("create sa key: %v", err)
	}

	for _, caller := range []struct{ name, key string }{{"member", w.memberKey}, {"team admin", w.tAdminKey}, {"outsider", w.outsider}} {
		t.Run(caller.name, func(t *testing.T) {
			for _, op := range []struct{ method, url string }{
				{"GET", keyItemURL(w.org.ID, saKey.ID)},
				{"PATCH", keyItemURL(w.org.ID, saKey.ID)},
				{"POST", keyItemURL(w.org.ID, saKey.ID) + "/rotate"},
				{"DELETE", keyItemURL(w.org.ID, saKey.ID)},
			} {
				status, body := w.do(t, op.method, op.url, caller.key, map[string]any{"name": "x"})
				if status != http.StatusNotFound {
					t.Errorf("%s %s status = %d, want 404; body: %s", op.method, op.url, status, body)
				}
			}
			status, body := w.do(t, "GET", keysURL(w.org.ID), caller.key, nil)
			if status != http.StatusOK {
				t.Fatalf("list status = %d; body: %s", status, body)
			}
			if strings.Contains(body, saKey.ID) {
				t.Errorf("list leaks service account key: %s", body)
			}
		})
	}
}

func TestSetKeyModelAccess_ServiceAccountKeyHonoursTeamAllowlist(t *testing.T) {
	t.Parallel()
	w := newKAVWorld(t, "sa_models")
	ctx := context.Background()
	if err := w.database.SetTeamModelAccess(ctx, w.team.ID, []string{testModelName}); err != nil {
		t.Fatalf("SetTeamModelAccess: %v", err)
	}
	sa := mustCreateServiceAccountHTTP(t, w.database, w.org.ID, w.userA.ID, "sa", &w.team.ID)
	plaintext, err := keygen.Generate(keygen.KeyTypeSA)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	saKey, err := w.database.CreateAPIKey(ctx, db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(plaintext, testHMACSecret), KeyHint: keygen.Hint(plaintext),
		KeyType: keygen.KeyTypeSA, Name: "sa-key", OrgID: w.org.ID, ServiceAccountID: &sa.ID, CreatedBy: w.userA.ID,
	})
	if err != nil {
		t.Fatalf("create sa key: %v", err)
	}
	url := keyItemURL(w.org.ID, saKey.ID) + "/model-access"

	status, body := w.do(t, "PUT", url, w.adminKey, map[string]any{"models": []string{testConflictModelName}})
	if status != http.StatusBadRequest {
		t.Errorf("model outside team allowlist: status = %d, want 400; body: %s", status, body)
	}
	status, body = w.do(t, "PUT", url, w.adminKey, map[string]any{"models": []string{testModelName}})
	if status != http.StatusOK {
		t.Errorf("model inside team allowlist: status = %d, want 200; body: %s", status, body)
	}
}
