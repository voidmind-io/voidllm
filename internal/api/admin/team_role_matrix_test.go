package admin_test

import (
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

// missingMembers is a membership ID that exists nowhere, so allowed callers
// end in "membership not found" and nothing is changed.
const missingMembers = "missing-id-1"

// teamOutcome grades a response of a team-scoped route. Only the authorization
// verdict matters: any status other than 403 and the "team not found" 404 means
// the handler accepted the caller, whatever it then did with the request.
func teamOutcome(status int, raw string) string {
	switch {
	case status == http.StatusForbidden:
		return outcomeForbidden
	case status == http.StatusNotFound && strings.Contains(raw, "team not found"):
		return outcomeHidden
	default:
		return outcomeAllowed
	}
}

// teamRoute is one team-scoped route the matrix covers.
type teamRoute struct {
	name   string
	method string
	path   func(f *piiFixture, team *db.Team) string
	body   any
	// memberReads is true for read routes a plain team member may use.
	memberReads bool
	// adminOnlyOrg is true when a team admin is refused by an extra rule that
	// needs an org admin (removing a team PII policy loosens it).
	adminOnlyOrg bool
}

func teamRoutes() []teamRoute {
	orgTeam := func(suffix string) func(f *piiFixture, team *db.Team) string {
		return func(f *piiFixture, team *db.Team) string {
			return "/api/v1/orgs/" + f.org.ID + "/teams/" + team.ID + suffix
		}
	}
	teamOnly := func(suffix string) func(f *piiFixture, team *db.Team) string {
		return func(_ *piiFixture, team *db.Team) string { return "/api/v1/teams/" + team.ID + suffix }
	}
	return []teamRoute{
		{name: "PATCH team", method: "PATCH", path: orgTeam(""), body: map[string]any{"name": "Renamed"}},
		{name: "POST members", method: "POST", path: orgTeam("/members"), body: map[string]any{"user_id": "nobody", "role": "member"}},
		{name: "GET members", method: "GET", path: orgTeam("/members")},
		{name: "PATCH member", method: "PATCH", path: orgTeam("/members/" + missingMembers), body: map[string]any{"role": "member"}},
		{name: "DELETE member", method: "DELETE", path: orgTeam("/members/" + missingMembers)},
		{name: "GET model-access", method: "GET", path: orgTeam("/model-access")},
		{name: "PUT model-access", method: "PUT", path: orgTeam("/model-access"), body: map[string]any{"models": []string{}}},
		{name: "GET mcp-access", method: "GET", path: orgTeam("/mcp-access")},
		{name: "PUT mcp-access", method: "PUT", path: orgTeam("/mcp-access"), body: map[string]any{"servers": []string{}}},
		{name: "POST mcp-servers", method: "POST", path: orgTeam("/mcp-servers"), body: map[string]any{}},
		{name: "GET mcp-servers", method: "GET", path: orgTeam("/mcp-servers"), memberReads: true},
		{name: "GET pii-policy", method: "GET", path: teamOnly("/pii-policy")},
		{name: "PUT pii-policy", method: "PUT", path: teamOnly("/pii-policy"), body: map[string]any{"enabled": true}},
		{name: "DELETE pii-policy", method: "DELETE", path: teamOnly("/pii-policy"), adminOnlyOrg: true},
		{name: "GET pii-policy effective", method: "GET", path: teamOnly("/pii-policy/effective"), memberReads: true},
		{name: "GET pii stats", method: "GET", path: teamOnly("/pii/stats")},
	}
}

// TestTeamRoleMatrix grades every team-scoped route for every kind of caller.
// X is the team the per-team admin administers, Y another team of the same org.
func TestTeamRoleMatrix(t *testing.T) {
	t.Parallel()
	f := newPIIFixture(t, "role-matrix", true, false)
	teamX, teamY := f.team, f.team2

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

	// The routes reload the key cache, which drops cache-only keys, so every
	// request mints its own.
	user := func(userID string) func() string {
		return func() string {
			return addTestKeyInfo(t, f.keyCache, auth.KeyInfo{
				KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "matrix-" + userID, OrgID: f.org.ID, UserID: userID,
			})
		}
	}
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
	callers := []caller{
		{"system admin", func() string { return f.sysAdmin }, allowedEverywhere},
		{"org admin", orgAdmin, allowedEverywhere},
		{"org-level service account", orgSA, allowedEverywhere},
		{"team admin of X", user(adminX.ID), func(r teamRoute) (string, string) {
			if r.adminOnlyOrg {
				return outcomeForbidden, outcomeHidden
			}
			return outcomeAllowed, outcomeHidden
		}},
		{"plain member of X", user(memberX.ID), func(r teamRoute) (string, string) {
			if r.memberReads {
				return outcomeAllowed, outcomeHidden
			}
			return outcomeForbidden, outcomeHidden
		}},
		{"migrated admin of X, member of Y", user(promoted.ID), func(r teamRoute) (string, string) {
			onY := outcomeForbidden
			if r.memberReads {
				onY = outcomeAllowed
			}
			if r.adminOnlyOrg {
				return outcomeForbidden, onY
			}
			return outcomeAllowed, onY
		}},
		{"team key of X", teamKey, func(teamRoute) (string, string) { return outcomeHidden, outcomeHidden }},
		{"team service account of X", teamSA, func(teamRoute) (string, string) { return outcomeHidden, outcomeHidden }},
		{"user outside every team", user(outsider.ID), func(teamRoute) (string, string) { return outcomeHidden, outcomeHidden }},
	}

	for _, c := range callers {
		for _, r := range teamRoutes() {
			wantX, wantY := c.want(r)
			for _, tc := range []struct {
				label string
				team  *db.Team
				want  string
			}{{"X", teamX, wantX}, {"Y", teamY, wantY}} {
				status, raw := doJSONBody(t, f.app, r.method, r.path(f, tc.team), c.token(), r.body)
				if got := teamOutcome(status, string(raw)); got != tc.want {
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
