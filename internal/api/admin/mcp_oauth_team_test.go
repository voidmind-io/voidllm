package admin_test

// Tests for per-user OAuth sign-in on team servers: who may connect, check and
// disconnect an account, the re-check in the callback, and that sign-in does
// not widen which keys reach a team server.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/mcp/userauth"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// teamSignInFixture has two teams of org1. owner is a member of both, lead is
// team admin of teamA, other belongs to no team.
type teamSignInFixture struct {
	*oauthFixture
	teamA, teamB *db.Team
	lead         *db.User
	ownerMember  *db.TeamMembership
	srvA         *db.MCPServer
	session, boundA,
	boundB, leadSession string
}

func newTeamSignInFixture(t *testing.T, name string) *teamSignInFixture {
	t.Helper()
	f := &teamSignInFixture{oauthFixture: newOAuthFixture(t, name)}
	f.teamA = mustCreateTeam(t, f.database, f.org1.ID, "Team A", "a-"+name)
	f.teamB = mustCreateTeam(t, f.database, f.org1.ID, "Team B", "b-"+name)
	f.lead = mustCreateUser(t, f.database, "lead@"+name+".test", "lead")
	if _, err := f.database.CreateOrgMembership(context.Background(), db.CreateOrgMembershipParams{OrgID: f.org1.ID, UserID: f.lead.ID, Role: auth.RoleMember}); err != nil {
		t.Fatalf("CreateOrgMembership: %v", err)
	}
	f.ownerMember = mustCreateTeamMembership(t, f.database, f.teamA.ID, f.owner.ID, auth.RoleMember)
	mustCreateTeamMembership(t, f.database, f.teamB.ID, f.owner.ID, auth.RoleMember)
	mustCreateTeamMembership(t, f.database, f.teamA.ID, f.lead.ID, auth.RoleTeamAdmin)
	f.srvA = f.addScopedServer(t, "team-a", &f.org1.ID, &f.teamA.ID)
	f.session = f.personKey(t, keygen.KeyTypeSession, auth.RoleMember, f.owner.ID, "")
	f.boundA = f.personKey(t, keygen.KeyTypeUser, auth.RoleMember, f.owner.ID, f.teamA.ID)
	f.boundB = f.personKey(t, keygen.KeyTypeUser, auth.RoleMember, f.owner.ID, f.teamB.ID)
	f.leadSession = f.personKey(t, keygen.KeyTypeSession, auth.RoleMember, f.lead.ID, "")
	return f
}

// personKey registers a cache-only key of org1.
func (f *teamSignInFixture) personKey(t *testing.T, keyType, role, userID, teamID string) string {
	t.Helper()
	return addTestKeyInfo(t, f.keyCache, auth.KeyInfo{
		ID: "k-" + keyType + "-" + role + "-" + userID + "-" + teamID, KeyType: keyType,
		Role: role, OrgID: f.org1.ID, UserID: userID, TeamID: teamID,
	})
}

// addScopedServer stores a discovered oauth_user server of the given scope.
func (f *teamSignInFixture) addScopedServer(t *testing.T, alias string, orgID, teamID *string) *db.MCPServer {
	t.Helper()
	w := f.world
	srv, err := f.database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
		Name: alias, Alias: alias, URL: w.mcp.URL, AuthType: mcp.AuthTypeOAuthUser, OrgID: orgID, TeamID: teamID,
		ProtocolVersion: "2026-07-28", OAuthClientMode: userauth.ClientModeCIMD, OAuthIssuer: w.as.URL,
		OAuthAuthorizationEndpoint: w.as.URL + "/authorize", OAuthTokenURL: w.as.URL + "/token",
		OAuthRevocationEndpoint: w.as.URL + "/revoke", OAuthResource: w.as.URL + "/mcp",
		OAuthScopes: "read offline_access", OAuthClientID: oauthPublicURL + "/oauth/client-metadata.json",
	})
	if err != nil {
		t.Fatalf("create server %s: %v", alias, err)
	}
	f.reloadCache(t)
	return srv
}

// response returns the status and body of a request.
func (f *teamSignInFixture) response(t *testing.T, method, path, key string) (int, string) {
	t.Helper()
	resp := mcpServerRequest(t, f.app, method, path, key, nil)
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func (f *teamSignInFixture) hasToken(t *testing.T, serverID, userID string) bool {
	t.Helper()
	_, err := f.database.GetMCPUserToken(context.Background(), serverID, userID)
	if err != nil && !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("GetMCPUserToken: %v", err)
	}
	return err == nil
}

// revoked returns the tokens the authorization server was asked to revoke.
func (f *teamSignInFixture) revoked() []string {
	f.world.mu.Lock()
	defer f.world.mu.Unlock()
	return append([]string(nil), f.world.revoked...)
}

// onRequest runs fn before the authorization server answers a request for path.
func (f *teamSignInFixture) onRequest(path string, fn func()) {
	f.world.as.Config.Handler = http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			fn()
		}
		f.world.serveAS(rw, r)
	})
}

// callbackLocation finishes a sign-in and returns where the browser is sent.
func (f *teamSignInFixture) callbackLocation(t *testing.T, authURL string, cookies cookieJar) string {
	t.Helper()
	resp := f.callback(t, f.browse(t, authURL, "account"), cookies)
	defer func() { _ = resp.Body.Close() }()
	return resp.Header.Get("Location")
}

func TestOAuthUser_TeamServerSignInMatrix(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "TestOAuthUser_TeamMatrix")
	servers := map[string]*db.MCPServer{
		"teamA":  f.srvA,
		"teamB":  f.addScopedServer(t, "team-b", &f.org1.ID, &f.teamB.ID),
		"org":    f.addScopedServer(t, "org-wide", &f.org1.ID, nil),
		"global": f.addScopedServer(t, "global", nil, nil),
	}
	type access struct{ teamA, teamB, org, global bool }
	all := access{true, true, true, true}
	callers := []struct {
		name, key, userID, orgID string
		want                     access
	}{
		{"session of a member of both teams", f.session, f.owner.ID, f.org1.ID, access{true, true, true, false}},
		{"unbound user key of a member of both teams", f.ownerKey, f.owner.ID, f.org1.ID, access{true, true, true, false}},
		{"key bound to team A", f.boundA, f.owner.ID, f.org1.ID, access{true, false, true, false}},
		{"key bound to team B", f.boundB, f.owner.ID, f.org1.ID, access{false, true, true, false}},
		{"team admin of team A", f.leadSession, f.lead.ID, f.org1.ID, access{true, false, true, false}},
		{"org member without a team", f.otherKey, f.other.ID, f.org1.ID, access{false, false, true, false}},
		{"org admin", f.orgAdminKey, f.orgAdmin.ID, f.org1.ID, access{true, true, true, false}},
		{"org admin with a key bound to team B",
			f.personKey(t, keygen.KeyTypeUser, auth.RoleOrgAdmin, f.orgAdmin.ID, f.teamB.ID), f.orgAdmin.ID, f.org1.ID, access{true, true, true, false}},
		{"system admin", f.sysAdminKey, f.sysAdmin.ID, f.org1.ID, all},
		{"member of another org", f.outsiderKey, f.outsider.ID, f.org2.ID, access{}},
		{"org admin of another org", f.outsiderAdminKey, f.outsider.ID, f.org2.ID, access{}},
	}
	if _, err := f.database.SQL().ExecContext(context.Background(),
		"UPDATE users SET is_system_admin = 1 WHERE id = "+f.database.Dialect().Placeholder(1), f.sysAdmin.ID); err != nil {
		t.Fatalf("mark system admin: %v", err)
	}
	for _, c := range callers {
		for scope, want := range map[string]bool{"teamA": c.want.teamA, "teamB": c.want.teamB, "org": c.want.org, "global": c.want.global} {
			srv := servers[scope]
			t.Run(c.name+"/"+scope, func(t *testing.T) {
				base := "/api/v1/mcp-servers/" + srv.ID + "/oauth/"
				authURL, cookies, status := f.connect(t, c.key, srv.ID)
				if !want {
					for _, r := range [][2]string{{http.MethodPost, "connect"}, {http.MethodGet, "connection"}, {http.MethodDelete, "connection"}} {
						code, body := f.response(t, r[0], base+r[1], c.key)
						if code != fiber.StatusNotFound || !strings.Contains(body, "MCP server not found") {
							t.Errorf("%s %s = %d %s, want 404 MCP server not found", r[0], r[1], code, body)
						}
					}
					return
				}
				if status != fiber.StatusOK {
					t.Fatalf("connect = %d, want 200", status)
				}
				// The global sign-in of a system admin goes through the same
				// callback as the rest.
				if loc := f.callbackLocation(t, authURL, cookies); !strings.Contains(loc, "oauth=connected") {
					t.Fatalf("callback = %q, want oauth=connected", loc)
				}
				if code, body := f.response(t, http.MethodGet, base+"connection", c.key); code != fiber.StatusOK || !strings.Contains(body, `"connected"`) {
					t.Errorf("status = %d %s, want connected", code, body)
				}
				if code, body := f.response(t, http.MethodDelete, base+"connection", c.key); code != fiber.StatusNoContent {
					t.Errorf("disconnect = %d %s, want 204", code, body)
				}
				if f.hasToken(t, srv.ID, c.userID) {
					t.Errorf("the token survived the disconnect")
				}
			})
		}
	}
	t.Run("keys without a user stay excluded", func(t *testing.T) {
		keys := map[string]string{
			"service account key bound to the team": f.personKey(t, keygen.KeyTypeSA, auth.RoleMember, "", f.teamA.ID),
			"team key":                              f.personKey(t, keygen.KeyTypeTeam, auth.RoleMember, "", f.teamA.ID),
		}
		for name, key := range keys {
			if _, _, status := f.connect(t, key, f.srvA.ID); status != fiber.StatusForbidden {
				t.Errorf("%s connect = %d, want 403", name, status)
			}
			for _, method := range []string{http.MethodGet, http.MethodDelete} {
				if code, _ := f.response(t, method, "/api/v1/mcp-servers/"+f.srvA.ID+"/oauth/connection", key); code != fiber.StatusForbidden {
					t.Errorf("%s %s connection = %d, want 403", name, method, code)
				}
			}
		}
	})
}

func TestOAuthUser_DisconnectOwnConnectionWithoutAccess(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "TestOAuthUser_DisconnectOwn")
	global := f.addScopedServer(t, "global", nil, nil)
	if err := f.database.SetOrgMCPAccess(context.Background(), f.org1.ID, []string{global.ID}); err != nil {
		t.Fatalf("grant: %v", err)
	}
	f.signIn(t, f.session, global.ID, "owner-account")
	f.signIn(t, f.session, f.srvA.ID, "owner-account")
	if err := f.database.SetOrgMCPAccess(context.Background(), f.org1.ID, nil); err != nil {
		t.Fatalf("withdraw grant: %v", err)
	}
	for name, c := range map[string]struct {
		serverID, key string
	}{
		"global server after the grant was withdrawn":  {global.ID, f.session},
		"team server with a key bound to another team": {f.srvA.ID, f.boundB},
	} {
		path := "/api/v1/mcp-servers/" + c.serverID + "/oauth/connection"
		if code, body := f.response(t, http.MethodGet, path, c.key); code != fiber.StatusNotFound {
			t.Errorf("%s: status = %d %s, want 404", name, code, body)
		}
		if code, body := f.response(t, http.MethodDelete, path, c.key); code != fiber.StatusNoContent {
			t.Errorf("%s: disconnect = %d %s, want 204", name, code, body)
		}
		if f.hasToken(t, c.serverID, f.owner.ID) {
			t.Errorf("%s: the token survived", name)
		}
	}
	if got := f.revoked(); len(got) != 2 {
		t.Errorf("revoked %d tokens, want 2", len(got))
	}
}

func TestOAuthUser_ServerDeactivatedDuringSignIn(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "TestOAuthUser_Deactivated")
	authURL, cookies, status := f.connect(t, f.session, f.srvA.ID)
	if status != fiber.StatusOK {
		t.Fatalf("connect = %d", status)
	}
	f.onRequest("/token", func() {
		inactive := false
		if _, err := f.database.UpdateMCPServer(context.Background(), f.srvA.ID, db.UpdateMCPServerParams{IsActive: &inactive}); err != nil {
			t.Errorf("deactivate: %v", err)
		}
	})
	if loc := f.callbackLocation(t, authURL, cookies); !strings.Contains(loc, "code=server_unavailable") {
		t.Errorf("callback = %q, want code=server_unavailable", loc)
	}
	if f.hasToken(t, f.srvA.ID, f.owner.ID) {
		t.Errorf("a token was stored for a deactivated server")
	}
}

func TestOAuthUser_ServerDeactivatedDuringConnect(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "TestOAuthUser_DeactivatedConnect")
	f.onRequest("/.well-known/oauth-authorization-server", func() {
		inactive := false
		if _, err := f.database.UpdateMCPServer(context.Background(), f.srvA.ID, db.UpdateMCPServerParams{IsActive: &inactive}); err != nil {
			t.Errorf("deactivate: %v", err)
		}
	})
	code, body := f.response(t, http.MethodPost, "/api/v1/mcp-servers/"+f.srvA.ID+"/oauth/connect", f.session)
	if code != fiber.StatusNotFound || !strings.Contains(body, "MCP server not found") {
		t.Errorf("connect = %d %s, want 404 MCP server not found", code, body)
	}
	var states int
	if err := f.database.SQL().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM mcp_oauth_states").Scan(&states); err != nil || states != 0 {
		t.Errorf("states = %d, %v, want none", states, err)
	}
}

// A member who keeps joining teams while being removed from the org gets a
// retryable answer and nothing is removed. The trigger adds the membership in
// every attempt, between the two team scans.
func TestDeleteOrgMembership_TeamsKeepChanging(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "TestDeleteOrgMembership_TeamsKeepChanging")
	ctx := context.Background()
	late := mustCreateTeam(t, f.database, f.org1.ID, "Late", "late-changing")
	var membershipID string
	if err := f.database.SQL().QueryRowContext(ctx, "SELECT id FROM org_memberships WHERE user_id = ?", f.owner.ID).Scan(&membershipID); err != nil {
		t.Fatalf("read membership: %v", err)
	}
	if _, err := f.database.SQL().ExecContext(ctx, "CREATE TRIGGER late_join AFTER DELETE ON org_memberships BEGIN "+
		"INSERT INTO team_memberships (id, team_id, user_id, role, created_at) VALUES ('late', '"+late.ID+"', OLD.user_id, 'member', CURRENT_TIMESTAMP); END"); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	code, body := f.response(t, http.MethodDelete, "/api/v1/orgs/"+f.org1.ID+"/members/"+membershipID, f.orgAdminKey)
	if code != fiber.StatusConflict || !strings.Contains(body, "membership_changed") {
		t.Errorf("remove = %d %s, want 409 membership_changed", code, body)
	}
	if _, err := f.database.GetOrgMembership(ctx, membershipID); err != nil {
		t.Errorf("the org membership is gone: %v", err)
	}
	if _, err := f.database.GetTeamMemberRole(ctx, f.owner.ID, f.teamA.ID); err != nil {
		t.Errorf("the team membership is gone: %v", err)
	}
}

// Access that ends between the check of the connect request and the insert of
// the sign-in state answers like any other refusal.
func TestOAuthUser_AccessEndsDuringConnect(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "TestOAuthUser_ConnectEnds")
	f.onRequest("/.well-known/oauth-authorization-server", func() {
		if _, err := f.database.DeleteTeamMembershipAndRevokeKeys(context.Background(), f.ownerMember.ID, f.owner.ID, f.teamA.ID, false); err != nil {
			t.Errorf("remove membership: %v", err)
		}
	})
	code, body := f.response(t, http.MethodPost, "/api/v1/mcp-servers/"+f.srvA.ID+"/oauth/connect", f.session)
	if code != fiber.StatusNotFound || !strings.Contains(body, "MCP server not found") {
		t.Errorf("connect = %d %s, want 404 MCP server not found", code, body)
	}
}

func TestOAuthUser_InactiveTeamServerSignIn(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "TestOAuthUser_TeamInactive")
	f.signIn(t, f.session, f.srvA.ID, "owner-account")
	inactive := false
	if _, err := f.database.UpdateMCPServer(context.Background(), f.srvA.ID, db.UpdateMCPServerParams{IsActive: &inactive}); err != nil {
		t.Fatalf("deactivate: %v", err)
	}
	f.reloadCache(t)
	base := "/api/v1/mcp-servers/" + f.srvA.ID + "/oauth/"
	if _, _, status := f.connect(t, f.session, f.srvA.ID); status != fiber.StatusConflict {
		t.Errorf("connect = %d, want 409", status)
	}
	if code, body := f.response(t, http.MethodGet, base+"connection", f.session); code != fiber.StatusOK || !strings.Contains(body, `"connected"`) {
		t.Errorf("status = %d %s, want connected", code, body)
	}
	if code, _ := f.response(t, http.MethodDelete, base+"connection", f.session); code != fiber.StatusNoContent {
		t.Errorf("disconnect = %d, want 204", code)
	}
}

func TestOAuthUser_AccessEndsDuringSignIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	removeFromTeam := func(t *testing.T, f *teamSignInFixture) {
		if _, err := f.database.DeleteTeamMembershipAndRevokeKeys(ctx, f.ownerMember.ID, f.owner.ID, f.teamA.ID, false); err != nil {
			t.Errorf("remove membership: %v", err)
		}
	}
	tests := []struct {
		name string
		key  func(f *teamSignInFixture) (key, userID string)
		end  func(t *testing.T, f *teamSignInFixture)
		// duringExchange ends the access while the code is being exchanged,
		// after the check that precedes the exchange.
		duringExchange bool
	}{
		{name: "removed from the team before the callback",
			key: func(f *teamSignInFixture) (string, string) { return f.session, f.owner.ID },
			end: removeFromTeam},
		{name: "removed from the team during the code exchange",
			key: func(f *teamSignInFixture) (string, string) { return f.session, f.owner.ID },
			end: removeFromTeam, duringExchange: true},
		{name: "bound key holder removed from the team",
			key: func(f *teamSignInFixture) (string, string) { return f.boundA, f.owner.ID },
			end: removeFromTeam},
		{name: "org admin outside the team demoted",
			key: func(f *teamSignInFixture) (string, string) { return f.orgAdminKey, f.orgAdmin.ID },
			end: func(t *testing.T, f *teamSignInFixture) {
				if _, err := f.database.SQL().ExecContext(ctx,
					"UPDATE org_memberships SET role = "+f.database.Dialect().Placeholder(1)+
						" WHERE user_id = "+f.database.Dialect().Placeholder(2), auth.RoleMember, f.orgAdmin.ID); err != nil {
					t.Errorf("demote: %v", err)
				}
			}},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newTeamSignInFixture(t, "TestOAuthUser_AccessEnds"+string(rune('a'+i)))
			key, userID := tc.key(f)
			authURL, cookies, status := f.connect(t, key, f.srvA.ID)
			if status != fiber.StatusOK {
				t.Fatalf("connect = %d", status)
			}
			if tc.duringExchange {
				f.onRequest("/token", func() { tc.end(t, f) })
			} else {
				tc.end(t, f)
			}
			if loc := f.callbackLocation(t, authURL, cookies); !strings.Contains(loc, "code=server_unavailable") {
				t.Errorf("callback = %q, want code=server_unavailable", loc)
			}
			if f.hasToken(t, f.srvA.ID, userID) {
				t.Errorf("a token was stored after the access ended")
			}
			f.world.mu.Lock()
			exchanges := len(f.world.tokenAuth)
			f.world.mu.Unlock()
			if want := map[bool]int{true: 1, false: 0}[tc.duringExchange]; exchanges != want {
				t.Errorf("token requests = %d, want %d", exchanges, want)
			}
		})
	}
}

func TestOAuthUser_TeamSignInDoesNotWidenTheProxy(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "TestOAuthUser_TeamProxy")
	f.signIn(t, f.session, f.srvA.ID, "owner-account")
	ctx := context.Background()

	if status, body := f.proxy(t, "team-a", f.boundA); status != fiber.StatusOK {
		t.Fatalf("proxy with a bound key = %d %s", status, body)
	}
	seen := f.world.seenTokens()
	if len(seen) == 0 || !strings.HasPrefix(seen[len(seen)-1], "at-owner-account") {
		t.Errorf("upstream saw %d tokens, want the connected account's", len(seen))
	}
	for name, key := range map[string]string{"session": f.session, "unbound user key": f.ownerKey, "key bound to another team": f.boundB} {
		if status, body := f.proxy(t, "team-a", key); status != fiber.StatusNotFound {
			t.Errorf("proxy with %s = %d %s, want 404", name, status, body)
		}
	}
	if got := len(f.world.seenTokens()); got != len(seen) {
		t.Errorf("a refused call reached the upstream")
	}

	// Code Mode dispatches through CallMCPTool.
	call := func(teamID string) error {
		ki := &auth.KeyInfo{ID: "cm-" + teamID, KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: f.org1.ID, UserID: f.owner.ID, TeamID: teamID}
		_, err := f.handler.CallMCPTool(ctx, ki, "team-a", "t", json.RawMessage(`{}`), true, "exec")
		return err
	}
	if err := call(f.teamA.ID); err != nil {
		t.Errorf("Code Mode with a bound key: %v", err)
	}
	for _, teamID := range []string{"", f.teamB.ID} {
		if err := call(teamID); err == nil || !strings.Contains(err.Error(), "unknown MCP server") {
			t.Errorf("Code Mode with team %q: err = %v, want unknown MCP server", teamID, err)
		}
	}
}

func TestOAuthUser_TeamTokenAfterAccessEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("membership removed", func(t *testing.T) {
		t.Parallel()
		f := newTeamSignInFixture(t, "TestOAuthUser_TokenRemoved")
		f.signIn(t, f.session, f.srvA.ID, "owner-account")
		if _, err := f.database.DeleteTeamMembershipAndRevokeKeys(ctx, f.ownerMember.ID, f.owner.ID, f.teamA.ID, false); err != nil {
			t.Fatalf("remove membership: %v", err)
		}
		base := "/api/v1/mcp-servers/" + f.srvA.ID
		for _, r := range [][2]string{{http.MethodPost, "/oauth/connect"}, {http.MethodGet, "/oauth/connection"}} {
			if code, body := f.response(t, r[0], base+r[1], f.session); code != fiber.StatusNotFound {
				t.Errorf("%s %s = %d %s, want 404", r[0], r[1], code, body)
			}
		}
		if code, _ := f.response(t, http.MethodGet, base+"/tools", f.session); code != fiber.StatusForbidden {
			t.Errorf("tools = %d, want 403", code)
		}
		if status, _ := f.proxy(t, "team-a", f.session); status != fiber.StatusNotFound {
			t.Errorf("proxy = %d, want 404", status)
		}
		// The connection stays stored and listed until its owner removes it.
		if !f.hasToken(t, f.srvA.ID, f.owner.ID) {
			t.Errorf("the token is gone")
		}
		if code, body := f.response(t, http.MethodGet, "/api/v1/me/mcp-connections", f.session); code != fiber.StatusOK || !strings.Contains(body, f.srvA.ID) {
			t.Errorf("connections = %d %s, want the team server listed", code, body)
		}
		// Another user without a connection gets the usual answer and removes
		// nothing.
		if code, body := f.response(t, http.MethodDelete, base+"/oauth/connection", f.otherKey); code != fiber.StatusNotFound || !strings.Contains(body, "MCP server not found") {
			t.Errorf("disconnect by another user = %d %s, want 404", code, body)
		}
		if !f.hasToken(t, f.srvA.ID, f.owner.ID) {
			t.Fatalf("another user removed the connection")
		}
		if code, body := f.response(t, http.MethodDelete, base+"/oauth/connection", f.session); code != fiber.StatusNoContent {
			t.Fatalf("disconnect = %d %s, want 204", code, body)
		}
		if f.hasToken(t, f.srvA.ID, f.owner.ID) {
			t.Errorf("the token survived the disconnect")
		}
		if got := f.revoked(); len(got) != 1 || !strings.HasPrefix(got[0], "rt-owner-account") {
			t.Errorf("revoked = %v, want the refresh token", got)
		}
		if code, body := f.response(t, http.MethodDelete, base+"/oauth/connection", f.session); code != fiber.StatusNotFound {
			t.Errorf("second disconnect = %d %s, want 404", code, body)
		}
	})
	t.Run("rejoining makes the connection usable again", func(t *testing.T) {
		t.Parallel()
		f := newTeamSignInFixture(t, "TestOAuthUser_TokenRejoin")
		f.signIn(t, f.session, f.srvA.ID, "owner-account")
		if _, err := f.database.DeleteTeamMembershipAndRevokeKeys(ctx, f.ownerMember.ID, f.owner.ID, f.teamA.ID, false); err != nil {
			t.Fatalf("remove membership: %v", err)
		}
		mustCreateTeamMembership(t, f.database, f.teamA.ID, f.owner.ID, auth.RoleMember)
		code, body := f.response(t, http.MethodGet, "/api/v1/mcp-servers/"+f.srvA.ID+"/oauth/connection", f.session)
		if code != fiber.StatusOK || !strings.Contains(body, `"connected"`) {
			t.Errorf("status = %d %s, want connected", code, body)
		}
		if status, body := f.proxy(t, "team-a", f.boundA); status != fiber.StatusOK {
			t.Errorf("proxy = %d %s, want 200", status, body)
		}
		if seen := f.world.seenTokens(); len(seen) == 0 || !strings.HasPrefix(seen[len(seen)-1], "at-owner-account") {
			t.Errorf("the upstream did not see the connected account")
		}
	})
	t.Run("org membership removed", func(t *testing.T) {
		t.Parallel()
		f := newTeamSignInFixture(t, "TestOAuthUser_TokenOrgRemoved")
		f.signIn(t, f.session, f.srvA.ID, "owner-account")
		var membershipID string
		if err := f.database.SQL().QueryRowContext(ctx, "SELECT id FROM org_memberships WHERE user_id = "+
			f.database.Dialect().Placeholder(1), f.owner.ID).Scan(&membershipID); err != nil {
			t.Fatalf("read membership: %v", err)
		}
		if _, _, err := f.database.DeleteOrgMembership(ctx, membershipID); err != nil {
			t.Fatalf("DeleteOrgMembership: %v", err)
		}
		if f.hasToken(t, f.srvA.ID, f.owner.ID) {
			t.Errorf("the token survived the org membership removal")
		}
	})
	t.Run("team deleted", func(t *testing.T) {
		t.Parallel()
		f := newTeamSignInFixture(t, "TestOAuthUser_TokenTeamDeleted")
		f.signIn(t, f.session, f.srvA.ID, "owner-account")
		if _, err := f.database.DeleteTeam(ctx, f.teamA.ID); err != nil {
			t.Fatalf("DeleteTeam: %v", err)
		}
		if f.hasToken(t, f.srvA.ID, f.owner.ID) {
			t.Errorf("the token survived the team deletion")
		}
		if code, body := f.response(t, http.MethodGet, "/api/v1/me/mcp-connections", f.session); code != fiber.StatusOK || strings.TrimSpace(body) != "[]" {
			t.Errorf("connections = %d %s, want []", code, body)
		}
	})
}

func TestOAuthUser_TeamServerTools(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "TestOAuthUser_TeamTools")
	f.signIn(t, f.session, f.srvA.ID, "owner-account")
	f.signIn(t, f.leadSession, f.srvA.ID, "lead-account")
	base := "/api/v1/mcp-servers/" + f.srvA.ID
	if code, body := f.response(t, http.MethodGet, base+"/tools", f.session); code != fiber.StatusOK {
		t.Errorf("member tools = %d %s", code, body)
	}
	if code, body := f.response(t, http.MethodPost, base+"/refresh-tools", f.session); code != fiber.StatusForbidden {
		t.Errorf("member refresh = %d %s, want 403", code, body)
	}
	if code, body := f.response(t, http.MethodPost, base+"/refresh-tools", f.leadSession); code != fiber.StatusOK {
		t.Errorf("team admin refresh = %d %s, want 200", code, body)
	}
}
