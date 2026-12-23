package admin_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// TestDeleteTeam_RemovesTeamMCPServers checks that deleting a team removes its
// MCP servers from the database and the server cache and announces the change.
func TestDeleteTeam_RemovesTeamMCPServers(t *testing.T) {
	t.Parallel()

	_, database, keyCache := setupTestApp(t, "file:TestDeleteTeam_MCPServers?mode=memory&cache=private")
	ctx := context.Background()
	org := mustCreateOrg(t, database, "Team MCP Org", "team-mcp-org")
	team := mustCreateTeam(t, database, org.ID, "Team MCP", "team-mcp")
	server, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
		Name: "Team server", Alias: "team-server", URL: "https://mcp.example.com",
		AuthType: "none", OrgID: &org.ID, TeamID: &team.ID,
	})
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	serverCache := proxy.NewMCPServerCache()
	serverCache.LoadAll([]db.MCPServer{*server})
	var notified []mcp.NotifiedServerScope
	app := fiber.New()
	admin.RegisterRoutes(app, &admin.Handler{
		Resolver:       noLookupResolver{},
		DB:             database,
		HMACSecret:     testHMACSecret,
		KeyCache:       keyCache,
		MCPServerCache: serverCache,
		License:        license.NewHolder(license.Verify("", true)),
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		NotifyMCPServerScopeChange: func(before *mcp.NotifiedServerScope, _ string) {
			notified = append(notified, *before)
		},
	}, keyCache, testHMACSecret, nil)
	key := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)

	resp := mcpServerRequest(t, app, http.MethodDelete, "/api/v1/orgs/"+org.ID+"/teams/"+team.ID, key, nil)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != fiber.StatusNoContent {
		t.Fatalf("delete team status = %d, want 204", resp.StatusCode)
	}

	if _, err := database.GetMCPServer(ctx, server.ID); !errors.Is(err, db.ErrNotFound) {
		t.Errorf("GetMCPServer error = %v, want ErrNotFound", err)
	}
	if left := serverCache.List(); len(left) != 0 {
		t.Errorf("server cache holds %d servers, want 0", len(left))
	}
	if len(notified) != 1 || notified[0].ID != server.ID {
		t.Errorf("notified = %+v, want one scope of %s", notified, server.ID)
	}

	get := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/"+server.ID, key, nil)
	defer func() { _ = get.Body.Close() }()
	if get.StatusCode != fiber.StatusNotFound {
		t.Errorf("get server status = %d, want 404", get.StatusCode)
	}
}
