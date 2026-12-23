package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// TestMCPServerURLs_FullOnlyForEditors is the role matrix of who receives the
// configured URLs of a server in full.
func TestMCPServerURLs_FullOnlyForEditors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	app, database, keyCache := setupTestApp(t, "file:TestMCPServerURLs_FullOnlyForEditors?mode=memory&cache=private")
	org := mustCreateTestOrg(t, database, "url-visibility")
	teamA := mustCreateTeam(t, database, org.ID, "a", "url-a")
	teamB := mustCreateTeam(t, database, org.ID, "b", "url-b")

	user := func(name, orgRole, teamID, teamRole string) string {
		u := mustCreateUserWithPassword(t, database, name+"@example.com", name, "password-123456")
		mustCreateOrgMembership(t, database, org.ID, u.ID, orgRole)
		if teamID != "" {
			if _, err := database.CreateTeamMembership(ctx, db.CreateTeamMembershipParams{
				TeamID: teamID, UserID: u.ID, Role: teamRole}); err != nil {
				t.Fatalf("team membership: %v", err)
			}
		}
		return u.ID
	}
	key := func(info auth.KeyInfo, keyType string) string {
		plaintext, err := keygen.Generate(keyType)
		if err != nil {
			t.Fatalf("generate key: %v", err)
		}
		info.ID, info.KeyType, info.OrgID = "key-"+info.Name, keyType, org.ID
		keyCache.Set(keygen.Hash(plaintext, testHMACSecret), info)
		return plaintext
	}
	person := func(name, role, userID string) string {
		return key(auth.KeyInfo{Name: name, Role: role, UserID: userID}, keygen.KeyTypeSession)
	}

	ownerID := user("owner", auth.RoleMember, "", "")
	create := func(alias string, orgID, teamID, ownerUserID *string) string {
		s, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
			Name: alias, Alias: alias, AuthType: "oauth",
			URL:           "https://" + alias + ".example/secretpath?k=secret",
			OAuthTokenURL: "https://" + alias + "-token.example/secretpath",
			OAuthIssuer:   "https://" + alias + "-issuer.example/secretpath",
			OAuthResource: "https://" + alias + ".example/secretpath?k=secret",
			OrgID:         orgID, TeamID: teamID, OwnerUserID: ownerUserID,
		})
		if err != nil {
			t.Fatalf("create server %s: %v", alias, err)
		}
		return s.ID
	}
	ids := map[string]string{
		"global":   create("global", nil, nil, nil),
		"org":      create("org", &org.ID, nil, nil),
		"team":     create("team", &org.ID, &teamA.ID, nil),
		"personal": create("personal", &org.ID, nil, &ownerID),
	}

	callers := []struct {
		name     string
		key      string
		full     []string
		teamList string // the team whose list the caller may read
	}{
		{name: "system admin", full: []string{"global", "org", "team"}, teamList: teamA.ID,
			key: person("sys", auth.RoleSystemAdmin, user("sys", auth.RoleOrgAdmin, "", ""))},
		{name: "org admin", full: []string{"org", "team"}, teamList: teamA.ID,
			key: person("orgadmin", auth.RoleOrgAdmin, user("orgadmin", auth.RoleOrgAdmin, "", ""))},
		{name: "team admin", full: []string{"team"}, teamList: teamA.ID,
			key: person("teamadmin", auth.RoleMember, user("teamadmin", auth.RoleMember, teamA.ID, auth.RoleTeamAdmin))},
		{name: "other team admin", teamList: teamB.ID,
			key: person("otheradmin", auth.RoleMember, user("otheradmin", auth.RoleMember, teamB.ID, auth.RoleTeamAdmin))},
		{name: "member", teamList: teamA.ID,
			key: person("member", auth.RoleMember, user("member", auth.RoleMember, teamA.ID, auth.RoleMember))},
		{name: "owner", full: []string{"personal"}, key: person("owner", auth.RoleMember, ownerID)},
		// A team key cannot list its team; it reads the server by id.
		{name: "team key", full: []string{"team"},
			key: key(auth.KeyInfo{Name: "machine", Role: auth.RoleTeamAdmin, TeamID: teamA.ID}, keygen.KeyTypeTeam)},
	}

	get := func(path, key string) (int, []byte) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close() //nolint:errcheck // test response
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return resp.StatusCode, body
	}

	type server struct {
		Alias         string `json:"alias"`
		URL           string `json:"url"`
		OAuthTokenURL string `json:"oauth_token_url"`
		OAuthIssuer   string `json:"oauth_issuer"`
		OAuthResource string `json:"oauth_resource"`
	}

	for _, caller := range callers {
		full := map[string]bool{}
		for _, alias := range caller.full {
			full[alias] = true
		}
		check := func(where string, s server) {
			suffix, query := "", ""
			if full[s.Alias] {
				suffix, query = "/secretpath", "?k=secret"
			}
			want := server{
				Alias:         s.Alias,
				URL:           "https://" + s.Alias + ".example" + suffix + query,
				OAuthTokenURL: "https://" + s.Alias + "-token.example" + suffix,
				OAuthIssuer:   "https://" + s.Alias + "-issuer.example" + suffix,
				OAuthResource: "https://" + s.Alias + ".example" + suffix + query,
			}
			if s != want {
				t.Errorf("%s, %s: got %+v, want %+v", caller.name, where, s, want)
			}
		}

		lists := []string{"/orgs/" + org.ID + "/mcp-servers"}
		if caller.teamList != "" {
			lists = append(lists, "/orgs/"+org.ID+"/teams/"+caller.teamList+"/mcp-servers")
		}
		seen := map[string]bool{}
		for _, path := range lists {
			status, body := get(path, caller.key)
			if status != http.StatusOK {
				t.Errorf("%s: GET %s = %d: %s", caller.name, path, status, body)
				continue
			}
			var servers []server
			if err := json.Unmarshal(body, &servers); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
			for _, s := range servers {
				seen[s.Alias] = true
				check(path, s)
			}
		}
		for _, alias := range caller.full {
			if !seen[alias] && (alias != "team" || caller.teamList != "") {
				t.Errorf("%s: no list contains %s", caller.name, alias)
			}
		}

		for alias, id := range ids {
			status, body := get("/mcp-servers/"+id, caller.key)
			if status != http.StatusOK {
				if full[alias] {
					t.Errorf("%s: GET %s = %d: %s", caller.name, alias, status, body)
				}
				continue
			}
			var s server
			if err := json.Unmarshal(body, &s); err != nil {
				t.Fatalf("decode %s: %v", alias, err)
			}
			// Admins read someone else's personal server without any URL.
			if alias == "personal" && !full[alias] {
				if s.URL != "" {
					t.Errorf("%s: personal server has url %q", caller.name, s.URL)
				}
				continue
			}
			check("get "+alias, s)
		}
	}
}
