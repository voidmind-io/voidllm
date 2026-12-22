package admin_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// Outcomes of a team-scoped request, as the role matrix grades them.
const (
	outcomeAllowed   = "allowed" // the request passed authorization
	outcomeForbidden = "403"     // a plain member on an admin route
	outcomeHidden    = "404"     // the team does not exist for the caller
)

// teamOutcome grades a response of a team-scoped route. A request counts as
// allowed only with the exact status the route answers an authorized caller
// with; any other status that is neither 403 nor the "team not found" 404 is
// reported as itself, so a 401 or a 500 can never pass as allowed.
func teamOutcome(status int, raw string, okStatus int) string {
	switch {
	case status == okStatus:
		return outcomeAllowed
	case status == http.StatusForbidden:
		return outcomeForbidden
	case status == http.StatusNotFound && strings.Contains(raw, "team not found"):
		return outcomeHidden
	default:
		return fmt.Sprintf("unexpected %d", status)
	}
}

// matrixEnv carries what the route builders need.
type matrixEnv struct {
	f      *piiFixture
	t      *testing.T
	nextID int
}

// filler adds a fresh plain member to the team and returns the ID of that
// membership, so member routes always act on a real, disposable row.
func (e *matrixEnv) filler(team *db.Team) string {
	e.t.Helper()
	e.nextID++
	u := mustCreateUser(e.t, e.f.database, fmt.Sprintf("matrix-filler-%d@example.com", e.nextID), "Filler")
	mustCreateOrgMembership(e.t, e.f.database, e.f.org.ID, u.ID, auth.RoleMember)
	return mustCreateTeamMembership(e.t, e.f.database, team.ID, u.ID, auth.RoleMember).ID
}

// newOrgUser creates a user who belongs to the org and no team.
func (e *matrixEnv) newOrgUser() *db.User {
	e.t.Helper()
	e.nextID++
	u := mustCreateUser(e.t, e.f.database, fmt.Sprintf("matrix-new-%d@example.com", e.nextID), "New")
	mustCreateOrgMembership(e.t, e.f.database, e.f.org.ID, u.ID, auth.RoleMember)
	return u
}

// teamRoute is one team-scoped route the matrix covers.
type teamRoute struct {
	name   string
	method string
	path   func(e *matrixEnv, team *db.Team) string
	body   any
	// bodyFn, when set, builds the body per request instead of body.
	bodyFn func(e *matrixEnv, team *db.Team) any
	// ok is the status an authorized caller gets.
	ok int
	// memberReads is true for read routes a plain team member may use.
	memberReads bool
	// adminOnlyOrg is true when a team admin is refused by an extra rule that
	// needs an org admin (removing a team PII policy loosens it).
	adminOnlyOrg bool
}

func teamRoutes() []teamRoute {
	orgTeam := func(suffix string) func(e *matrixEnv, team *db.Team) string {
		return func(e *matrixEnv, team *db.Team) string {
			return "/api/v1/orgs/" + e.f.org.ID + "/teams/" + team.ID + suffix
		}
	}
	member := func(e *matrixEnv, team *db.Team) string {
		return "/api/v1/orgs/" + e.f.org.ID + "/teams/" + team.ID + "/members/" + e.filler(team)
	}
	teamOnly := func(suffix string) func(e *matrixEnv, team *db.Team) string {
		return func(_ *matrixEnv, team *db.Team) string { return "/api/v1/teams/" + team.ID + suffix }
	}
	// The policy is stored first so an allowed DELETE finds something to remove.
	policyToDelete := func(e *matrixEnv, team *db.Team) string {
		status, _ := doJSONBody(e.t, e.f.app, "PUT", "/api/v1/teams/"+team.ID+"/pii-policy", e.f.sysAdmin, map[string]any{"enabled": true})
		if status != http.StatusOK {
			e.t.Fatalf("store the team policy: status %d", status)
		}
		return "/api/v1/teams/" + team.ID + "/pii-policy"
	}
	return []teamRoute{
		{name: "PATCH team", method: "PATCH", path: orgTeam(""), body: map[string]any{"name": "Renamed"}, ok: 200},
		{name: "POST members", method: "POST", path: orgTeam("/members"), ok: 201, bodyFn: func(e *matrixEnv, _ *db.Team) any {
			return map[string]any{"user_id": e.newOrgUser().ID, "role": "member"}
		}},
		{name: "GET members", method: "GET", path: orgTeam("/members"), ok: 200},
		{name: "PATCH member", method: "PATCH", path: member, body: map[string]any{"role": "member"}, ok: 200},
		{name: "PATCH member promote", method: "PATCH", path: member, body: map[string]any{"role": "team_admin"}, ok: 200},
		{name: "DELETE member", method: "DELETE", path: member, ok: 204},
		{name: "GET model-access", method: "GET", path: orgTeam("/model-access"), ok: 200},
		{name: "PUT model-access", method: "PUT", path: orgTeam("/model-access"), body: map[string]any{"models": []string{}}, ok: 200},
		{name: "GET mcp-access", method: "GET", path: orgTeam("/mcp-access"), ok: 200},
		{name: "PUT mcp-access", method: "PUT", path: orgTeam("/mcp-access"), body: map[string]any{"servers": []string{}}, ok: 200},
		{name: "POST mcp-servers", method: "POST", path: orgTeam("/mcp-servers"), ok: 201, bodyFn: func(e *matrixEnv, _ *db.Team) any {
			e.nextID++
			return map[string]any{
				"name": fmt.Sprintf("Matrix %d", e.nextID), "alias": fmt.Sprintf("matrix-%d", e.nextID),
				"url": "https://mcp.example.com/mcp", "auth_type": "none",
			}
		}},
		{name: "GET mcp-servers", method: "GET", path: orgTeam("/mcp-servers"), ok: 200, memberReads: true},
		{name: "GET pii-policy", method: "GET", path: teamOnly("/pii-policy"), ok: 200},
		{name: "PUT pii-policy", method: "PUT", path: teamOnly("/pii-policy"), body: map[string]any{"enabled": true}, ok: 200},
		{name: "DELETE pii-policy", method: "DELETE", path: policyToDelete, ok: 204, adminOnlyOrg: true},
		{name: "GET pii-policy effective", method: "GET", path: teamOnly("/pii-policy/effective"), ok: 200, memberReads: true},
		{name: "GET pii stats", method: "GET", path: teamOnly("/pii/stats"), ok: 200},
	}
}

// Standing of a person in a team, for the expected outcomes.
const (
	standingAdmin  = "admin"
	standingMember = "member"
	standingNone   = "none"
)

// gradeFor is the expected outcome of route r for a person with the given
// standing in the target team.
func gradeFor(r teamRoute, standing string) string {
	switch standing {
	case standingAdmin:
		if r.adminOnlyOrg {
			return outcomeForbidden
		}
		return outcomeAllowed
	case standingMember:
		if r.memberReads {
			return outcomeAllowed
		}
		return outcomeForbidden
	default:
		return outcomeHidden
	}
}

// TestTeamRoleMatrix grades every team-scoped route for every kind of caller.
// X is the team the per-team admin administers, Y another team of the same org.
func TestTeamRoleMatrix(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "role-matrix", true, false)
	teamX, teamY := f.team, f.team2
	env := &matrixEnv{f: f, t: t}

	mkUser := func(email, orgRole string) *db.User {
		u := mustCreateUser(t, f.database, email, email)
		mustCreateOrgMembership(t, f.database, f.org.ID, u.ID, orgRole)
		return u
	}
	adminX := mkUser("matrix-admin-x@example.com", auth.RoleMember)
	mustCreateTeamMembership(t, f.database, teamX.ID, adminX.ID, auth.RoleTeamAdmin)
	memberX := mkUser("matrix-member-x@example.com", auth.RoleMember)
	mustCreateTeamMembership(t, f.database, teamX.ID, memberX.ID, auth.RoleMember)
	outsider := mkUser("matrix-outsider@example.com", auth.RoleMember)
	// A user the 0037 migration promoted: team admin in the teams it was in,
	// later added to team Y as a plain member.
	promoted := mkUser("matrix-promoted@example.com", auth.RoleMember)
	mustCreateTeamMembership(t, f.database, teamX.ID, promoted.ID, auth.RoleTeamAdmin)
	mustCreateTeamMembership(t, f.database, teamY.ID, promoted.ID, auth.RoleMember)
	// A person who administers both teams, with keys bound to one team or none.
	dual := mkUser("matrix-dual@example.com", auth.RoleMember)
	mustCreateTeamMembership(t, f.database, teamX.ID, dual.ID, auth.RoleTeamAdmin)
	mustCreateTeamMembership(t, f.database, teamY.ID, dual.ID, auth.RoleTeamAdmin)

	// The routes reload the key cache, which drops cache-only keys, so every
	// request mints its own. Person keys carry the post-migration org role.
	person := func(userID, boundTeam string, keyType string) func() string {
		return func() string {
			return addTestKeyInfo(t, f.keyCache, auth.KeyInfo{
				KeyType: keyType, Role: auth.RoleMember, ID: "matrix-" + userID + boundTeam, OrgID: f.org.ID, UserID: userID, TeamID: boundTeam,
			})
		}
	}
	user := func(userID string) func() string { return person(userID, "", keygen.KeyTypeSession) }
	machine := func(ki auth.KeyInfo) func() string {
		ki.OrgID = f.org.ID
		return func() string { return addTestKeyInfo(t, f.keyCache, ki) }
	}
	orgAdmin := machine(auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, ID: "matrix-oa"})
	teamKey := machine(auth.KeyInfo{KeyType: keygen.KeyTypeTeam, Role: auth.RoleTeamAdmin, ID: "matrix-team-key", TeamID: teamX.ID})
	teamSA := machine(auth.KeyInfo{KeyType: keygen.KeyTypeSA, Role: auth.RoleTeamAdmin, ID: "matrix-team-sa", TeamID: teamX.ID, ServiceAccountID: "sa-team"})
	orgSA := machine(auth.KeyInfo{KeyType: keygen.KeyTypeSA, Role: auth.RoleOrgAdmin, ID: "matrix-org-sa", ServiceAccountID: "sa-org"})

	type caller struct {
		name  string
		token func() string
		// want grades the route on team X and team Y.
		want func(r teamRoute) (onX, onY string)
	}
	allowedEverywhere := func(teamRoute) (string, string) { return outcomeAllowed, outcomeAllowed }
	byStanding := func(x, y string) func(teamRoute) (string, string) {
		return func(r teamRoute) (string, string) { return gradeFor(r, x), gradeFor(r, y) }
	}
	hiddenEverywhere := func(teamRoute) (string, string) { return outcomeHidden, outcomeHidden }
	callers := []caller{
		{"system admin", func() string { return f.sysAdmin }, allowedEverywhere},
		{"org admin", orgAdmin, allowedEverywhere},
		{"org-level service account", orgSA, allowedEverywhere},
		{"team admin of X", user(adminX.ID), byStanding(standingAdmin, standingNone)},
		{"plain member of X", user(memberX.ID), byStanding(standingMember, standingNone)},
		{"migrated admin of X, member of Y", user(promoted.ID), byStanding(standingAdmin, standingMember)},
		{"admin of X and Y, session key", user(dual.ID), byStanding(standingAdmin, standingAdmin)},
		{"admin of X and Y, user key bound to X", person(dual.ID, teamX.ID, keygen.KeyTypeUser), byStanding(standingAdmin, standingMember)},
		{"admin of X and Y, user key bound to Y", person(dual.ID, teamY.ID, keygen.KeyTypeUser), byStanding(standingMember, standingAdmin)},
		{"team key of X", teamKey, hiddenEverywhere},
		{"team service account of X", teamSA, hiddenEverywhere},
		{"user outside every team", user(outsider.ID), hiddenEverywhere},
	}

	for _, c := range callers {
		for _, r := range teamRoutes() {
			wantX, wantY := c.want(r)
			for _, tc := range []struct {
				label string
				team  *db.Team
				want  string
			}{{"X", teamX, wantX}, {"Y", teamY, wantY}} {
				path := r.path(env, tc.team)
				body := r.body
				if r.bodyFn != nil {
					body = r.bodyFn(env, tc.team)
				}
				status, raw := doJSONBody(t, f.app, r.method, path, c.token(), body)
				if got := teamOutcome(status, string(raw), r.ok); got != tc.want {
					t.Errorf("%s: %s on %s = %s (status %d, %s), want %s", c.name, r.name, tc.label, got, status, raw, tc.want)
				}
			}
		}
	}
}

// TestOrgSSODefaultRole_RetiredTeamAdmin checks that the org SSO default role
// no longer accepts the retired org-level team_admin role.
func TestOrgSSODefaultRole_RetiredTeamAdmin(t *testing.T) {
	t.Parallel()
	app, database, keyCache := setupTestApp(t, "file:TestOrgSSODefaultRole?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "SSO Org", "sso-role-org")
	key := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)

	status, raw := doJSONBody(t, app, "PUT", "/api/v1/orgs/"+org.ID+"/sso", key, map[string]any{"default_role": "team_admin"})
	if status != http.StatusBadRequest || !strings.Contains(string(raw), "default_role") {
		t.Errorf("team_admin default role: status = %d, body %s, want 400 naming default_role", status, raw)
	}
}
