package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// mustCreateUserCallerKey creates a DB-backed user key for a user who already
// belongs to orgID, loads it into the key cache and returns its plaintext. It
// survives the cache reloads the membership routes trigger.
func mustCreateUserCallerKey(t *testing.T, database *db.DB, keyCache *cache.Cache[string, auth.KeyInfo], orgID, userID string) string {
	t.Helper()
	plaintext, err := keygen.Generate(keygen.KeyTypeUser)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	if _, err := database.CreateAPIKey(context.Background(), db.CreateAPIKeyParams{
		KeyHash: keygen.Hash(plaintext, testHMACSecret), KeyHint: keygen.Hint(plaintext),
		KeyType: keygen.KeyTypeUser, Name: "caller", OrgID: orgID, UserID: &userID, CreatedBy: userID,
	}); err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	if err := auth.LoadKeysIntoCache(context.Background(), database, keyCache, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("LoadKeysIntoCache: %v", err)
	}
	return plaintext
}

// teamRoleWorld is one org with two teams and the callers the team membership
// management tests need.
type teamRoleWorld struct {
	app      *fiber.App
	database *db.DB
	keyCache *cache.Cache[string, auth.KeyInfo]
	org      *db.Org
	teamX    *db.Team
	teamY    *db.Team
	// adminX is the only team admin of teamX.
	adminX    *db.User
	adminXKey string
	// orgAdminKey is an org admin of the org.
	orgAdminKey string
	// target is an org member who is not in any team yet.
	target *db.User
	// stranger belongs to no org.
	stranger *db.User
}

func newTeamRoleWorld(t *testing.T, name string) *teamRoleWorld {
	t.Helper()
	app, database, keyCache := setupReloaderApp(t, "file:TeamRole_"+name+"?mode=memory&cache=private", true)

	org := mustCreateOrg(t, database, "O", "tr-org-"+name)
	w := &teamRoleWorld{
		app: app, database: database, keyCache: keyCache, org: org,
		teamX: mustCreateTeam(t, database, org.ID, "X", "tr-x-"+name),
		teamY: mustCreateTeam(t, database, org.ID, "Y", "tr-y-"+name),
	}
	w.adminX = mustCreateUser(t, database, "tr-admin-"+name+"@example.com", "Admin X")
	mustCreateMembership(t, database, org.ID, w.adminX.ID, auth.RoleMember)
	mustCreateTeamMembership(t, database, w.teamX.ID, w.adminX.ID, auth.RoleTeamAdmin)
	w.adminXKey = mustCreateUserCallerKey(t, database, keyCache, org.ID, w.adminX.ID)

	boss := mustCreateUser(t, database, "tr-boss-"+name+"@example.com", "Boss")
	w.orgAdminKey = mustCreateOrgAdminCallerKey(t, database, keyCache, org.ID, boss.ID)

	w.target = mustCreateUser(t, database, "tr-target-"+name+"@example.com", "Target")
	mustCreateMembership(t, database, org.ID, w.target.ID, auth.RoleMember)
	w.stranger = mustCreateUser(t, database, "tr-stranger-"+name+"@example.com", "Stranger")
	return w
}

func (w *teamRoleWorld) do(t *testing.T, method, url, key string, body any) (int, []byte) {
	t.Helper()
	return doJSONBody(t, w.app, method, url, key, body)
}

// membershipID returns the ID of a user's membership in a team.
func (w *teamRoleWorld) membershipID(t *testing.T, teamID, userID string) string {
	t.Helper()
	ms, err := w.database.ListTeamMemberships(context.Background(), teamID, "", 100)
	if err != nil {
		t.Fatalf("ListTeamMemberships: %v", err)
	}
	for _, m := range ms {
		if m.UserID == userID {
			return m.ID
		}
	}
	t.Fatalf("user %s has no membership in team %s", userID, teamID)
	return ""
}

func rawErrorCode(t *testing.T, raw []byte) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode error body %q: %v", raw, err)
	}
	return body.Error.Code
}

func TestTeamMembership_TeamAdminManagesOwnTeam(t *testing.T) {
	t.Parallel()
	w := newTeamRoleWorld(t, "manage")
	base := teamMemberURL(w.org.ID, w.teamX.ID)

	status, raw := w.do(t, "POST", base, w.adminXKey, map[string]any{"user_id": w.target.ID, "role": "member"})
	if status != http.StatusCreated {
		t.Fatalf("team admin adds an org member: status = %d, want 201; body %s", status, raw)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("decode: %v", err)
	}

	status, raw = w.do(t, "POST", base, w.adminXKey, map[string]any{"user_id": w.stranger.ID, "role": "member"})
	if status != http.StatusBadRequest {
		t.Errorf("adding a user outside the org: status = %d, want 400; body %s", status, raw)
	}
	if ok, err := w.database.IsTeamMember(context.Background(), w.stranger.ID, w.teamX.ID); err != nil || ok {
		t.Errorf("user outside the org was added to the team: member=%v err=%v", ok, err)
	}

	status, raw = w.do(t, "PATCH", teamMemberItemURL(w.org.ID, w.teamX.ID, created.ID), w.adminXKey, map[string]any{"role": "team_admin"})
	if status != http.StatusOK {
		t.Fatalf("team admin promotes a member: status = %d, want 200; body %s", status, raw)
	}
	if role, err := w.database.GetTeamMemberRole(context.Background(), w.target.ID, w.teamX.ID); err != nil || role != auth.RoleTeamAdmin {
		t.Errorf("role after promotion = %q, %v, want team_admin", role, err)
	}

	status, raw = w.do(t, "PATCH", teamMemberItemURL(w.org.ID, w.teamX.ID, created.ID), w.adminXKey, map[string]any{"role": "org_admin"})
	if status != http.StatusBadRequest {
		t.Errorf("assigning a role outside {team_admin, member}: status = %d, want 400; body %s", status, raw)
	}

	status, raw = w.do(t, "POST", teamMemberURL(w.org.ID, w.teamY.ID), w.adminXKey, map[string]any{"user_id": w.target.ID, "role": "member"})
	if status != http.StatusNotFound {
		t.Errorf("adding a member to a team the caller does not administer: status = %d, want 404; body %s", status, raw)
	}

	status, raw = w.do(t, "DELETE", teamMemberItemURL(w.org.ID, w.teamX.ID, created.ID), w.adminXKey, nil)
	if status != http.StatusNoContent {
		t.Errorf("team admin removes a member: status = %d, want 204; body %s", status, raw)
	}
}

func TestTeamMembership_LastTeamAdminProtection(t *testing.T) {
	t.Parallel()
	w := newTeamRoleWorld(t, "lastadmin")
	own := w.membershipID(t, w.teamX.ID, w.adminX.ID)
	item := teamMemberItemURL(w.org.ID, w.teamX.ID, own)

	status, raw := w.do(t, "PATCH", item, w.adminXKey, map[string]any{"role": "member"})
	if status != http.StatusConflict || rawErrorCode(t, raw) != "last_team_admin" {
		t.Errorf("last admin demotes itself: status = %d, body %s, want 409 last_team_admin", status, raw)
	}
	status, raw = w.do(t, "DELETE", item, w.adminXKey, nil)
	if status != http.StatusConflict || rawErrorCode(t, raw) != "last_team_admin" {
		t.Errorf("last admin removes itself: status = %d, body %s, want 409 last_team_admin", status, raw)
	}
	if role, err := w.database.GetTeamMemberRole(context.Background(), w.adminX.ID, w.teamX.ID); err != nil || role != auth.RoleTeamAdmin {
		t.Fatalf("the last admin changed anyway: role %q, err %v", role, err)
	}

	// Re-sending the current role is not a demotion.
	if status, raw = w.do(t, "PATCH", item, w.adminXKey, map[string]any{"role": "team_admin"}); status != http.StatusOK {
		t.Errorf("last admin keeps its role: status = %d, want 200; body %s", status, raw)
	}

	// With a second admin the first may step down.
	second := mustCreateTeamMembership(t, w.database, w.teamX.ID, w.target.ID, auth.RoleTeamAdmin)
	if status, raw = w.do(t, "PATCH", item, w.adminXKey, map[string]any{"role": "member"}); status != http.StatusOK {
		t.Errorf("admin demotes itself with a second admin present: status = %d, want 200; body %s", status, raw)
	}
	// Now the second one is the last admin; the demoted first admin may not act.
	secondKey := mustCreateUserCallerKey(t, w.database, w.keyCache, w.org.ID, w.target.ID)
	status, raw = w.do(t, "DELETE", teamMemberItemURL(w.org.ID, w.teamX.ID, second.ID), secondKey, nil)
	if status != http.StatusConflict {
		t.Errorf("the new last admin removes itself: status = %d, want 409; body %s", status, raw)
	}

	// An org admin may always make the change.
	status, raw = w.do(t, "PATCH", teamMemberItemURL(w.org.ID, w.teamX.ID, second.ID), w.orgAdminKey, map[string]any{"role": "member"})
	if status != http.StatusOK {
		t.Errorf("org admin demotes the last team admin: status = %d, want 200; body %s", status, raw)
	}
}

func TestTeamMembership_ChangesRefreshKeyCaches(t *testing.T) {
	t.Parallel()
	w := newTeamRoleWorld(t, "cache")
	ctx := context.Background()

	cached := func(hash string) bool {
		_, ok := w.keyCache.Get(hash)
		return ok
	}
	// Keys written straight to the database are not in the cache until the
	// handler reloads it.
	hashCreate := mustCreateStoredKey(t, w.database, db.CreateAPIKeyParams{
		KeyType: keygen.KeyTypeUser, Name: "after-create", OrgID: w.org.ID, UserID: &w.target.ID, CreatedBy: w.target.ID,
	})
	if cached(hashCreate) {
		t.Fatal("a key written to the database is already cached")
	}

	status, raw := w.do(t, "POST", teamMemberURL(w.org.ID, w.teamX.ID), w.adminXKey, map[string]any{"user_id": w.target.ID, "role": "member"})
	if status != http.StatusCreated {
		t.Fatalf("create membership: status = %d; body %s", status, raw)
	}
	if !cached(hashCreate) {
		t.Error("creating a team membership did not reload the key cache")
	}

	hashUpdate := mustCreateStoredKey(t, w.database, db.CreateAPIKeyParams{
		KeyType: keygen.KeyTypeUser, Name: "after-update", OrgID: w.org.ID, UserID: &w.target.ID, CreatedBy: w.target.ID,
	})
	if cached(hashUpdate) {
		t.Fatal("a key written to the database is already cached")
	}
	id := w.membershipID(t, w.teamX.ID, w.target.ID)
	if status, raw = w.do(t, "PATCH", teamMemberItemURL(w.org.ID, w.teamX.ID, id), w.adminXKey, map[string]any{"role": "team_admin"}); status != http.StatusOK {
		t.Fatalf("update membership: status = %d; body %s", status, raw)
	}
	if !cached(hashUpdate) {
		t.Error("updating a team membership did not reload the key cache")
	}
	if _, err := w.database.GetTeamMemberRole(ctx, w.target.ID, w.teamX.ID); err != nil {
		t.Fatalf("GetTeamMemberRole: %v", err)
	}
}

// TestMe_ListsTeamRoles checks the teams of GET /me: the roles per team of the
// caller's org, and no teams of other orgs.
func TestMe_ListsTeamRoles(t *testing.T) {
	t.Parallel()
	w := newTeamRoleWorld(t, "me")
	mustCreateTeamMembership(t, w.database, w.teamY.ID, w.adminX.ID, auth.RoleMember)
	otherOrg := mustCreateOrg(t, w.database, "Other", "tr-other-me")
	foreign := mustCreateTeam(t, w.database, otherOrg.ID, "F", "tr-foreign-me")
	mustCreateTeamMembership(t, w.database, foreign.ID, w.adminX.ID, auth.RoleTeamAdmin)

	status, raw := w.do(t, "GET", "/api/v1/me", w.adminXKey, nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d; body %s", status, raw)
	}
	var me struct {
		Role  string `json:"role"`
		Teams []struct {
			TeamID string `json:"team_id"`
			Name   string `json:"name"`
			Role   string `json:"role"`
		} `json:"teams"`
	}
	if err := json.Unmarshal(raw, &me); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if me.Role != auth.RoleMember {
		t.Errorf("org role = %q, want member", me.Role)
	}
	got := map[string]string{}
	for _, tm := range me.Teams {
		got[tm.TeamID+"/"+tm.Name] = tm.Role
	}
	want := map[string]string{
		w.teamX.ID + "/X": auth.RoleTeamAdmin,
		w.teamY.ID + "/Y": auth.RoleMember,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("teams = %v, want %v", got, want)
	}

	status, raw = w.do(t, "GET", "/api/v1/me", w.orgAdminKey, nil)
	if status != http.StatusOK {
		t.Fatalf("org admin status = %d; body %s", status, raw)
	}
	if err := json.Unmarshal(raw, &struct{}{}); err != nil || !jsonHasEmptyTeams(raw) {
		t.Errorf("a caller without teams must get an empty teams array: %s", raw)
	}
}

// jsonHasEmptyTeams reports whether the JSON object has "teams": [].
func jsonHasEmptyTeams(raw []byte) bool {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	return string(m["teams"]) == "[]"
}

// TestMCPServerScope_PerTeamAdmin checks who may modify a team-scoped MCP
// server: a person by their team admin role in that team, a machine key by its
// own team, nobody else.
func TestMCPServerScope_PerTeamAdmin(t *testing.T) {
	t.Parallel()
	w := newTeamRoleWorld(t, "mcpscope")
	g := admin.GuardHelpers{H: &admin.Handler{
		Resolver: noLookupResolver{},
		DB:       w.database,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}}
	server := &db.MCPServer{OrgID: &w.org.ID, TeamID: &w.teamX.ID}

	user := func(id string) *auth.KeyInfo {
		return &auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: w.org.ID, UserID: id}
	}
	memberX := mustCreateUser(t, w.database, "tr-mcp-member@example.com", "M")
	mustCreateMembership(t, w.database, w.org.ID, memberX.ID, auth.RoleMember)
	mustCreateTeamMembership(t, w.database, w.teamX.ID, memberX.ID, auth.RoleMember)

	tests := []struct {
		name string
		ki   *auth.KeyInfo
		want int // 0 means allowed
	}{
		{"per-team admin of the server's team", user(w.adminX.ID), 0},
		{"admin of the team with a key bound to another team", &auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: w.org.ID, UserID: w.adminX.ID, TeamID: w.teamY.ID}, 403},
		{"admin of the team with a key bound to that team", &auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: w.org.ID, UserID: w.adminX.ID, TeamID: w.teamX.ID}, 0},
		{"plain team member", user(memberX.ID), 403},
		{"user outside the team", user(w.target.ID), 403},
		{"team key of the same team", &auth.KeyInfo{KeyType: keygen.KeyTypeTeam, Role: auth.RoleTeamAdmin, OrgID: w.org.ID, TeamID: w.teamX.ID}, 0},
		{"team key of a sibling team", &auth.KeyInfo{KeyType: keygen.KeyTypeTeam, Role: auth.RoleTeamAdmin, OrgID: w.org.ID, TeamID: w.teamY.ID}, 403},
		{"org admin", &auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, OrgID: w.org.ID}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, body, helperErr, runErr := admin.RunInCtx(func(c fiber.Ctx) error {
				return g.CheckMCPServerScopePermission(c, server, tc.ki)
			})
			if runErr != nil {
				t.Fatalf("RunInCtx: %v", runErr)
			}
			if tc.want == 0 {
				if helperErr != nil || status != http.StatusOK || body != "" {
					t.Errorf("want allowed, got status %d body %q err %v", status, body, helperErr)
				}
				return
			}
			if status != tc.want {
				t.Errorf("status = %d, want %d; body %s", status, tc.want, body)
			}
		})
	}
}

// TestTeamAdmin_ScopesAcrossAdministeredTeams checks that a person who
// administers two teams sees both in the dashboard and the key list, without
// the "first team" pick, and nothing of a third team.
func TestTeamAdmin_ScopesAcrossAdministeredTeams(t *testing.T) {
	t.Parallel()
	w := newTeamRoleWorld(t, "scopes")
	teamZ := mustCreateTeam(t, w.database, w.org.ID, "Z", "tr-z-scopes")
	mustCreateTeamMembership(t, w.database, w.teamY.ID, w.adminX.ID, auth.RoleTeamAdmin)
	mustCreateTeamMembership(t, w.database, w.teamY.ID, w.target.ID, auth.RoleMember)
	keyX := mustCreateTeamKeyDirect(t, w.database, w.org.ID, w.teamX.ID, w.adminX.ID, 0)
	keyY := mustCreateTeamKeyDirect(t, w.database, w.org.ID, w.teamY.ID, w.adminX.ID, 0)
	keyZ := mustCreateTeamKeyDirect(t, w.database, w.org.ID, teamZ.ID, w.adminX.ID, 0)

	status, raw := w.do(t, "GET", "/api/v1/dashboard/stats", w.adminXKey, nil)
	if status != http.StatusOK {
		t.Fatalf("dashboard status = %d; body %s", status, raw)
	}
	var stats struct {
		Scope        string `json:"scope"`
		ActiveKeys   int    `json:"active_keys"`
		TotalMembers int    `json:"total_members"`
	}
	if err := json.Unmarshal(raw, &stats); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// Team keys of X and Y; members are distinct users: adminX (in both) and target.
	if stats.Scope != "team" || stats.ActiveKeys != 2 || stats.TotalMembers != 2 {
		t.Errorf("dashboard = %+v, want scope team, 2 team keys, 2 distinct members", stats)
	}

	status, raw = w.do(t, "GET", keysURL(w.org.ID), w.adminXKey, nil)
	if status != http.StatusOK {
		t.Fatalf("list keys status = %d; body %s", status, raw)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	listed := map[string]bool{}
	for _, k := range list.Data {
		listed[k.ID] = true
	}
	if !listed[keyX.ID] || !listed[keyY.ID] {
		t.Errorf("team keys of the administered teams missing from %v", listed)
	}
	if listed[keyZ.ID] {
		t.Errorf("team key of a team the caller does not administer is listed")
	}

	status, raw = w.do(t, "GET", keyItemURL(w.org.ID, keyZ.ID), w.adminXKey, nil)
	if status != http.StatusNotFound {
		t.Errorf("GET key of another team: status = %d, want 404; body %s", status, raw)
	}
	// A key bound to one team does not carry the owner's admin rights on the
	// other team: keys of team Y stay invisible and unrotatable through it.
	boundToX := addTestKeyInfo(t, w.keyCache, auth.KeyInfo{
		KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "bound-x", OrgID: w.org.ID, UserID: w.adminX.ID, TeamID: w.teamX.ID,
	})
	if status, raw = w.do(t, "GET", keyItemURL(w.org.ID, keyY.ID), boundToX, nil); status != http.StatusNotFound {
		t.Errorf("team-bound key reads a team key of another team: status = %d, want 404; body %s", status, raw)
	}
	if status, raw = w.do(t, "POST", rotateKeyURL(w.org.ID, keyY.ID), boundToX, nil); status != http.StatusNotFound {
		t.Errorf("team-bound key rotates a team key of another team: status = %d, want 404; body %s", status, raw)
	}
	if status, raw = w.do(t, "GET", keyItemURL(w.org.ID, keyX.ID), boundToX, nil); status != http.StatusOK {
		t.Errorf("team-bound key reads a team key of its own team: status = %d, want 200; body %s", status, raw)
	}

	status, raw = w.do(t, "GET", keyItemURL(w.org.ID, keyY.ID), w.adminXKey, nil)
	if status != http.StatusOK {
		t.Errorf("GET team key of the second administered team: status = %d, want 200; body %s", status, raw)
	}
}

// TestDeleteOrgMembership_RemovesTeamMemberships checks that leaving an org
// takes the user's team memberships and team-bound keys of that org along, so a
// phantom admin does not satisfy the last-admin rule and no team role comes
// back when the user is added to the org again.
func TestDeleteOrgMembership_RemovesTeamMemberships(t *testing.T) {
	t.Parallel()
	w := newTeamRoleWorld(t, "orgleave")
	ctx := context.Background()
	second := w.target
	mustCreateTeamMembership(t, w.database, w.teamX.ID, second.ID, auth.RoleTeamAdmin)
	bound := mustCreateAPIKeyDirect(t, w.database, w.org.ID, &w.teamX.ID, &second.ID, second.ID, 0)

	orgMembers, err := w.database.ListOrgMemberships(ctx, w.org.ID, "", 100)
	if err != nil {
		t.Fatalf("ListOrgMemberships: %v", err)
	}
	var orgMembershipID string
	for _, m := range orgMembers {
		if m.UserID == second.ID {
			orgMembershipID = m.ID
		}
	}
	status, raw := w.do(t, "DELETE", "/api/v1/orgs/"+w.org.ID+"/members/"+orgMembershipID, w.orgAdminKey, nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete org membership: status = %d; body %s", status, raw)
	}

	if _, err := w.database.GetTeamMemberRole(ctx, second.ID, w.teamX.ID); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("team membership after leaving the org: error = %v, want ErrNotFound", err)
	}
	if got, err := w.database.GetAPIKey(ctx, bound.ID); err == nil && got.DeletedAt == nil {
		t.Error("the team-bound key of the removed member is still active")
	}
	own := w.membershipID(t, w.teamX.ID, w.adminX.ID)
	status, raw = w.do(t, "PATCH", teamMemberItemURL(w.org.ID, w.teamX.ID, own), w.adminXKey, map[string]any{"role": "member"})
	if status != http.StatusConflict {
		t.Errorf("the remaining admin demotes itself: status = %d, want 409 (a phantom admin must not count); body %s", status, raw)
	}

	mustCreateMembership(t, w.database, w.org.ID, second.ID, auth.RoleMember)
	if _, err := w.database.GetTeamMemberRole(ctx, second.ID, w.teamX.ID); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("team role after re-adding to the org: error = %v, want ErrNotFound", err)
	}
}

// TestTeamBoundKeyCannotManageOwnersOtherKeys checks that a user key bound to a
// team manages only itself and keys with the same binding: the owner's unbound
// keys and keys of other teams stay out of reach for rotate, update and delete.
func TestTeamBoundKeyCannotManageOwnersOtherKeys(t *testing.T) {
	t.Parallel()
	w := newTeamRoleWorld(t, "bindescape")
	owner := w.adminX
	mustCreateTeamMembership(t, w.database, w.teamY.ID, owner.ID, auth.RoleMember)
	unbound := mustCreateAPIKeyDirect(t, w.database, w.org.ID, nil, &owner.ID, owner.ID, 0)
	otherTeam := mustCreateAPIKeyDirect(t, w.database, w.org.ID, &w.teamY.ID, &owner.ID, owner.ID, 0)
	sameTeam := mustCreateAPIKeyDirect(t, w.database, w.org.ID, &w.teamX.ID, &owner.ID, owner.ID, 0)

	boundToX := func() string {
		return addTestKeyInfo(t, w.keyCache, auth.KeyInfo{
			KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "bound-x", OrgID: w.org.ID, UserID: owner.ID, TeamID: w.teamX.ID,
		})
	}
	for name, target := range map[string]*db.APIKey{"unbound key": unbound, "key of another team": otherTeam} {
		if status, raw := w.do(t, "POST", rotateKeyURL(w.org.ID, target.ID), boundToX(), nil); status != http.StatusNotFound && status != http.StatusForbidden {
			t.Errorf("rotate %s: status = %d, want 403 or 404; body %s", name, status, raw)
		}
		if status, raw := w.do(t, "PATCH", keyItemURL(w.org.ID, target.ID), boundToX(), map[string]any{"name": "moved"}); status != http.StatusNotFound && status != http.StatusForbidden {
			t.Errorf("patch %s: status = %d, want 403 or 404; body %s", name, status, raw)
		}
		if status, raw := w.do(t, "DELETE", keyItemURL(w.org.ID, target.ID), boundToX(), nil); status != http.StatusNotFound && status != http.StatusForbidden {
			t.Errorf("delete %s: status = %d, want 403 or 404; body %s", name, status, raw)
		}
		got, err := w.database.GetAPIKey(context.Background(), target.ID)
		if err != nil || got.DeletedAt != nil || got.Name != target.Name || got.ExpiresAt != nil {
			t.Errorf("%s changed: err=%v key=%+v", name, err, got)
		}
	}
	if status, raw := w.do(t, "PATCH", keyItemURL(w.org.ID, sameTeam.ID), boundToX(), map[string]any{"name": "renamed"}); status != http.StatusOK {
		t.Errorf("patch a key with the same binding: status = %d, want 200; body %s", status, raw)
	}
	if status, raw := w.do(t, "POST", rotateKeyURL(w.org.ID, sameTeam.ID), boundToX(), nil); status != http.StatusOK {
		t.Errorf("rotate a key with the same binding: status = %d, want 200; body %s", status, raw)
	}
	// Unbound keys of the owner keep their rights over all of the owner's keys.
	unboundCaller := addTestKeyInfo(t, w.keyCache, auth.KeyInfo{
		KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "unbound-caller", OrgID: w.org.ID, UserID: owner.ID,
	})
	if status, raw := w.do(t, "PATCH", keyItemURL(w.org.ID, otherTeam.ID), unboundCaller, map[string]any{"name": "ok"}); status != http.StatusOK {
		t.Errorf("unbound key patches another own key: status = %d, want 200; body %s", status, raw)
	}
}

// TestDeleteOrgMembership_RevokedTeamKeyRejectedWhenReloadFails checks that the
// team-bound keys revoked with an org membership are evicted by hash before the
// general reload, so a failing reload cannot leave them usable.
func TestDeleteOrgMembership_RevokedTeamKeyRejectedWhenReloadFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver: "sqlite", DSN: "file:RevokedReload?mode=memory&cache=private",
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// A reloader on a closed database: every reload fails.
	broken, err := db.Open(ctx, config.DatabaseConfig{
		Driver: "sqlite", DSN: "file:RevokedReloadBroken?mode=memory&cache=private",
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open broken DB: %v", err)
	}
	if err := broken.Close(); err != nil {
		t.Fatalf("close broken DB: %v", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver: noLookupResolver{}, DB: database, HMACSecret: testHMACSecret, KeyCache: keyCache,
		License: license.NewHolder(license.Verify("", true)), Log: log,
		KeyReloader: auth.NewReloader(broken, keyCache, log),
	}
	t.Cleanup(handler.KeyReloader.Stop)
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	org := mustCreateOrg(t, database, "O", "revoked-reload")
	team := mustCreateTeam(t, database, org.ID, "T", "revoked-reload-t")
	boss := mustCreateUser(t, database, "rr-boss@example.com", "Boss")
	mustCreateOrgMembership(t, database, org.ID, boss.ID, auth.RoleOrgAdmin)
	member := mustCreateUser(t, database, "rr-member@example.com", "Member")
	mustCreateOrgMembership(t, database, org.ID, member.ID, auth.RoleMember)
	mustCreateTeamMembership(t, database, team.ID, member.ID, auth.RoleMember)

	plain := func(userID string, teamID *string) string {
		key, err := keygen.Generate(keygen.KeyTypeUser)
		if err != nil {
			t.Fatalf("generate: %v", err)
		}
		if _, err := database.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			KeyHash: keygen.Hash(key, testHMACSecret), KeyHint: keygen.Hint(key), KeyType: keygen.KeyTypeUser,
			Name: "k", OrgID: org.ID, UserID: &userID, TeamID: teamID, CreatedBy: userID,
		}); err != nil {
			t.Fatalf("CreateAPIKey: %v", err)
		}
		return key
	}
	adminKey := plain(boss.ID, nil)
	boundKey := plain(member.ID, &team.ID)
	if err := auth.LoadKeysIntoCache(ctx, database, keyCache, log); err != nil {
		t.Fatalf("load keys: %v", err)
	}
	if status, raw := doJSONBody(t, app, "GET", "/api/v1/me", boundKey, nil); status != http.StatusOK {
		t.Fatalf("the bound key must work before the removal: status = %d; body %s", status, raw)
	}

	memberships, err := database.ListOrgMemberships(ctx, org.ID, "", 100)
	if err != nil {
		t.Fatalf("ListOrgMemberships: %v", err)
	}
	var id string
	for _, m := range memberships {
		if m.UserID == member.ID {
			id = m.ID
		}
	}
	if status, raw := doJSONBody(t, app, "DELETE", "/api/v1/orgs/"+org.ID+"/members/"+id, adminKey, nil); status != http.StatusNoContent {
		t.Fatalf("delete org membership: status = %d; body %s", status, raw)
	}
	if status, raw := doJSONBody(t, app, "GET", "/api/v1/me", boundKey, nil); status != http.StatusUnauthorized {
		t.Errorf("revoked team-bound key after a failed reload: status = %d, want 401; body %s", status, raw)
	}
}
