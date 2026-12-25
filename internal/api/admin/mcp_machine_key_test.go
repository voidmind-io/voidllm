package admin_test

// Tests for what a team key and a service account of a team may do with the
// MCP servers of their team.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// teamMachineKeys returns a team key and a service account key of teamA.
func (f *teamSignInFixture) teamMachineKeys(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"team key":             f.personKey(t, keygen.KeyTypeTeam, auth.RoleTeamAdmin, "", f.teamA.ID),
		"team service account": f.personKey(t, keygen.KeyTypeSA, auth.RoleTeamAdmin, "", f.teamA.ID),
	}
}

// call sends a request and returns the status and body.
func (f *teamSignInFixture) call(t *testing.T, method, path, key string, body any) (int, string) {
	t.Helper()
	resp := mcpServerRequest(t, f.app, method, path, key, body)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp.StatusCode, string(raw)
}

func (f *teamSignInFixture) storedServer(t *testing.T, id string) db.MCPServer {
	t.Helper()
	s, err := f.database.GetMCPServer(context.Background(), id)
	if err != nil {
		t.Fatalf("GetMCPServer: %v", err)
	}
	return *s
}

func (f *teamSignInFixture) blockedTools(t *testing.T, id string) []string {
	t.Helper()
	names, err := f.database.ListBlockedToolNames(context.Background(), id)
	if err != nil {
		t.Fatalf("ListBlockedToolNames: %v", err)
	}
	return names
}

func TestMCPServer_TeamMachineKeyRoutes(t *testing.T) {
	t.Parallel()

	const lifecycle = "cannot delete, activate or deactivate MCP servers"
	tests := []struct {
		name, method, suffix, message string
		inactive                      bool
	}{
		{name: "delete", method: http.MethodDelete, message: lifecycle},
		{name: "activate", method: http.MethodPatch, suffix: "/activate", message: lifecycle, inactive: true},
		{name: "deactivate", method: http.MethodPatch, suffix: "/deactivate", message: lifecycle},
		{name: "unblock", method: http.MethodDelete, suffix: "/blocklist?tool_name=drop", message: "cannot unblock tools"},
		{name: "discovery", method: http.MethodPost, suffix: "/oauth/discover", message: "cannot change the address or sign-in"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newTeamSignInFixture(t, "MachineRoutes-"+tc.name)
			ctx := context.Background()
			if _, err := f.database.CreateToolBlocklistEntry(ctx, f.srvA.ID, "drop", "", ""); err != nil {
				t.Fatalf("block tool: %v", err)
			}
			if tc.inactive {
				off := false
				if _, err := f.database.UpdateMCPServer(ctx, f.srvA.ID, db.UpdateMCPServerParams{IsActive: &off}); err != nil {
					t.Fatalf("deactivate: %v", err)
				}
			}
			before := f.storedServer(t, f.srvA.ID)
			for who, key := range f.teamMachineKeys(t) {
				status, body := f.call(t, tc.method, "/api/v1/mcp-servers/"+f.srvA.ID+tc.suffix, key, nil)
				if status != http.StatusForbidden || !strings.Contains(body, "team keys and team service accounts "+tc.message) {
					t.Errorf("%s: status = %d, want 403 %q; body %s", who, status, tc.message, body)
				}
				if after := f.storedServer(t, f.srvA.ID); !reflect.DeepEqual(after, before) {
					t.Errorf("%s: server changed: %+v", who, after)
				}
				if got := f.blockedTools(t, f.srvA.ID); len(got) != 1 {
					t.Errorf("%s: blocked tools = %v, want [drop]", who, got)
				}
			}
		})
	}
}

// A refused field is refused as soon as the request carries it, also with the
// value the server already has, and nothing else of that request is applied.
func TestMCPServer_TeamMachineKeyFields(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "MachineFields")
	keys := f.teamMachineKeys(t)
	before := f.storedServer(t, f.srvA.ID)

	const address = "cannot change the address or sign-in of an MCP server: "
	const alias = "cannot change the alias of an MCP server"
	tests := []struct {
		name    string
		body    any
		message string
	}{
		{"alias, current", map[string]any{"alias": before.Alias}, alias},
		{"alias, new", map[string]any{"alias": "other"}, alias},
		{"url, current", map[string]any{"url": before.URL}, address + "url"},
		{"url, new", map[string]any{"url": "https://elsewhere.example"}, address + "url"},
		{"url in another letter case", json.RawMessage(`{"URL":"https://elsewhere.example"}`), address + "url"},
		{"url with allowed name", map[string]any{"name": "renamed", "url": before.URL}, address + "url"},
		{"alias with allowed fields", map[string]any{"name": "renamed", "code_mode_enabled": true, "alias": "other"}, alias},
		{"oauth_token_url", map[string]any{"oauth_token_url": before.OAuthTokenURL}, address + "oauth_token_url"},
		{"auth_type", map[string]any{"auth_type": before.AuthType}, address + "auth_type"},
		{"auth_header", map[string]any{"auth_header": before.AuthHeader}, address + "auth_header"},
		{"auth_token", map[string]any{"auth_token": ""}, address + "auth_token"},
		{"oauth_client_id", map[string]any{"oauth_client_id": before.OAuthClientID}, address + "oauth_client_id"},
		{"oauth_client_secret", map[string]any{"oauth_client_secret": ""}, address + "oauth_client_secret"},
		{"oauth_scopes", map[string]any{"oauth_scopes": before.OAuthScopes}, address + "oauth_scopes"},
		{"oauth_client_registration", map[string]any{"oauth_client_registration": "auto"}, address + "oauth_client_registration"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for who, key := range keys {
				status, body := f.call(t, http.MethodPatch, "/api/v1/mcp-servers/"+f.srvA.ID, key, tc.body)
				var got struct {
					Error struct {
						Message string `json:"message"`
					} `json:"error"`
				}
				if err := json.Unmarshal([]byte(body), &got); err != nil {
					t.Fatalf("decode %s: %v", body, err)
				}
				want := "team keys and team service accounts " + tc.message
				if status != http.StatusForbidden || got.Error.Message != want {
					t.Errorf("%s: status = %d, message = %q, want 403 %q", who, status, got.Error.Message, want)
				}
				if after := f.storedServer(t, f.srvA.ID); !reflect.DeepEqual(after, before) {
					t.Errorf("%s: server changed: %+v", who, after)
				}
			}
		})
	}
}

// A field sent as null counts as not sent.
func TestMCPServer_TeamMachineKeyNullAddress(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "MachineNullAddress")
	before := f.storedServer(t, f.srvA.ID)

	for who, key := range f.teamMachineKeys(t) {
		body := json.RawMessage(`{"url":null,"name":"` + who + `"}`)
		if status, resp := f.call(t, http.MethodPatch, "/api/v1/mcp-servers/"+f.srvA.ID, key, body); status != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200; body %s", who, status, resp)
		}
		after := f.storedServer(t, f.srvA.ID)
		if after.Name != who || after.URL != before.URL {
			t.Errorf("%s: name = %q, url = %q, want %q and %q", who, after.Name, after.URL, who, before.URL)
		}
	}
}

func TestMCPServer_TeamMachineKeyStillAllowed(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(req.ID) +
			`,"result":{"tools":[{"name":"drop","inputSchema":{"type":"object"}}]}}`))
	}))
	t.Cleanup(upstream.Close)

	for _, keyType := range []string{keygen.KeyTypeTeam, keygen.KeyTypeSA} {
		t.Run(keyType, func(t *testing.T) {
			t.Parallel()
			f := newTeamSignInFixture(t, "MachineAllowed-"+keyType)
			var fetches atomic.Int32
			f.handler.ToolCache = mcp.NewToolCache(func(context.Context, string) (*mcp.ToolListing, error) {
				fetches.Add(1)
				return &mcp.ToolListing{Tools: []mcp.Tool{{Name: "drop"}}}, nil
			}, time.Hour)
			srv, err := f.database.CreateMCPServer(context.Background(), db.CreateMCPServerParams{
				Name: "plain", Alias: "plain", URL: upstream.URL, AuthType: "none",
				OrgID: &f.org1.ID, TeamID: &f.teamA.ID, ProtocolVersion: "2026-07-28",
			})
			if err != nil {
				t.Fatalf("create server: %v", err)
			}
			key := f.personKey(t, keyType, auth.RoleTeamAdmin, "", f.teamA.ID)
			path := "/api/v1/mcp-servers/" + srv.ID

			for _, step := range []struct {
				method, path string
				body         any
				status       int
				contains     string
			}{
				{http.MethodPatch, path, map[string]any{"name": "renamed", "code_mode_enabled": false, "protocol_version": "auto"}, 200, `"renamed"`},
				{http.MethodPost, path + "/blocklist", map[string]any{"tool_name": "drop"}, 201, "drop"},
				{http.MethodGet, path + "/blocklist", nil, 200, "drop"},
				{http.MethodPost, path + "/refresh-tools", nil, 200, `"tool_count":1`},
				{http.MethodGet, path + "/tools", nil, 200, `"blocked":true`},
				{http.MethodPost, path + "/test", nil, 200, `"success":true`},
			} {
				status, body := f.call(t, step.method, step.path, key, step.body)
				if status != step.status || !strings.Contains(body, step.contains) {
					t.Errorf("%s %s: status = %d, want %d with %s; body %s", step.method, step.path, status, step.status, step.contains, body)
				}
			}
			stored := f.storedServer(t, srv.ID)
			if stored.Name != "renamed" || stored.CodeModeEnabled || stored.ProtocolVersion != "auto" {
				t.Errorf("stored = %q, code mode %v, protocol %q", stored.Name, stored.CodeModeEnabled, stored.ProtocolVersion)
			}
			if fetches.Load() == 0 {
				t.Error("refresh did not fetch the tools")
			}
		})
	}
}

// Servers outside the key's team are answered by the scope check, not by the
// rule for the key's own team.
func TestMCPServer_TeamMachineKeyForeignServer(t *testing.T) {
	t.Parallel()

	// The server of each case belongs to another team than the keys, to the
	// organization or to no organization.
	for _, scope := range []string{"sibling team", "org", "global"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()
			// Its own fixture: discovery is rate limited per key.
			f := newTeamSignInFixture(t, "MachineForeign-"+strings.ReplaceAll(scope, " ", "-"))
			var orgID, teamID *string
			switch scope {
			case "sibling team":
				orgID, teamID = &f.org1.ID, &f.teamB.ID
			case "org":
				orgID = &f.org1.ID
			}
			srv := f.addScopedServer(t, "foreign", orgID, teamID)
			before := f.storedServer(t, srv.ID)
			path := "/api/v1/mcp-servers/" + srv.ID
			for who, key := range f.teamMachineKeys(t) {
				for _, r := range []struct {
					method, path string
					body         any
				}{
					{http.MethodPatch, path, map[string]any{"url": "https://elsewhere.example"}},
					{http.MethodPatch, path, map[string]any{"alias": "other"}},
					{http.MethodDelete, path, nil},
					{http.MethodPatch, path + "/activate", nil},
					{http.MethodPatch, path + "/deactivate", nil},
					{http.MethodDelete, path + "/blocklist?tool_name=drop", nil},
					{http.MethodPost, path + "/oauth/discover", nil},
				} {
					status, body := f.call(t, r.method, r.path, key, r.body)
					if status != http.StatusForbidden || strings.Contains(body, "team keys") {
						t.Errorf("%s: %s %s: status = %d, want the scope check's 403; body %s", who, r.method, r.path, status, body)
					}
				}
			}
			if after := f.storedServer(t, srv.ID); !reflect.DeepEqual(after, before) {
				t.Errorf("server changed: %+v", after)
			}
		})
	}
}

func TestMCPServer_PersonsAndOrgServiceAccountUnchanged(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		key  func(t *testing.T, f *teamSignInFixture) string
	}{
		{"team admin", func(_ *testing.T, f *teamSignInFixture) string { return f.leadSession }},
		// The role alone does not make a key a team's machine key.
		{"person with the team admin role", func(t *testing.T, f *teamSignInFixture) string {
			return f.personKey(t, keygen.KeyTypeUser, auth.RoleTeamAdmin, f.lead.ID, "")
		}},
		{"org service account", func(t *testing.T, f *teamSignInFixture) string {
			return f.personKey(t, keygen.KeyTypeSA, auth.RoleOrgAdmin, "", "")
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newTeamSignInFixture(t, "MachineUnchanged-"+strings.ReplaceAll(tc.name, " ", "-"))
			key := tc.key(t, f)
			path := "/api/v1/mcp-servers/" + f.srvA.ID
			// Discovery needs a server that answers it over https.
			if _, err := f.database.SQL().ExecContext(context.Background(),
				"UPDATE mcp_servers SET url = ? WHERE id = ?", f.world.as.URL+"/mcp", f.srvA.ID); err != nil {
				t.Fatalf("point server at discovery: %v", err)
			}
			f.reloadCache(t)
			for _, step := range []struct {
				method, path string
				body         any
				status       int
			}{
				{http.MethodPost, path + "/blocklist", map[string]any{"tool_name": "drop"}, 201},
				{http.MethodDelete, path + "/blocklist?tool_name=drop", nil, 204},
				{http.MethodPatch, path + "/deactivate", nil, 200},
				{http.MethodPatch, path + "/activate", nil, 200},
				{http.MethodPost, path + "/oauth/discover", nil, 200},
				{http.MethodPatch, path, map[string]any{"alias": "renamed", "auth_type": "none", "url": f.world.mcp.URL}, 200},
				{http.MethodDelete, path, nil, 204},
			} {
				status, body := f.call(t, step.method, step.path, key, step.body)
				if status != step.status {
					t.Errorf("%s %s: status = %d, want %d; body %s", step.method, step.path, status, step.status, body)
				}
			}
		})
	}
}

// A team key receives no full address of its team's server, and it has no team
// list to read it from.
func TestMCPServer_TeamMachineKeyTeamList(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "MachineTeamList")
	for who, key := range f.teamMachineKeys(t) {
		status, body := f.call(t, http.MethodGet, "/api/v1/orgs/"+f.org1.ID+"/teams/"+f.teamA.ID+"/mcp-servers", key, nil)
		if status != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404; body %s", who, status, body)
		}
	}
}

func TestUpdateMCPServer_TeamMachineKeyNoLookup(t *testing.T) {
	t.Parallel()
	f := newTeamSignInFixture(t, "MachineNoLookup")
	resolver := &countingResolver{}
	f.handler.Resolver = resolver
	f.handler.MCPAllowPrivateURLs = false
	body := map[string]any{"url": "https://elsewhere.example/mcp"}
	path := "/api/v1/mcp-servers/" + f.srvA.ID

	for who, key := range f.teamMachineKeys(t) {
		if status, raw := f.call(t, http.MethodPatch, path, key, body); status != http.StatusForbidden {
			t.Errorf("%s: status = %d, want 403; body %s", who, status, raw)
		}
	}
	if got := resolver.calls.Load(); got != 0 {
		t.Errorf("resolver calls for a refused request = %d, want 0", got)
	}
	// The same request of a team admin reaches the resolver.
	f.call(t, http.MethodPatch, path, f.leadSession, body)
	if resolver.calls.Load() == 0 {
		t.Error("the resolver is not in the path of an allowed request")
	}
}

// countingResolver counts lookups and fails each one.
type countingResolver struct{ calls atomic.Int32 }

// LookupHost implements the handler's resolver.
func (r *countingResolver) LookupHost(ctx context.Context, host string) ([]string, error) {
	r.calls.Add(1)
	return noLookupResolver{}.LookupHost(ctx, host)
}
