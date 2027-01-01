// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package audit_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// unauditedRoutes lists the admin routes with a changing method that the audit
// middleware deliberately or knowingly does not record. A new route belongs in
// normalizeResourceType or verbOverrides; add it here only with a reason.
var unauditedRoutes = map[string]string{
	// Public routes, registered outside the audited group.
	"POST /api/v1/auth/login":     "no authenticated actor yet",
	"POST /api/v1/invites/redeem": "no authenticated actor yet",

	// Session and own-account actions without a resource mapping.
	"POST /api/v1/auth/logout":     "ends the caller's own session",
	"POST /api/v1/me/password":     "own password change, no resource type defined",
	"PATCH /api/v1/me/preferences": "cosmetic per-user theme preference, no security impact",

	// Checks that change no configuration.
	"POST /api/v1/models/test-connection":              "connectivity test",
	"POST /api/v1/mcp-servers/:server_id/test":         "connectivity test",
	"POST /api/v1/orgs/:org_id/sso/test":               "connectivity test",
	"POST /api/v1/orgs/:org_id/budget-alerts/:id/test": "test notification",

	// MCP server side operations without a resource mapping.
	"POST /api/v1/mcp-servers/:server_id/refresh-tools": "re-reads the tool list",
	"POST /api/v1/mcp-servers/:server_id/blocklist":     "no resource type defined",
	"DELETE /api/v1/mcp-servers/:server_id/blocklist":   "no resource type defined, tool name is a query parameter",

	// MCP protocol traffic carries opaque JSON-RPC payloads.
	"POST /api/v1/mcp":        "protocol traffic",
	"POST /api/v1/mcp/:alias": "protocol traffic",

	// Per-user OAuth sign-in: the service records these events itself, or they
	// change nothing.
	"POST /api/v1/mcp-servers/oauth-check":                   "read-only check",
	"POST /api/v1/mcp-servers/:server_id/oauth/discover":     "not audited by route",
	"POST /api/v1/mcp-servers/:server_id/oauth/connect":      "reported by the OAuth service",
	"DELETE /api/v1/mcp-servers/:server_id/oauth/connection": "reported by the OAuth service",
}

// Where the audit entry of a route gets its organization from.
const (
	orgFromRoute   = "route"   // the org_id parameter of the route
	orgFromHandler = "handler" // audit.SetOrg in the handler
	orgFromPolicy  = "policy"  // the recorded pii policy change
	orgNone        = "none"    // accounts, licenses and global settings
)

// auditedRouteOrgs states for every audited route which organization its
// entry belongs to. A new route needs a decision here: an entry belongs to the
// organization that was changed, never to the one of the caller.
var auditedRouteOrgs = map[string]string{
	"POST /api/v1/orgs":                                                  orgFromHandler,
	"PATCH /api/v1/orgs/:org_id":                                         orgFromRoute,
	"DELETE /api/v1/orgs/:org_id":                                        orgFromRoute,
	"POST /api/v1/users":                                                 orgFromHandler,
	"PATCH /api/v1/users/:user_id":                                       orgNone,
	"DELETE /api/v1/users/:user_id":                                      orgNone,
	"POST /api/v1/orgs/:org_id/members":                                  orgFromRoute,
	"PATCH /api/v1/orgs/:org_id/members/:membership_id":                  orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/members/:membership_id":                 orgFromRoute,
	"POST /api/v1/orgs/:org_id/teams":                                    orgFromRoute,
	"PATCH /api/v1/orgs/:org_id/teams/:team_id":                          orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/teams/:team_id":                         orgFromRoute,
	"POST /api/v1/orgs/:org_id/teams/:team_id/members":                   orgFromRoute,
	"PATCH /api/v1/orgs/:org_id/teams/:team_id/members/:membership_id":   orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/teams/:team_id/members/:membership_id":  orgFromRoute,
	"POST /api/v1/orgs/:org_id/service-accounts":                         orgFromRoute,
	"PATCH /api/v1/orgs/:org_id/service-accounts/:sa_id":                 orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/service-accounts/:sa_id":                orgFromRoute,
	"POST /api/v1/orgs/:org_id/invites":                                  orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/invites/:invite_id":                     orgFromRoute,
	"POST /api/v1/orgs/:org_id/keys":                                     orgFromRoute,
	"PATCH /api/v1/orgs/:org_id/keys/:key_id":                            orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/keys/:key_id":                           orgFromRoute,
	"POST /api/v1/orgs/:org_id/keys/:key_id/rotate":                      orgFromRoute,
	"POST /api/v1/models":                                                orgNone,
	"PATCH /api/v1/models/:model_id":                                     orgNone,
	"DELETE /api/v1/models/:model_id":                                    orgNone,
	"PATCH /api/v1/models/:model_id/activate":                            orgNone,
	"PATCH /api/v1/models/:model_id/deactivate":                          orgNone,
	"POST /api/v1/models/:model_id/deployments":                          orgNone,
	"PATCH /api/v1/models/:model_id/deployments/:deployment_id":          orgNone,
	"DELETE /api/v1/models/:model_id/deployments/:deployment_id":         orgNone,
	"PUT /api/v1/orgs/:org_id/model-access":                              orgFromRoute,
	"PUT /api/v1/orgs/:org_id/teams/:team_id/model-access":               orgFromRoute,
	"PUT /api/v1/orgs/:org_id/keys/:key_id/model-access":                 orgFromRoute,
	"PUT /api/v1/orgs/:org_id/mcp-access":                                orgFromRoute,
	"PUT /api/v1/orgs/:org_id/teams/:team_id/mcp-access":                 orgFromRoute,
	"PUT /api/v1/orgs/:org_id/keys/:key_id/mcp-access":                   orgFromRoute,
	"POST /api/v1/orgs/:org_id/model-aliases":                            orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/model-aliases/:alias_id":                orgFromRoute,
	"POST /api/v1/orgs/:org_id/teams/:team_id/model-aliases":             orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/teams/:team_id/model-aliases/:alias_id": orgFromRoute,
	"PUT /api/v1/orgs/:org_id/sso":                                       orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/sso":                                    orgFromRoute,
	"PUT /api/v1/orgs/:org_id/pii-policy":                                orgFromPolicy,
	"DELETE /api/v1/orgs/:org_id/pii-policy":                             orgFromPolicy,
	"PUT /api/v1/teams/:team_id/pii-policy":                              orgFromPolicy,
	"DELETE /api/v1/teams/:team_id/pii-policy":                           orgFromPolicy,
	"POST /api/v1/orgs/:org_id/budget-alerts":                            orgFromRoute,
	"PATCH /api/v1/orgs/:org_id/budget-alerts/:id":                       orgFromRoute,
	"DELETE /api/v1/orgs/:org_id/budget-alerts/:id":                      orgFromRoute,
	"PUT /api/v1/settings/license":                                       orgNone,
	"POST /api/v1/mcp-servers":                                           orgNone,
	"POST /api/v1/me/mcp-servers":                                        orgFromHandler,
	"POST /api/v1/orgs/:org_id/mcp-servers":                              orgFromRoute,
	"POST /api/v1/orgs/:org_id/teams/:team_id/mcp-servers":               orgFromRoute,
	"PATCH /api/v1/mcp-servers/:server_id":                               orgFromHandler,
	"DELETE /api/v1/mcp-servers/:server_id":                              orgFromHandler,
	"PATCH /api/v1/mcp-servers/:server_id/activate":                      orgFromHandler,
	"PATCH /api/v1/mcp-servers/:server_id/deactivate":                    orgFromHandler,
}

// TestMiddleware_EveryChangingAdminRouteIsAudited fails when a registered admin
// route with a changing method is neither recorded nor listed above.
func TestMiddleware_EveryChangingAdminRouteIsAudited(t *testing.T) {
	t.Parallel()

	handler := &admin.Handler{
		CodeModeServer: mcp.NewServer("code-mode", "test"),
		MCPServer:      mcp.NewServer("voidllm", "test"),
	}
	registered := fiber.New()
	admin.RegisterRoutes(registered, handler, cache.New[string, auth.KeyInfo](), []byte("secret"), nil)

	seen := map[string]bool{}
	for _, route := range registered.GetRoutes(true) {
		switch route.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			continue
		}
		name := route.Method + " " + route.Path
		seen[name] = true

		var resourceType string
		probe := fiber.New()
		probe.Add([]string{route.Method}, route.Path, func(c fiber.Ctx) error {
			_, resourceType, _ = audit.ParseRoute(c)
			return c.SendStatus(fiber.StatusNoContent)
		})
		segments := strings.Split(route.Path, "/")
		for i, s := range segments {
			if strings.HasPrefix(s, ":") {
				segments[i] = "x"
			}
		}
		resp, err := probe.Test(httptest.NewRequest(route.Method, strings.Join(segments, "/"), nil))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != fiber.StatusNoContent {
			t.Fatalf("%s: probe status %d", name, resp.StatusCode)
		}

		_, listed := unauditedRoutes[name]
		org, decided := auditedRouteOrgs[name]
		switch {
		case resourceType != "" && !decided:
			t.Errorf("%s has no decided organization: add it to auditedRouteOrgs", name)
		case resourceType == "" && decided:
			t.Errorf("%s has a decided organization but is not audited", name)
		}
		if decided && org != orgFromPolicy && (org == orgFromRoute) != strings.Contains(route.Path, ":org_id") {
			t.Errorf("%s: organization source %q does not match its path", name, org)
		}
		switch {
		case resourceType == "" && !listed:
			t.Errorf("%s is not audited: map it or list it with a reason", name)
		case resourceType != "" && listed:
			t.Errorf("%s is audited as %q but listed as unaudited", name, resourceType)
		}
	}
	for name := range unauditedRoutes {
		if !seen[name] {
			t.Errorf("listed route %s is not registered", name)
		}
	}
	for name := range auditedRouteOrgs {
		if !seen[name] {
			t.Errorf("listed route %s is not registered", name)
		}
	}
}

// TestMiddleware_OrganizationNeverFromCaller checks the sources of the
// organization against a caller of another one.
func TestMiddleware_OrganizationNeverFromCaller(t *testing.T) {
	t.Parallel()

	logger, database := setupMiddlewareLogger(t)
	secret := []byte("secret")
	keys := cache.New[string, auth.KeyInfo]()
	const token = "vl_uk_caller"
	keys.Set(keygen.Hash(token, secret), auth.KeyInfo{ID: "k", KeyType: keygen.KeyTypeUser, UserID: "u", OrgID: "home-org"})
	app := fiber.New()
	api := app.Group("/api/v1", auth.Middleware(keys, secret), audit.Middleware(logger))
	ok := func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) }
	api.Delete("/orgs/:org_id/invites/:invite_id", ok)
	api.Delete("/models/:model_id", ok)
	api.Delete("/mcp-servers/:server_id", func(c fiber.Ctx) error {
		audit.SetOrg(c, "server-org")
		return ok(c)
	})
	for _, path := range []string{"/api/v1/orgs/route-org/invites/i", "/api/v1/models/m", "/api/v1/mcp-servers/s"} {
		req := httptest.NewRequest(http.MethodDelete, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != fiber.StatusNoContent {
			t.Fatalf("%s: status %d", path, resp.StatusCode)
		}
	}
	logger.Stop()

	result, err := audit.Query(t.Context(), database, audit.QueryParams{})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	got := map[string]string{}
	for _, e := range result.Events {
		got[e.ResourceType] = e.OrgID
	}
	want := map[string]string{"invite": "route-org", "model": "", "mcp_server": "server-org"}
	if !maps.Equal(got, want) {
		t.Errorf("organizations = %v, want %v", got, want)
	}
}
