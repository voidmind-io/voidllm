package audit_test

import (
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
)

// unauditedRoutes lists the admin routes with a changing method that the audit
// middleware deliberately or knowingly does not record. A new route belongs in
// normalizeResourceType or verbOverrides; add it here only with a reason.
var unauditedRoutes = map[string]string{
	// Public routes, registered outside the audited group.
	"POST /api/v1/auth/login":     "no authenticated actor yet",
	"POST /api/v1/invites/redeem": "no authenticated actor yet",

	// Session and own-account actions without a resource mapping.
	"POST /api/v1/auth/logout": "ends the caller's own session",
	"POST /api/v1/me/password": "own password change, no resource type defined",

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
}
