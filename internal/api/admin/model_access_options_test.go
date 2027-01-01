package admin_test

import (
	"context"
	"io"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// testPatternName is the pattern entry the options tests add to the registry.
const testPatternName = "mistral-*"

func orgModelOptionsURL(orgID string) string {
	return orgModelAccessURL(orgID) + "/options"
}

func teamModelOptionsURL(orgID, teamID string) string {
	return teamModelAccessURL(orgID, teamID) + "/options"
}

// doModelAccessRequest sends a request and returns the status and, for a 200,
// the decoded body.
func doModelAccessRequest(t *testing.T, app *fiber.App, method, url, key string, body any) (int, map[string]any) {
	t.Helper()

	var reader io.Reader
	if body != nil {
		reader = bodyJSON(t, body)
	}
	req := httptest.NewRequest(method, url, reader)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)

	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()

	var got map[string]any
	if resp.StatusCode == fiber.StatusOK {
		decodeBody(t, resp.Body, &got)
	}
	return resp.StatusCode, got
}

// option is the expected JSON form of one listed model.
func option(name, provider string, isPattern bool) map[string]any {
	return map[string]any{"name": name, "provider": provider, "is_pattern": isPattern}
}

// mustAddTeamPerson creates a user with the given role in the team and returns
// a session key for it.
func (e modelOptionsEnv) mustAddTeamPerson(t *testing.T, org *db.Org, team *db.Team, email, role string) string {
	t.Helper()

	user := mustCreateUser(t, e.database, email, email)
	mustCreateOrgMembership(t, e.database, org.ID, user.ID, auth.RoleMember)
	if _, err := e.database.CreateTeamMembership(context.Background(), db.CreateTeamMembershipParams{
		TeamID: team.ID,
		UserID: user.ID,
		Role:   role,
	}); err != nil {
		t.Fatalf("CreateTeamMembership: %v", err)
	}
	return addTestKeyWithUser(t, e.keyCache, role, org.ID, user.ID)
}

type modelOptionsEnv struct {
	app         *fiber.App
	database    *db.DB
	keyCache    *cache.Cache[string, auth.KeyInfo]
	registry    *proxy.Registry
	org, other  *db.Org
	team        *db.Team
	sibling     *db.Team
	foreignTeam *db.Team
}

func setupModelOptionsEnv(t *testing.T, dsn string) modelOptionsEnv {
	t.Helper()

	app, database, keyCache, registry := setupTestAppExposingRegistry(t, dsn)
	registry.AddModel(proxy.Model{Name: testPatternName, Provider: "vllm", MatchPrefix: true, BaseURL: "http://vllm:8000/v1"})

	env := modelOptionsEnv{app: app, database: database, keyCache: keyCache, registry: registry}
	env.org = mustCreateOrg(t, database, "Options Org", "options-org")
	env.other = mustCreateOrg(t, database, "Other Org", "options-other-org")
	env.team = mustCreateTeam(t, database, env.org.ID, "Team", "options-team")
	env.sibling = mustCreateTeam(t, database, env.org.ID, "Sibling", "options-sibling")
	env.foreignTeam = mustCreateTeam(t, database, env.other.ID, "Foreign", "options-foreign")
	return env
}

func TestModelAccessOptions_Roles(t *testing.T) {
	t.Parallel()

	env := setupModelOptionsEnv(t, "file:TestModelAccessOptions_Roles?mode=memory&cache=private")

	systemAdmin := addTestKey(t, env.keyCache, auth.RoleSystemAdmin, env.other.ID)
	orgAdmin := addTestKey(t, env.keyCache, auth.RoleOrgAdmin, env.org.ID)
	otherOrgAdmin := addTestKey(t, env.keyCache, auth.RoleOrgAdmin, env.other.ID)
	teamAdmin := env.mustAddTeamPerson(t, env.org, env.team, "lead@example.com", auth.RoleTeamAdmin)
	siblingAdmin := env.mustAddTeamPerson(t, env.org, env.sibling, "sibling@example.com", auth.RoleTeamAdmin)
	member := env.mustAddTeamPerson(t, env.org, env.team, "member@example.com", auth.RoleMember)
	foreignAdmin := env.mustAddTeamPerson(t, env.other, env.foreignTeam, "foreign@example.com", auth.RoleTeamAdmin)

	orgURL := orgModelOptionsURL(env.org.ID)
	teamURL := teamModelOptionsURL(env.org.ID, env.team.ID)
	mixedURL := teamModelOptionsURL(env.org.ID, env.foreignTeam.ID)

	tests := []struct {
		name string
		key  string
		url  string
		want int
	}{
		{"org list, system admin", systemAdmin, orgURL, fiber.StatusOK},
		{"org list, org admin", orgAdmin, orgURL, fiber.StatusOK},
		{"org list, team admin", teamAdmin, orgURL, fiber.StatusForbidden},
		{"org list, member", member, orgURL, fiber.StatusForbidden},
		{"org list, other org admin", otherOrgAdmin, orgURL, fiber.StatusForbidden},
		{"team list, system admin", systemAdmin, teamURL, fiber.StatusOK},
		{"team list, org admin", orgAdmin, teamURL, fiber.StatusOK},
		{"team list, team admin", teamAdmin, teamURL, fiber.StatusOK},
		{"team list, admin of another team", siblingAdmin, teamURL, fiber.StatusNotFound},
		{"team list, member", member, teamURL, fiber.StatusForbidden},
		{"team list, other org admin", otherOrgAdmin, teamURL, fiber.StatusForbidden},
		{"foreign team in path, system admin", systemAdmin, mixedURL, fiber.StatusNotFound},
		{"foreign team in path, org admin", orgAdmin, mixedURL, fiber.StatusNotFound},
		{"foreign team in path, team admin", teamAdmin, mixedURL, fiber.StatusNotFound},
		{"foreign team in path, its own admin", foreignAdmin, mixedURL, fiber.StatusForbidden},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			status, _ := doModelAccessRequest(t, env.app, "GET", tc.url, tc.key, nil)
			if status != tc.want {
				t.Errorf("status = %d, want %d", status, tc.want)
			}
		})
	}
}

func TestModelAccessOptions_Content(t *testing.T) {
	t.Parallel()

	claude := option(testConflictModelName, "anthropic", false)
	gpt := option(testModelName, "openai", false)
	mistral := option(testPatternName, "vllm", true)

	tests := []struct {
		name     string
		orgList  []string
		wantOrg  []any
		wantTeam []any
		refused  []string
	}{
		{
			name:     "without org list",
			wantOrg:  []any{claude, gpt, mistral},
			wantTeam: []any{claude, gpt, mistral},
		},
		{
			name:     "org list of one model",
			orgList:  []string{testModelName},
			wantOrg:  []any{claude, gpt, mistral},
			wantTeam: []any{gpt},
			refused:  []string{testConflictModelName, testPatternName},
		},
		{
			name:     "org list with a pattern entry",
			orgList:  []string{testPatternName},
			wantOrg:  []any{claude, gpt, mistral},
			wantTeam: []any{mistral},
			refused:  []string{testConflictModelName, testModelName},
		},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env := setupModelOptionsEnv(t, "file:TestModelAccessOptions_Content_"+string(rune('a'+i))+"?mode=memory&cache=private")
			key := addTestKey(t, env.keyCache, auth.RoleOrgAdmin, env.org.ID)
			if err := env.database.SetOrgModelAccess(context.Background(), env.org.ID, tc.orgList); err != nil {
				t.Fatalf("SetOrgModelAccess: %v", err)
			}

			levels := []struct {
				level, optionsURL, accessURL string
				want                         []any
			}{
				{"org", orgModelOptionsURL(env.org.ID), orgModelAccessURL(env.org.ID), tc.wantOrg},
				{"team", teamModelOptionsURL(env.org.ID, env.team.ID), teamModelAccessURL(env.org.ID, env.team.ID), tc.wantTeam},
			}
			// The team level goes first: saving the org list changes what it offers.
			for _, l := range []int{1, 0} {
				lv := levels[l]
				status, got := doModelAccessRequest(t, env.app, "GET", lv.optionsURL, key, nil)
				if status != fiber.StatusOK {
					t.Fatalf("%s options status = %d, want 200", lv.level, status)
				}
				if want := (map[string]any{"models": lv.want}); !reflect.DeepEqual(got, want) {
					t.Errorf("%s options = %v, want %v", lv.level, got, want)
				}

				names := make([]string, len(lv.want))
				for j, o := range lv.want {
					names[j], _ = o.(map[string]any)["name"].(string)
				}
				if lv.level == "team" {
					for _, name := range tc.refused {
						status, _ := doModelAccessRequest(t, env.app, "PUT", lv.accessURL, key, map[string]any{"models": []string{name}})
						if status != fiber.StatusBadRequest {
							t.Errorf("team PUT of unlisted %q status = %d, want 400", name, status)
						}
					}
				}
				if status, _ := doModelAccessRequest(t, env.app, "PUT", lv.accessURL, key, map[string]any{"models": names}); status != fiber.StatusOK {
					t.Errorf("%s PUT of all listed models status = %d, want 200", lv.level, status)
				}
			}
		})
	}
}

func TestModelAccessOptions_SwitchedOffModelMissing(t *testing.T) {
	t.Parallel()

	env := setupModelOptionsEnv(t, "file:TestModelAccessOptions_SwitchedOff?mode=memory&cache=private")
	key := addTestKey(t, env.keyCache, auth.RoleSystemAdmin, env.org.ID)
	model := mustCreateModelForDeployment(t, env.database, "switched-off")
	env.registry.AddModel(proxy.Model{Name: model.Name, Provider: model.Provider, BaseURL: "http://vllm:8000/v1"})

	status, _ := doModelAccessRequest(t, env.app, "PATCH", "/api/v1/models/"+model.ID+"/deactivate", key, nil)
	if status != fiber.StatusOK {
		t.Fatalf("deactivate status = %d, want 200", status)
	}

	for _, url := range []string{orgModelOptionsURL(env.org.ID), teamModelOptionsURL(env.org.ID, env.team.ID)} {
		status, got := doModelAccessRequest(t, env.app, "GET", url, key, nil)
		if status != fiber.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", url, status)
		}
		models, _ := got["models"].([]any)
		if len(models) != 3 {
			t.Errorf("GET %s = %v, want the 3 active models", url, models)
		}
		for _, m := range models {
			if entry, _ := m.(map[string]any); entry["name"] == model.Name {
				t.Errorf("GET %s lists the switched-off model", url)
			}
		}
	}
}

func TestModelAccessOptions_EmptyIsArray(t *testing.T) {
	t.Parallel()

	env := setupModelOptionsEnv(t, "file:TestModelAccessOptions_Empty?mode=memory&cache=private")
	key := addTestKey(t, env.keyCache, auth.RoleOrgAdmin, env.org.ID)
	for _, name := range []string{testModelName, testConflictModelName, testPatternName} {
		env.registry.RemoveModel(name)
	}

	status, got := doModelAccessRequest(t, env.app, "GET", orgModelOptionsURL(env.org.ID), key, nil)
	if status != fiber.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if want := (map[string]any{"models": []any{}}); !reflect.DeepEqual(got, want) {
		t.Errorf("body = %#v, want an empty array", got)
	}
}

// optionNames returns the listed names of an options endpoint, in order.
func (e modelOptionsEnv) optionNames(t *testing.T, url, key string) []string {
	t.Helper()

	status, got := doModelAccessRequest(t, e.app, "GET", url, key, nil)
	if status != fiber.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", url, status)
	}
	models, _ := got["models"].([]any)
	names := []string{}
	for _, m := range models {
		entry, _ := m.(map[string]any)
		name, _ := entry["name"].(string)
		names = append(names, name)
	}
	return names
}

func TestModelAccessOptions_ConcreteIDs(t *testing.T) {
	t.Parallel()

	entries := []string{testConflictModelName, testModelName, testPatternName}

	tests := []struct {
		name              string
		orgList, teamList []string
		removeEntry       string
		wantOrg, wantTeam []string
	}{
		{
			name:     "id on the org list",
			orgList:  []string{"mistral-large"},
			wantOrg:  []string{testConflictModelName, testModelName, testPatternName, "mistral-large"},
			wantTeam: []string{"mistral-large"},
		},
		{
			name:     "id on the team list without org list",
			teamList: []string{"mistral-small"},
			wantOrg:  entries,
			wantTeam: []string{testConflictModelName, testModelName, testPatternName, "mistral-small"},
		},
		{
			name:     "same id on both lists",
			orgList:  []string{"mistral-large"},
			teamList: []string{"mistral-large"},
			wantOrg:  []string{testConflictModelName, testModelName, testPatternName, "mistral-large"},
			wantTeam: []string{"mistral-large"},
		},
		{
			name:     "entry names are listed once",
			orgList:  []string{testModelName, testPatternName},
			teamList: []string{testModelName, testPatternName, "mistral-small"},
			wantOrg:  entries,
			wantTeam: []string{testModelName, testPatternName, "mistral-small"},
		},
		{
			name:     "alias is not listed",
			orgList:  []string{testModelName, "fast"},
			teamList: []string{"fast"},
			wantOrg:  []string{testConflictModelName, "fast-model", testModelName, testPatternName},
			wantTeam: []string{testModelName},
		},
		{
			name:        "pattern entry switched off",
			orgList:     []string{"mistral-large", testModelName},
			teamList:    []string{"mistral-large"},
			removeEntry: testPatternName,
			wantOrg:     []string{testConflictModelName, testModelName},
			wantTeam:    []string{testModelName},
		},
		{
			name:     "team id the org no longer allows",
			orgList:  []string{testModelName},
			teamList: []string{"mistral-small"},
			wantOrg:  entries,
			wantTeam: []string{testModelName},
		},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			env := setupModelOptionsEnv(t, "file:TestModelAccessOptions_ConcreteIDs_"+string(rune('a'+i))+"?mode=memory&cache=private")
			key := addTestKey(t, env.keyCache, auth.RoleOrgAdmin, env.org.ID)
			if tc.name == "alias is not listed" {
				env.registry.AddModel(proxy.Model{Name: "fast-model", Provider: "vllm", Aliases: []string{"fast"}, BaseURL: "http://vllm:8000/v1"})
			}
			if err := env.database.SetOrgModelAccess(ctx, env.org.ID, tc.orgList); err != nil {
				t.Fatalf("SetOrgModelAccess: %v", err)
			}
			if err := env.database.SetTeamModelAccess(ctx, env.team.ID, tc.teamList); err != nil {
				t.Fatalf("SetTeamModelAccess: %v", err)
			}
			if tc.removeEntry != "" {
				env.registry.RemoveModel(tc.removeEntry)
			}

			if got := env.optionNames(t, orgModelOptionsURL(env.org.ID), key); !reflect.DeepEqual(got, tc.wantOrg) {
				t.Errorf("org options = %v, want %v", got, tc.wantOrg)
			}
			if got := env.optionNames(t, teamModelOptionsURL(env.org.ID, env.team.ID), key); !reflect.DeepEqual(got, tc.wantTeam) {
				t.Errorf("team options = %v, want %v", got, tc.wantTeam)
			}
		})
	}
}

func TestModelAccessOptions_ConcreteIDFields(t *testing.T) {
	t.Parallel()

	env := setupModelOptionsEnv(t, "file:TestModelAccessOptions_ConcreteIDFields?mode=memory&cache=private")
	key := addTestKey(t, env.keyCache, auth.RoleOrgAdmin, env.org.ID)
	if err := env.database.SetOrgModelAccess(context.Background(), env.org.ID, []string{"mistral-large"}); err != nil {
		t.Fatalf("SetOrgModelAccess: %v", err)
	}

	_, got := doModelAccessRequest(t, env.app, "GET", teamModelOptionsURL(env.org.ID, env.team.ID), key, nil)
	if want := (map[string]any{"models": []any{option("mistral-large", "vllm", false)}}); !reflect.DeepEqual(got, want) {
		t.Errorf("body = %v, want %v", got, want)
	}
}

func TestModelAccessOptions_EveryOptionIsAccepted(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := setupModelOptionsEnv(t, "file:TestModelAccessOptions_Accepted?mode=memory&cache=private")
	key := addTestKey(t, env.keyCache, auth.RoleOrgAdmin, env.org.ID)
	if err := env.database.SetOrgModelAccess(ctx, env.org.ID, []string{testModelName, testPatternName, "mistral-large"}); err != nil {
		t.Fatalf("SetOrgModelAccess: %v", err)
	}
	if err := env.database.SetTeamModelAccess(ctx, env.team.ID, []string{"mistral-small", testConflictModelName}); err != nil {
		t.Fatalf("SetTeamModelAccess: %v", err)
	}

	// The team level goes first: saving the org list changes what it offers.
	for _, level := range []struct{ optionsURL, accessURL string }{
		{teamModelOptionsURL(env.org.ID, env.team.ID), teamModelAccessURL(env.org.ID, env.team.ID)},
		{orgModelOptionsURL(env.org.ID), orgModelAccessURL(env.org.ID)},
	} {
		names := env.optionNames(t, level.optionsURL, key)
		if len(names) < 3 {
			t.Fatalf("GET %s = %v, want concrete ids and entries", level.optionsURL, names)
		}
		for _, name := range names {
			if status, _ := doModelAccessRequest(t, env.app, "PUT", level.accessURL, key, map[string]any{"models": []string{name}}); status != fiber.StatusOK {
				t.Errorf("PUT %s of %q status = %d, want 200", level.accessURL, name, status)
			}
			// Restore the list the options were built from.
			if err := env.database.SetTeamModelAccess(ctx, env.team.ID, []string{"mistral-small"}); err != nil {
				t.Fatalf("SetTeamModelAccess: %v", err)
			}
			if err := env.database.SetOrgModelAccess(ctx, env.org.ID, []string{testModelName, testPatternName, "mistral-large"}); err != nil {
				t.Fatalf("SetOrgModelAccess: %v", err)
			}
		}
		if status, _ := doModelAccessRequest(t, env.app, "PUT", level.accessURL, key, map[string]any{"models": names}); status != fiber.StatusOK {
			t.Errorf("PUT %s of %v status = %d, want 200", level.accessURL, names, status)
		}
	}
}
