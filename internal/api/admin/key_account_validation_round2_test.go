package admin_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func countKeys(t *testing.T, database *db.DB, orgID string) int {
	t.Helper()
	keys, err := database.ListAPIKeys(context.Background(), orgID, "", nil, "", 1000, true)
	if err != nil {
		t.Fatalf("list keys: %v", err)
	}
	return len(keys)
}

// Item: machine callers never rotate or create credentials for persons.
func TestMachineCaller_CannotTouchPersonCredentials(t *testing.T) {
	t.Parallel()
	w := newKAVWorld(t, "machine")
	ctx := context.Background()
	sa := mustCreateServiceAccountHTTP(t, w.database, w.org.ID, w.userA.ID, "org-sa", nil)
	machine := addTestKeyInfo(t, w.keyCache, auth.KeyInfo{
		KeyType: keygen.KeyTypeSA, Role: auth.RoleOrgAdmin, OrgID: w.org.ID, ServiceAccountID: sa.ID,
	})
	personKey := mustCreateAPIKeyDirect(t, w.database, w.org.ID, nil, &w.userA.ID, w.userA.ID, 0)
	before := countKeys(t, w.database, w.org.ID)

	status, body := w.do(t, "POST", keyItemURL(w.org.ID, personKey.ID)+"/rotate", machine, nil)
	if status != http.StatusForbidden {
		t.Errorf("machine rotate person key: status = %d, want 403; body: %s", status, body)
	}
	status, body = w.do(t, "PATCH", "/api/v1/users/"+w.userA.ID, machine, map[string]any{"password": "Machine-pass-1234"})
	if status != http.StatusForbidden {
		t.Errorf("machine set password: status = %d, want 403; body: %s", status, body)
	}
	status, body = w.do(t, "POST", "/api/v1/users", machine, map[string]any{
		"email": "made-by-machine@example.com", "display_name": "M", "password": "Machine-pass-1234", "org_id": w.org.ID, "org_role": "member",
	})
	if status != http.StatusForbidden {
		t.Errorf("machine create user: status = %d, want 403; body: %s", status, body)
	}
	if after := countKeys(t, w.database, w.org.ID); after != before {
		t.Errorf("key rows = %d, want %d", after, before)
	}
	if _, err := w.database.GetUserByEmail(ctx, "made-by-machine@example.com"); err == nil {
		t.Errorf("user was created by a machine caller")
	}

	// A human org admin may still rotate it, and a machine may rotate machine keys.
	status, body = w.do(t, "POST", keyItemURL(w.org.ID, personKey.ID)+"/rotate", w.adminKey, nil)
	if status != http.StatusOK {
		t.Errorf("org admin rotate: status = %d, want 200; body: %s", status, body)
	}
	saKey := mustCreateSAKeyDirect(t, w.database, w.org.ID, nil, sa.ID, w.userA.ID, 0)
	status, body = w.do(t, "POST", keyItemURL(w.org.ID, saKey.ID)+"/rotate", machine, nil)
	if status != http.StatusOK {
		t.Errorf("machine rotate sa key: status = %d, want 200; body: %s", status, body)
	}
}

// Item: a self-issued key may be at most as capable as the issuing key.
func TestCreateAPIKey_SelfIssuedKeyInheritsIssuerScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	newWorld := func(t *testing.T, name string) (*kavWorld, *db.APIKey, time.Time) {
		w := newKAVWorld(t, name)
		mustCreateTeamMembership(t, w.database, w.otherTeam.ID, w.userA.ID, auth.RoleMember)
		parent := mustCreateAPIKeyDirect(t, w.database, w.org.ID, &w.team.ID, &w.userA.ID, w.userA.ID, 7)
		exp := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
		expStr := db.FormatTimestamp(exp)
		if _, err := w.database.UpdateAPIKey(ctx, parent.ID, db.UpdateAPIKeyParams{ExpiresAt: &expStr}); err != nil {
			t.Fatalf("set parent expiry: %v", err)
		}
		if err := w.database.SetKeyModelAccess(ctx, parent.ID, []string{testModelName}); err != nil {
			t.Fatalf("set parent allowlist: %v", err)
		}
		return w, parent, exp
	}
	issuer := func(w *kavWorld, parent *db.APIKey) string {
		return addTestKeyInfo(t, w.keyCache, auth.KeyInfo{
			ID: parent.ID, KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: w.org.ID, TeamID: w.team.ID, UserID: w.userA.ID,
		})
	}
	later := time.Now().UTC().Add(48 * time.Hour).Format(time.RFC3339)
	sooner := time.Now().UTC().Add(time.Hour).Truncate(time.Second)

	t.Run("inherits team, limits, budget, allowlist and expiry", func(t *testing.T) {
		t.Parallel()
		w, parent, exp := newWorld(t, "self_inherit")
		status, body := w.do(t, "POST", keysURL(w.org.ID), issuer(w, parent), map[string]any{
			"name": "child", "key_type": keygen.KeyTypeUser, "expires_at": later,
		})
		if status != http.StatusCreated {
			t.Fatalf("status = %d, want 201; body: %s", status, body)
		}
		child := latestKey(t, w.database, w.org.ID, "child")
		if child.TeamID == nil || *child.TeamID != w.team.ID {
			t.Errorf("team = %v, want %s", child.TeamID, w.team.ID)
		}
		if child.RequestsPerMinute != 7 {
			t.Errorf("requests_per_minute = %d, want 7", child.RequestsPerMinute)
		}
		if child.BudgetKeyID == nil || *child.BudgetKeyID != parent.ID {
			t.Errorf("budget key = %v, want %s", child.BudgetKeyID, parent.ID)
		}
		models, err := w.database.GetKeyModelAccess(ctx, child.ID)
		if err != nil || len(models) != 1 || models[0] != testModelName {
			t.Errorf("child allowlist = %v (err %v), want [%s]", models, err, testModelName)
		}
		if child.ExpiresAt == nil {
			t.Fatalf("child has no expiry")
		}
		got, err := db.ParseStoredTimestamp(*child.ExpiresAt)
		if err != nil || got.After(exp) {
			t.Errorf("child expiry %v (err %v) is later than issuer expiry %v", got, err, exp)
		}
	})
	t.Run("inherits expiry when none requested and honours a sooner one", func(t *testing.T) {
		t.Parallel()
		w, parent, exp := newWorld(t, "self_expiry")
		status, body := w.do(t, "POST", keysURL(w.org.ID), issuer(w, parent), map[string]any{"name": "noexp", "key_type": keygen.KeyTypeUser})
		if status != http.StatusCreated {
			t.Fatalf("status = %d; body: %s", status, body)
		}
		noexp := latestKey(t, w.database, w.org.ID, "noexp")
		if noexp.ExpiresAt == nil {
			t.Fatalf("child without requested expiry has none")
		}
		if got, _ := db.ParseStoredTimestamp(*noexp.ExpiresAt); !got.Equal(exp) {
			t.Errorf("expiry = %v, want %v", got, exp)
		}
		status, body = w.do(t, "POST", keysURL(w.org.ID), issuer(w, parent), map[string]any{
			"name": "sooner", "key_type": keygen.KeyTypeUser, "expires_at": sooner.Format(time.RFC3339),
		})
		if status != http.StatusCreated {
			t.Fatalf("status = %d; body: %s", status, body)
		}
		s := latestKey(t, w.database, w.org.ID, "sooner")
		if got, _ := db.ParseStoredTimestamp(*s.ExpiresAt); !got.Equal(sooner) {
			t.Errorf("expiry = %v, want %v", got, sooner)
		}
	})
	t.Run("different team is refused", func(t *testing.T) {
		t.Parallel()
		w, parent, _ := newWorld(t, "self_team")
		before := countKeys(t, w.database, w.org.ID)
		status, body := w.do(t, "POST", keysURL(w.org.ID), issuer(w, parent), map[string]any{
			"name": "other", "key_type": keygen.KeyTypeUser, "team_id": w.otherTeam.ID,
		})
		if status != http.StatusForbidden {
			t.Errorf("status = %d, want 403; body: %s", status, body)
		}
		if after := countKeys(t, w.database, w.org.ID); after != before {
			t.Errorf("key rows = %d, want %d", after, before)
		}
	})
	t.Run("session key is not capped", func(t *testing.T) {
		t.Parallel()
		w := newKAVWorld(t, "self_session")
		status, body := w.do(t, "POST", keysURL(w.org.ID), w.memberKey, map[string]any{
			"name": "fromsession", "key_type": keygen.KeyTypeUser, "expires_at": later,
		})
		if status != http.StatusCreated {
			t.Fatalf("status = %d; body: %s", status, body)
		}
		k := latestKey(t, w.database, w.org.ID, "fromsession")
		if k.TeamID != nil || k.BudgetKeyID != nil && *k.BudgetKeyID != k.ID {
			t.Errorf("session-issued key inherited scope: team=%v budget=%v", k.TeamID, k.BudgetKeyID)
		}
	})
	t.Run("admin issuing for another user is unchanged", func(t *testing.T) {
		t.Parallel()
		w, _, _ := newWorld(t, "self_admin")
		status, body := w.do(t, "POST", keysURL(w.org.ID), w.adminKey, map[string]any{
			"name": "forother", "key_type": keygen.KeyTypeUser, "user_id": w.userA.ID,
		})
		if status != http.StatusCreated {
			t.Fatalf("status = %d; body: %s", status, body)
		}
		if k := latestKey(t, w.database, w.org.ID, "forother"); k.TeamID != nil || k.ExpiresAt != nil {
			t.Errorf("admin-issued key was constrained: team=%v expiry=%v", k.TeamID, k.ExpiresAt)
		}
	})
}

func latestKey(t *testing.T, database *db.DB, orgID, name string) *db.APIKey {
	t.Helper()
	keys, err := database.ListAPIKeys(context.Background(), orgID, "", nil, "", 1000, false)
	if err != nil {
		t.Fatalf("list keys: %v", err)
	}
	for i := len(keys) - 1; i >= 0; i-- {
		if keys[i].Name == name {
			return &keys[i]
		}
	}
	t.Fatalf("key %q not found", name)
	return nil
}

// Item: local login ignores accounts that do not use the local provider.
func TestLogin_RejectsNonLocalAccountWithStoredHash(t *testing.T) {
	t.Parallel()
	app, database, _ := setupTestApp(t, "file:TestLogin_NonLocalHash?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "O", "login-nonlocal")
	local := mustCreateUserWithPassword(t, database, "local@example.com", "Local", "Local-pass-1234")
	mustCreateOrgMembership(t, database, org.ID, local.ID, auth.RoleMember)

	hashUser := mustCreateUserWithPassword(t, database, "sso@example.com", "SSO", "Sso-pass-12345")
	if _, err := database.SQL().ExecContext(context.Background(), "UPDATE users SET auth_provider = 'oidc' WHERE id = ?", hashUser.ID); err != nil {
		t.Fatalf("set provider: %v", err)
	}
	mustCreateOrgMembership(t, database, org.ID, hashUser.ID, auth.RoleMember)

	if got := doLoginStatus(t, app, "local@example.com", "Local-pass-1234"); got != http.StatusOK {
		t.Errorf("local login status = %d, want 200", got)
	}
	if got := doLoginStatus(t, app, "sso@example.com", "Sso-pass-12345"); got != http.StatusUnauthorized {
		t.Errorf("sso login with stored hash status = %d, want 401", got)
	}
	if got := doLoginStatus(t, app, "sso@example.com", "wrong"); got != http.StatusUnauthorized {
		t.Errorf("sso login wrong password status = %d, want 401", got)
	}
}

// Item: the creator manages a service account only while still on its team.
func TestServiceAccount_CreatorMustStillBeTeamMember(t *testing.T) {
	t.Parallel()
	w := newKAVWorld(t, "sa_creator")
	ctx := context.Background()
	teamSA := mustCreateServiceAccountHTTP(t, w.database, w.org.ID, w.userA.ID, "team-sa", &w.team.ID)
	legacySA := mustCreateServiceAccountHTTP(t, w.database, w.org.ID, w.userA.ID, "legacy-sa", nil)

	status, body := w.do(t, "PATCH", saItemURL(w.org.ID, teamSA.ID), w.memberKey, map[string]any{"name": "renamed"})
	if status != http.StatusOK {
		t.Fatalf("creator on team rename: status = %d, want 200; body: %s", status, body)
	}
	for _, op := range []string{"PATCH", "DELETE"} {
		status, body = w.do(t, op, saItemURL(w.org.ID, legacySA.ID), w.memberKey, map[string]any{"name": "x"})
		if status != http.StatusNotFound {
			t.Errorf("creator %s org-scoped SA: status = %d, want 404; body: %s", op, status, body)
		}
	}
	status, body = w.do(t, "PATCH", saItemURL(w.org.ID, legacySA.ID), w.adminKey, map[string]any{"name": "admin-renamed"})
	if status != http.StatusOK {
		t.Errorf("org admin rename org-scoped SA: status = %d, want 200; body: %s", status, body)
	}

	ms, err := w.database.ListTeamMemberships(ctx, w.team.ID, "", 100)
	if err != nil {
		t.Fatalf("list memberships: %v", err)
	}
	for _, m := range ms {
		if m.UserID == w.userA.ID {
			if err := w.database.DeleteTeamMembership(ctx, m.ID); err != nil {
				t.Fatalf("delete membership: %v", err)
			}
		}
	}
	for _, op := range []string{"PATCH", "DELETE"} {
		status, body = w.do(t, op, saItemURL(w.org.ID, teamSA.ID), w.memberKey, map[string]any{"name": "again"})
		if status != http.StatusNotFound {
			t.Errorf("former member %s: status = %d, want 404; body: %s", op, status, body)
		}
	}
	if _, err := w.database.GetServiceAccount(ctx, teamSA.ID); err != nil {
		t.Errorf("service account was deleted by a former team member: %v", err)
	}
}

// Item: rotation normalizes legacy rows that carry owners of another kind.
func TestRotateAPIKey_NormalizesInconsistentOwners(t *testing.T) {
	t.Parallel()
	w := newKAVWorld(t, "rotate_norm")
	ctx := context.Background()
	sa := mustCreateServiceAccountHTTP(t, w.database, w.org.ID, w.userA.ID, "sa", &w.team.ID)
	plaintext, err := keygen.Generate(keygen.KeyTypeUser)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	legacy, err := w.database.CreateAPIKey(ctx, db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(plaintext, testHMACSecret), KeyHint: keygen.Hint(plaintext),
		KeyType: keygen.KeyTypeUser, Name: "legacy", OrgID: w.org.ID, UserID: &w.userA.ID, ServiceAccountID: &sa.ID, CreatedBy: w.userA.ID,
	})
	if err != nil {
		t.Fatalf("create legacy key: %v", err)
	}
	status, body := w.do(t, "POST", keyItemURL(w.org.ID, legacy.ID)+"/rotate", w.memberKey, nil)
	if status != http.StatusOK {
		t.Fatalf("rotate: status = %d, want 200; body: %s", status, body)
	}
	rotated := latestKey(t, w.database, w.org.ID, "legacy (rotated)")
	if rotated.ServiceAccountID != nil {
		t.Errorf("rotated key kept service_account_id %v", *rotated.ServiceAccountID)
	}
	if rotated.UserID == nil || *rotated.UserID != w.userA.ID {
		t.Errorf("rotated key user = %v, want %s", rotated.UserID, w.userA.ID)
	}
}

// Items: effective-team resolution and owner rank for allowlist changes.
func TestSetKeyAccess_OwnerRankAndEffectiveTeam(t *testing.T) {
	t.Parallel()
	w := newKAVWorld(t, "access_rank")
	ctx := context.Background()
	peer := mustCreateUser(t, w.database, "kav-peer@example.com", "Peer")
	mustCreateMembership(t, w.database, w.org.ID, peer.ID, auth.RoleOrgAdmin)
	peerKey := mustCreateAPIKeyDirect(t, w.database, w.org.ID, nil, &peer.ID, peer.ID, 0)
	memberKey := mustCreateAPIKeyDirect(t, w.database, w.org.ID, nil, &w.userA.ID, w.userA.ID, 0)

	for _, tc := range []struct {
		name, url string
		body      map[string]any
	}{
		{"model", "/model-access", map[string]any{"models": []string{testModelName}}},
		{"mcp", "/mcp-access", map[string]any{"servers": []string{}}},
	} {
		status, body := w.do(t, "PUT", keyItemURL(w.org.ID, peerKey.ID)+tc.url, w.adminKey, tc.body)
		if status != http.StatusForbidden {
			t.Errorf("%s: org admin on peer admin key: status = %d, want 403; body: %s", tc.name, status, body)
		}
		status, body = w.do(t, "PUT", keyItemURL(w.org.ID, memberKey.ID)+tc.url, w.adminKey, tc.body)
		if status != http.StatusOK {
			t.Errorf("%s: org admin on member key: status = %d, want 200; body: %s", tc.name, status, body)
		}
	}
	if models, _ := w.database.GetKeyModelAccess(ctx, peerKey.ID); len(models) != 0 {
		t.Errorf("peer key allowlist changed: %v", models)
	}
}

// Item: service-account keys of a soft-deleted team are neither created nor rotated.
func TestServiceAccountKey_RefusedForDeletedTeam(t *testing.T) {
	t.Parallel()
	w := newKAVWorld(t, "sa_team_deleted")
	ctx := context.Background()
	gone := mustCreateTeam(t, w.database, w.org.ID, "Gone", "kav-gone")
	sa := mustCreateServiceAccountHTTP(t, w.database, w.org.ID, w.userA.ID, "sa", &gone.ID)
	saKey := mustCreateSAKeyDirect(t, w.database, w.org.ID, nil, sa.ID, w.userA.ID, 0)
	if _, err := w.database.DeleteTeam(ctx, gone.ID); err != nil {
		t.Fatalf("delete team: %v", err)
	}
	before := countKeys(t, w.database, w.org.ID)

	status, body := w.do(t, "POST", keysURL(w.org.ID), w.adminKey, map[string]any{
		"name": "k", "key_type": keygen.KeyTypeSA, "service_account_id": sa.ID,
	})
	if status != http.StatusBadRequest {
		t.Errorf("create: status = %d, want 400; body: %s", status, body)
	}
	status, body = w.do(t, "POST", keyItemURL(w.org.ID, saKey.ID)+"/rotate", w.adminKey, nil)
	if status != http.StatusBadRequest {
		t.Errorf("rotate: status = %d, want 400; body: %s", status, body)
	}
	if after := countKeys(t, w.database, w.org.ID); after != before {
		t.Errorf("key rows = %d, want %d", after, before)
	}
}
