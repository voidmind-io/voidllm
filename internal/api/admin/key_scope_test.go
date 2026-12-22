package admin_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// keyScopeWorld is the fixture for the key scope matrix: one org with two
// teams, a caller user A, another member B and one key of every relevant kind.
type keyScopeWorld struct {
	app      *fiber.App
	database *db.DB
	org      *db.Org
	team     *db.Team
	callers  map[string]string // caller name -> plaintext key
	targets  map[string]*db.APIKey
}

func newKeyScopeWorld(t *testing.T, name string) *keyScopeWorld {
	t.Helper()
	app, database, keyCache := setupTestApp(t, "file:KeyScope_"+name+"?mode=memory&cache=private")

	org := mustCreateOrg(t, database, "O", "ks-org-"+name)
	team := mustCreateTeam(t, database, org.ID, "T", "ks-team-"+name)
	otherTeam := mustCreateTeam(t, database, org.ID, "T2", "ks-team2-"+name)
	a := mustCreateUser(t, database, "ks-a-"+name+"@example.com", "A")
	b := mustCreateUser(t, database, "ks-b-"+name+"@example.com", "B")
	admin := mustCreateUser(t, database, "ks-admin-"+name+"@example.com", "Admin")
	mustCreateMembership(t, database, org.ID, a.ID, auth.RoleMember)
	mustCreateMembership(t, database, org.ID, b.ID, auth.RoleMember)
	mustCreateMembership(t, database, org.ID, admin.ID, auth.RoleOrgAdmin)
	mustCreateTeamMembership(t, database, team.ID, a.ID, auth.RoleTeamAdmin)
	mustCreateTeamMembership(t, database, team.ID, b.ID, auth.RoleMember)
	// Plain team member: the team_admin role of the cached key is irrelevant,
	// only the team_memberships role of the user counts.
	m := mustCreateUser(t, database, "ks-m-"+name+"@example.com", "M")
	mustCreateMembership(t, database, org.ID, m.ID, auth.RoleMember)
	mustCreateTeamMembership(t, database, team.ID, m.ID, auth.RoleMember)

	sa := mustCreateServiceAccountHTTP(t, database, org.ID, admin.ID, "TeamSA", &team.ID)

	w := &keyScopeWorld{
		app: app, database: database, org: org, team: team,
		callers: map[string]string{
			"team_key": addTestKeyInfo(t, keyCache, auth.KeyInfo{
				KeyType: keygen.KeyTypeTeam, Role: auth.RoleTeamAdmin, OrgID: org.ID, TeamID: team.ID,
			}),
			"team_sa_key": addTestKeyInfo(t, keyCache, auth.KeyInfo{
				KeyType: keygen.KeyTypeSA, Role: auth.RoleTeamAdmin, OrgID: org.ID, TeamID: team.ID, ServiceAccountID: sa.ID,
			}),
			"team_admin_user_key": addTestKeyInfo(t, keyCache, auth.KeyInfo{
				KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: org.ID, TeamID: team.ID, UserID: a.ID,
			}),
			"team_admin_session_key": addTestKeyInfo(t, keyCache, auth.KeyInfo{
				KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, OrgID: org.ID, UserID: a.ID,
			}),
			"member_user_key": addTestKeyInfo(t, keyCache, auth.KeyInfo{
				KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, OrgID: org.ID, TeamID: team.ID, UserID: m.ID,
			}),
			"org_admin": addTestKeyInfo(t, keyCache, auth.KeyInfo{
				KeyType: keygen.KeyTypeUser, Role: auth.RoleOrgAdmin, OrgID: org.ID, UserID: admin.ID,
			}),
		},
	}
	w.targets = map[string]*db.APIKey{
		"own":        mustCreateAPIKeyDirect(t, database, org.ID, &team.ID, &a.ID, a.ID, 0),
		"other_user": mustCreateAPIKeyDirect(t, database, org.ID, &team.ID, &b.ID, b.ID, 0),
		"team_key":   mustCreateTeamKeyDirect(t, database, org.ID, team.ID, admin.ID, 0),
		"other_team": mustCreateTeamKeyDirect(t, database, org.ID, otherTeam.ID, admin.ID, 0),
		// Personal key of the plain team member m, who is the member_user_key caller.
		"member_own": mustCreateAPIKeyDirect(t, database, org.ID, &team.ID, &m.ID, m.ID, 0),
	}
	return w
}

// keyScopeVisible is the expected visibility matrix for get, update, rotate and
// delete: a key outside it answers 404 to every operation.
var keyScopeVisible = map[string]map[string]bool{
	"team_key":               {"team_key": true},
	"team_sa_key":            {"team_key": true},
	"team_admin_user_key":    {"own": true, "team_key": true},
	"team_admin_session_key": {"own": true, "team_key": true},
	"member_user_key":        {"member_own": true},
	"org_admin":              {"own": true, "other_user": true, "team_key": true, "other_team": true, "member_own": true},
}

func (w *keyScopeWorld) do(t *testing.T, method, url, key string, body any) (int, string) {
	t.Helper()
	var rdr io.Reader = strings.NewReader("")
	if body != nil {
		rdr = bodyJSON(t, body)
	}
	req := httptest.NewRequest(method, url, rdr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := w.app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, string(b)
}

var keyScopeCallerNames = []string{"team_key", "team_sa_key", "team_admin_user_key", "team_admin_session_key", "member_user_key", "org_admin"}
var keyScopeTargetNames = []string{"own", "other_user", "team_key", "other_team", "member_own"}

// keyScopeOwnTarget is the target key each caller owns, the only one a caller
// below org_admin may delete.
func keyScopeOwnTarget(caller string) string {
	if caller == "member_user_key" {
		return "member_own"
	}
	return "own"
}

func TestKeyScopeMatrix_GetUpdate(t *testing.T) {
	t.Parallel()
	for _, caller := range keyScopeCallerNames {
		for _, target := range keyScopeTargetNames {
			t.Run(caller+"/"+target, func(t *testing.T) {
				t.Parallel()
				w := newKeyScopeWorld(t, fmt.Sprintf("gu_%s_%s", caller, target))
				key := w.targets[target]
				visible := keyScopeVisible[caller][target]

				status, body := w.do(t, "GET", keyItemURL(w.org.ID, key.ID), w.callers[caller], nil)
				if visible && status != http.StatusOK || !visible && status != http.StatusNotFound {
					t.Errorf("GET status = %d, want visible=%v; body: %s", status, visible, body)
				}

				status, body = w.do(t, "PATCH", keyItemURL(w.org.ID, key.ID), w.callers[caller], map[string]any{"name": "renamed"})
				if visible && status != http.StatusOK || !visible && status != http.StatusNotFound {
					t.Errorf("PATCH status = %d, want visible=%v; body: %s", status, visible, body)
				}

				got, err := w.database.GetAPIKey(context.Background(), key.ID)
				if err != nil {
					t.Fatalf("reload key: %v", err)
				}
				if renamed := got.Name == "renamed"; renamed != visible {
					t.Errorf("name changed = %v, want %v", renamed, visible)
				}
			})
		}
	}
}

func TestKeyScopeMatrix_ListAndSummary(t *testing.T) {
	t.Parallel()
	for _, caller := range keyScopeCallerNames {
		t.Run(caller, func(t *testing.T) {
			t.Parallel()
			w := newKeyScopeWorld(t, "ls_"+caller)

			status, body := w.do(t, "GET", keysURL(w.org.ID)+"?summary=true", w.callers[caller], nil)
			if status != http.StatusOK {
				t.Fatalf("status = %d; body: %s", status, body)
			}
			var got struct {
				Data []struct {
					ID string `json:"id"`
				} `json:"data"`
				Summary struct {
					Total int `json:"total"`
				} `json:"summary"`
			}
			decodeBody(t, strings.NewReader(body), &got)

			ids := map[string]bool{}
			for _, k := range got.Data {
				ids[k.ID] = true
			}
			wantTotal := 0
			for _, target := range keyScopeTargetNames {
				// The list is team-scoped for team callers, so a target is listed when
				// it is visible and belongs to the team (or the caller is org_admin).
				want := keyScopeVisible[caller][target]
				if ids[w.targets[target].ID] != want {
					t.Errorf("target %s listed = %v, want %v", target, ids[w.targets[target].ID], want)
				}
				if want {
					wantTotal++
				}
			}
			if got.Summary.Total != wantTotal {
				t.Errorf("summary total = %d, want %d (must match the list scope)", got.Summary.Total, wantTotal)
			}
		})
	}
}

func TestKeyScopeMatrix_RotateDelete(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"rotate", "delete"} {
		for _, caller := range keyScopeCallerNames {
			for _, target := range keyScopeTargetNames {
				t.Run(op+"/"+caller+"/"+target, func(t *testing.T) {
					t.Parallel()
					w := newKeyScopeWorld(t, fmt.Sprintf("rd_%s_%s_%s", op, caller, target))
					key := w.targets[target]
					visible := keyScopeVisible[caller][target]
					allowed := visible
					if op == "delete" && caller != "org_admin" {
						// Deletion below org_admin is limited to keys the caller owns.
						allowed = target == keyScopeOwnTarget(caller) && visible
					}

					var status int
					var body string
					if op == "rotate" {
						status, body = w.do(t, "POST", rotateKeyURL(w.org.ID, key.ID), w.callers[caller], nil)
					} else {
						status, body = w.do(t, "DELETE", keyItemURL(w.org.ID, key.ID), w.callers[caller], nil)
					}
					ok := status >= 200 && status < 300
					if ok != allowed {
						t.Errorf("%s status = %d, want allowed=%v; body: %s", op, status, allowed, body)
					}
					switch {
					case allowed:
					case !visible && status != http.StatusNotFound:
						t.Errorf("%s of an invisible key: status = %d, want 404", op, status)
					case visible && status != http.StatusForbidden:
						t.Errorf("%s of a visible, non-deletable key: status = %d, want 403", op, status)
					}
					if !allowed {
						got, err := w.database.GetAPIKey(context.Background(), key.ID)
						if err != nil || got.DeletedAt != nil || got.ExpiresAt != nil {
							t.Errorf("denied %s changed the key: err=%v key=%+v", op, err, got)
						}
					}
				})
			}
		}
	}
}

// TestUpdateAPIKey_TeamKeyCannotRevokeUserKey is the direct regression: a team
// key PATCHing another user's team-scoped key gets 404 and the row is unchanged.
func TestUpdateAPIKey_TeamKeyCannotRevokeUserKey(t *testing.T) {
	t.Parallel()
	w := newKeyScopeWorld(t, "revoke")
	target := w.targets["other_user"]

	status, body := w.do(t, "PATCH", keyItemURL(w.org.ID, target.ID), w.callers["team_key"],
		map[string]any{"name": "pwned", "expires_at": "2000-01-01T00:00:00Z"})
	if status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body: %s", status, body)
	}
	got, err := w.database.GetAPIKey(context.Background(), target.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Name != target.Name || got.ExpiresAt != nil || got.UpdatedAt != target.UpdatedAt {
		t.Errorf("key changed: before=%+v after=%+v", target, got)
	}
}
