package admin_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// mcpRecorder is an upstream stand-in that records the Authorization header
// and body of every request it receives.
type mcpRecorder struct {
	mu     sync.Mutex
	auths  []string
	bodies []string
	srv    *httptest.Server
}

func newMCPRecorder(t *testing.T) *mcpRecorder {
	t.Helper()
	r := &mcpRecorder{}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.auths = append(r.auths, req.Header.Get("Authorization"))
		r.bodies = append(r.bodies, string(body))
		r.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

// seen returns a copy of the recorded Authorization headers and bodies.
func (r *mcpRecorder) seen() (auths, bodies []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.auths...), append([]string(nil), r.bodies...)
}

type credBindingFixture struct {
	app       *fiber.App
	database  *db.DB
	org       *db.Org
	team      *db.Team
	orgAdmin  string
	teamAdmin string
	sysAdmin  string
	original  *mcpRecorder
	other     *mcpRecorder
}

func newCredBindingFixture(t *testing.T, dsn string) *credBindingFixture {
	t.Helper()
	database, keyCache, app := setupMCPServersTestAppAllowPrivate(t, dsn)
	org := mustCreateOrg(t, database, "Binding Org", "binding-org")
	team, err := database.CreateTeam(t.Context(), db.CreateTeamParams{OrgID: org.ID, Name: "Binding Team", Slug: "binding-team"})
	if err != nil {
		t.Fatalf("create team: %v", err)
	}
	ta := mustCreateUser(t, database, "binding-ta@example.com", "TA")
	mustCreateMembership(t, database, org.ID, ta.ID, auth.RoleMember)
	mustCreateTeamMembership(t, database, team.ID, ta.ID, auth.RoleTeamAdmin)
	return &credBindingFixture{
		app:       app,
		database:  database,
		org:       org,
		team:      team,
		orgAdmin:  credKey(t, keyCache, auth.KeyInfo{ID: "oa", Role: auth.RoleOrgAdmin, OrgID: org.ID, UserID: "u-oa"}),
		teamAdmin: credKey(t, keyCache, auth.KeyInfo{ID: "ta", Role: auth.RoleMember, OrgID: org.ID, TeamID: team.ID, UserID: ta.ID}),
		sysAdmin:  credKey(t, keyCache, auth.KeyInfo{ID: "sa", Role: auth.RoleSystemAdmin, OrgID: org.ID, UserID: "u-sa"}),
		original:  newMCPRecorder(t),
		other:     newMCPRecorder(t),
	}
}

func credKey(t *testing.T, kc *cache.Cache[string, auth.KeyInfo], ki auth.KeyInfo) string {
	t.Helper()
	plaintext, err := keygen.Generate(keygen.KeyTypeUser)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	ki.KeyType = keygen.KeyTypeUser
	kc.Set(keygen.Hash(plaintext, testHMACSecret), ki)
	return plaintext
}

func (f *credBindingFixture) teamPath() string {
	return "/api/v1/orgs/" + f.org.ID + "/teams/" + f.team.ID + "/mcp-servers"
}

// create posts a server and returns its ID.
func (f *credBindingFixture) create(t *testing.T, path, key string, body map[string]any) string {
	t.Helper()
	resp := mcpServerRequest(t, f.app, http.MethodPost, path, key, body)
	t.Cleanup(func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close response body: %v", err)
		}
	})
	if resp.StatusCode != fiber.StatusCreated {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("create status = %d, want 201; body: %s", resp.StatusCode, raw)
	}
	got := decodeMCPServerResponse(t, resp.Body)
	id, _ := got["id"].(string)
	return id
}

func (f *credBindingFixture) patch(t *testing.T, id, key string, body map[string]any) {
	t.Helper()
	resp := mcpServerRequest(t, f.app, http.MethodPatch, "/api/v1/mcp-servers/"+id, key, body)
	t.Cleanup(func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close response body: %v", err)
		}
	})
	if resp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("patch status = %d, want 200; body: %s", resp.StatusCode, raw)
	}
}

func (f *credBindingFixture) probe(t *testing.T, id, key string) {
	t.Helper()
	resp := mcpServerRequest(t, f.app, http.MethodPost, "/api/v1/mcp-servers/"+id+"/test", key, nil)
	t.Cleanup(func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close response body: %v", err)
		}
	})
	if resp.StatusCode != fiber.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("test status = %d, want 200; body: %s", resp.StatusCode, raw)
	}
}

func (f *credBindingFixture) stored(t *testing.T, id string) *db.MCPServer {
	t.Helper()
	s, err := f.database.GetMCPServer(t.Context(), id)
	if err != nil {
		t.Fatalf("get server: %v", err)
	}
	return s
}

func ptrStr(s string) *string { return &s }

func hasSecret(p *string) bool { return p != nil && *p != "" }

func assertNoCredentialSeen(t *testing.T, r *mcpRecorder, secrets ...string) {
	t.Helper()
	auths, bodies := r.seen()
	for _, a := range auths {
		if a != "" {
			t.Errorf("upstream received Authorization header %q, want none", a)
		}
	}
	for _, b := range bodies {
		for _, s := range secrets {
			if strings.Contains(b, s) {
				t.Errorf("upstream received secret %q in request body", s)
			}
		}
	}
}

func TestMCPCredentialBinding_BearerClearedOnURLChange(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_Bearer?mode=memory&cache=private")

	id := f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
		"name": "Team Bearer", "alias": "team-bearer", "url": f.original.srv.URL,
		"auth_type": "bearer", "auth_token": "bound-token",
	})
	f.probe(t, id, f.teamAdmin)
	if auths, _ := f.original.seen(); len(auths) == 0 || auths[0] != "Bearer bound-token" {
		t.Fatalf("original destination auth = %v, want Bearer bound-token", auths)
	}

	f.patch(t, id, f.teamAdmin, map[string]any{"url": f.other.srv.URL})
	if hasSecret(f.stored(t, id).AuthTokenEnc) {
		t.Fatal("auth token still stored after url change")
	}
	f.probe(t, id, f.teamAdmin)
	assertNoCredentialSeen(t, f.other, "bound-token")
}

func TestMCPCredentialBinding_BearerReplacedWithURLChange(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_BearerNew?mode=memory&cache=private")

	id := f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
		"name": "Team Bearer", "alias": "team-bearer", "url": f.original.srv.URL,
		"auth_type": "bearer", "auth_token": "old-token",
	})
	f.patch(t, id, f.teamAdmin, map[string]any{"url": f.other.srv.URL, "auth_token": "new-token"})
	f.probe(t, id, f.teamAdmin)

	auths, _ := f.other.seen()
	if len(auths) == 0 || auths[0] != "Bearer new-token" {
		t.Fatalf("new destination auth = %v, want Bearer new-token", auths)
	}
}

func TestMCPCredentialBinding_KeptWhenURLUnchanged(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_Kept?mode=memory&cache=private")

	id := f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
		"name": "Team Bearer", "alias": "team-bearer", "url": f.original.srv.URL,
		"auth_type": "bearer", "auth_token": "kept-token",
	})

	f.patch(t, id, f.teamAdmin, map[string]any{"name": "Renamed"})
	if !hasSecret(f.stored(t, id).AuthTokenEnc) {
		t.Fatal("auth token cleared by a name-only update")
	}

	f.patch(t, id, f.teamAdmin, map[string]any{"url": f.original.srv.URL})
	if !hasSecret(f.stored(t, id).AuthTokenEnc) {
		t.Fatal("auth token cleared by an update that repeats the same url")
	}
	f.probe(t, id, f.teamAdmin)
	auths, _ := f.original.seen()
	if len(auths) == 0 || auths[len(auths)-1] != "Bearer kept-token" {
		t.Fatalf("auth after unchanged url = %v, want Bearer kept-token", auths)
	}
}

func TestMCPCredentialBinding_OAuthSecretCleared(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_OAuth?mode=memory&cache=private")

	create := func(alias string) string {
		return f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
			"name": alias, "alias": alias, "url": f.original.srv.URL,
			"auth_type": "oauth", "oauth_token_url": "https://127.0.0.1:1/token",
			"oauth_client_id": "cid", "oauth_client_secret": "client-secret",
		})
	}

	// url change clears the secret and nothing reaches the new destination.
	byURL := create("oauth-url")
	if !hasSecret(f.stored(t, byURL).OAuthClientSecretEnc) {
		t.Fatal("oauth secret not stored after create")
	}
	f.patch(t, byURL, f.teamAdmin, map[string]any{"url": f.other.srv.URL})
	if hasSecret(f.stored(t, byURL).OAuthClientSecretEnc) {
		t.Fatal("oauth secret still stored after url change")
	}
	f.probe(t, byURL, f.teamAdmin)
	assertNoCredentialSeen(t, f.other, "client-secret")

	// token url change clears the secret only.
	byTokenURL := create("oauth-token-url")
	f.patch(t, byTokenURL, f.teamAdmin, map[string]any{"oauth_token_url": "https://127.0.0.1:2/token"})
	if hasSecret(f.stored(t, byTokenURL).OAuthClientSecretEnc) {
		t.Fatal("oauth secret still stored after token url change")
	}

	// same token url keeps it.
	same := create("oauth-same")
	f.patch(t, same, f.teamAdmin, map[string]any{"oauth_token_url": "https://127.0.0.1:1/token", "oauth_client_id": "cid2"})
	if !hasSecret(f.stored(t, same).OAuthClientSecretEnc) {
		t.Fatal("oauth secret cleared although token url is unchanged")
	}

	// token url change with a new secret stores the new secret.
	replaced := create("oauth-replaced")
	f.patch(t, replaced, f.teamAdmin, map[string]any{
		"url": f.original.srv.URL, "oauth_token_url": "https://127.0.0.1:3/token", "oauth_client_secret": "fresh-secret",
	})
	if !hasSecret(f.stored(t, replaced).OAuthClientSecretEnc) {
		t.Fatal("new oauth secret not stored with token url change")
	}
}

func TestMCPCredentialBinding_TokenURLChangeKeepsBearer(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_TokenURLOnly?mode=memory&cache=private")

	id := f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
		"name": "Both", "alias": "both", "url": f.original.srv.URL,
		"auth_type": "oauth", "oauth_token_url": "https://127.0.0.1:1/token",
		"oauth_client_id": "cid", "oauth_client_secret": "client-secret",
	})
	// Give the row a bearer token as well, then move only the token endpoint.
	if _, err := f.database.UpdateMCPServer(t.Context(), id, db.UpdateMCPServerParams{AuthTokenEnc: ptrStr("side-token")}); err != nil {
		t.Fatalf("seed token: %v", err)
	}
	f.patch(t, id, f.teamAdmin, map[string]any{"oauth_token_url": "https://127.0.0.1:9/token"})

	got := f.stored(t, id)
	if hasSecret(got.OAuthClientSecretEnc) {
		t.Error("oauth secret kept after token url change")
	}
	if !hasSecret(got.AuthTokenEnc) {
		t.Error("auth token cleared by a token url change")
	}
}

func TestMCPCredentialBinding_SystemAdminGlobalServer(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_Global?mode=memory&cache=private")

	id := f.create(t, "/api/v1/mcp-servers", f.sysAdmin, map[string]any{
		"name": "Global", "alias": "global-bearer", "url": f.original.srv.URL,
		"auth_type": "bearer", "auth_token": "global-token",
	})

	f.patch(t, id, f.sysAdmin, map[string]any{"name": "Global renamed"})
	if !hasSecret(f.stored(t, id).AuthTokenEnc) {
		t.Fatal("auth token cleared by a name-only update")
	}

	f.patch(t, id, f.sysAdmin, map[string]any{"url": f.other.srv.URL})
	if hasSecret(f.stored(t, id).AuthTokenEnc) {
		t.Fatal("auth token still stored after url change")
	}
	f.probe(t, id, f.sysAdmin)
	assertNoCredentialSeen(t, f.other, "global-token")
}

func TestMCPCredentialBinding_ResponseReportsStoredCredentials(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_Flags?mode=memory&cache=private")

	id := f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
		"name": "Flags", "alias": "flags", "url": f.original.srv.URL,
		"auth_type": "bearer", "auth_token": "flag-token",
	})
	get := func() map[string]any {
		t.Helper()
		resp := mcpServerRequest(t, f.app, http.MethodGet, "/api/v1/mcp-servers/"+id, f.teamAdmin, nil)
		return decodeMCPServerResponse(t, resp.Body)
	}

	got := get()
	if got["has_auth_token"] != true || got["has_oauth_client_secret"] != false {
		t.Fatalf("flags after create = %v/%v, want true/false", got["has_auth_token"], got["has_oauth_client_secret"])
	}
	if _, leaked := got["auth_token"]; leaked {
		t.Fatal("response contains the token value")
	}

	f.patch(t, id, f.teamAdmin, map[string]any{"url": f.other.srv.URL})
	if got := get(); got["has_auth_token"] != false {
		t.Fatalf("has_auth_token after url change = %v, want false", got["has_auth_token"])
	}

	f.patch(t, id, f.teamAdmin, map[string]any{"auth_token": "again", "url": f.other.srv.URL})
	if got := get(); got["has_auth_token"] != true {
		t.Fatalf("has_auth_token after re-entering = %v, want true", got["has_auth_token"])
	}
	f.patch(t, id, f.teamAdmin, map[string]any{"auth_type": "none"})
	if got := get(); got["has_auth_token"] != false {
		t.Fatalf("has_auth_token after auth type none = %v, want false", got["has_auth_token"])
	}
}

// patchStatus sends a PATCH and returns the status code.
func (f *credBindingFixture) patchStatus(t *testing.T, id, key string, body map[string]any) (int, string) {
	t.Helper()
	resp := mcpServerRequest(t, f.app, http.MethodPatch, "/api/v1/mcp-servers/"+id, key, body)
	t.Cleanup(func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close response body: %v", err)
		}
	})
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestMCPCredentialBinding_CredentialUpdateMustCarryDestination(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_Explicit?mode=memory&cache=private")

	bearer := f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
		"name": "B", "alias": "b", "url": f.original.srv.URL, "auth_type": "bearer", "auth_token": "t",
	})
	oauth := f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
		"name": "O", "alias": "o", "url": f.original.srv.URL, "auth_type": "oauth",
		"oauth_token_url": "https://127.0.0.1:1/token", "oauth_client_id": "cid", "oauth_client_secret": "s",
	})

	reject := []struct {
		name string
		id   string
		body map[string]any
	}{
		{"token without url", bearer, map[string]any{"auth_token": "n"}},
		{"secret without url", oauth, map[string]any{"oauth_client_secret": "n", "oauth_token_url": "https://127.0.0.1:1/token"}},
		{"secret without token url", oauth, map[string]any{"oauth_client_secret": "n", "url": f.original.srv.URL}},
		{"token on oauth server", oauth, map[string]any{"auth_token": "n", "url": f.original.srv.URL}},
		{"secret on bearer server", bearer, map[string]any{"oauth_client_secret": "n", "url": f.original.srv.URL, "oauth_token_url": ""}},
	}
	for _, tc := range reject {
		if code, body := f.patchStatus(t, tc.id, f.teamAdmin, tc.body); code != fiber.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400; body: %s", tc.name, code, body)
		}
	}
	if !hasSecret(f.stored(t, bearer).AuthTokenEnc) || !hasSecret(f.stored(t, oauth).OAuthClientSecretEnc) {
		t.Error("a rejected request changed stored credentials")
	}

	// With the destination included (empty token url = discovery) it is accepted.
	f.patch(t, bearer, f.teamAdmin, map[string]any{"auth_token": "n", "url": f.original.srv.URL})
	f.patch(t, oauth, f.teamAdmin, map[string]any{"oauth_client_secret": "n", "url": f.original.srv.URL, "oauth_token_url": ""})
}

func TestMCPCredentialBinding_NoneRejectsCredentials(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_None?mode=memory&cache=private")

	id := f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
		"name": "N", "alias": "n", "url": f.original.srv.URL, "auth_type": "none",
	})
	for _, body := range []map[string]any{
		{"auth_token": "x", "url": f.original.srv.URL},
		{"oauth_client_secret": "x", "url": f.original.srv.URL, "oauth_token_url": ""},
	} {
		if code, resp := f.patchStatus(t, id, f.teamAdmin, body); code != fiber.StatusBadRequest {
			t.Errorf("status = %d, want 400; body: %s", code, resp)
		}
	}
}

func TestMCPCredentialBinding_SwitchToOAuthValidatesTokenURL(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_SwitchOAuth?mode=memory&cache=private")

	id := f.create(t, f.teamPath(), f.orgAdmin, map[string]any{
		"name": "S", "alias": "s", "url": f.original.srv.URL, "auth_type": "none",
	})
	for _, tokenURL := range []string{"http://127.0.0.1:1/token", "ftp://127.0.0.1/token"} {
		code, body := f.patchStatus(t, id, f.teamAdmin, map[string]any{
			"auth_type": "oauth", "url": f.original.srv.URL, "oauth_token_url": tokenURL,
			"oauth_client_id": "cid", "oauth_client_secret": "s",
		})
		if code != fiber.StatusBadRequest {
			t.Errorf("token url %q: status = %d, want 400; body: %s", tokenURL, code, body)
		}
	}
	f.patch(t, id, f.teamAdmin, map[string]any{
		"auth_type": "oauth", "url": f.original.srv.URL, "oauth_token_url": "https://127.0.0.1:1/token",
		"oauth_client_id": "cid", "oauth_client_secret": "s",
	})
}

func TestMCPCredentialBinding_CreateRejectsMismatchedCredentials(t *testing.T) {
	t.Parallel()
	f := newCredBindingFixture(t, "file:TestMCPCredBinding_CreateMismatch?mode=memory&cache=private")

	cases := []map[string]any{
		{"name": "a", "alias": "a1", "url": f.original.srv.URL, "auth_type": "none", "auth_token": "x"},
		{"name": "a", "alias": "a2", "url": f.original.srv.URL, "auth_type": "oauth", "auth_token": "x",
			"oauth_client_id": "c", "oauth_client_secret": "s"},
		{"name": "a", "alias": "a3", "url": f.original.srv.URL, "auth_type": "bearer", "auth_token": "x", "oauth_client_secret": "s"},
		{"name": "a", "alias": "a4", "url": f.original.srv.URL, "auth_type": "none", "oauth_client_secret": "s"},
	}
	for i, body := range cases {
		resp := mcpServerRequest(t, f.app, http.MethodPost, f.teamPath(), f.orgAdmin, body)
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("case %d: status = %d, want 400; body: %s", i, resp.StatusCode, raw)
		}
	}
}
