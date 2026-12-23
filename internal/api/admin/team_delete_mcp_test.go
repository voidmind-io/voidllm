package admin_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// TestDeleteTeam_RemovesTeamMCPServers checks that deleting a team removes its
// MCP servers from the database and the server cache, announces the change and
// records one audit entry per server. The actor is a system admin of another
// organization, so the server entries must name the team's organization.
func TestDeleteTeam_RemovesTeamMCPServers(t *testing.T) {
	t.Parallel()

	_, database, keyCache := setupTestApp(t, "file:TestDeleteTeam_MCPServers?mode=memory&cache=private")
	ctx := context.Background()
	org := mustCreateOrg(t, database, "Team MCP Org", "team-mcp-org")
	team := mustCreateTeam(t, database, org.ID, "Team MCP", "team-mcp")
	actorOrg := mustCreateOrg(t, database, "Actor Org", "actor-org")
	var servers []db.MCPServer
	for _, alias := range []string{"team-server-a", "team-server-b", "team-server-c"} {
		server, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
			Name: alias, Alias: alias, URL: "https://mcp.example.com",
			AuthType: "none", OrgID: &org.ID, TeamID: &team.ID,
		})
		if err != nil {
			t.Fatalf("create server: %v", err)
		}
		servers = append(servers, *server)
	}

	serverCache := proxy.NewMCPServerCache()
	serverCache.LoadAll(servers)
	var notified []mcp.NotifiedServerScope
	logger := audit.NewLogger(database, config.AuditConfig{BufferSize: 10, FlushInterval: time.Hour},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	logger.Start()
	app := fiber.New()
	app.Use(apierror.RequestIDMiddleware())
	admin.RegisterRoutes(app, &admin.Handler{
		Resolver:       noLookupResolver{},
		DB:             database,
		HMACSecret:     testHMACSecret,
		KeyCache:       keyCache,
		MCPServerCache: serverCache,
		AuditLogger:    logger,
		License:        license.NewHolder(license.Verify("", true)),
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		NotifyMCPServerScopeChange: func(before *mcp.NotifiedServerScope, _ string) {
			notified = append(notified, *before)
		},
	}, keyCache, testHMACSecret, logger)
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, actorOrg.ID)

	resp := mcpServerRequest(t, app, http.MethodDelete, "/api/v1/orgs/"+org.ID+"/teams/"+team.ID, key, nil)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != fiber.StatusNoContent {
		t.Fatalf("delete team status = %d, want 204", resp.StatusCode)
	}

	if left := serverCache.List(); len(left) != 0 {
		t.Errorf("server cache holds %d servers, want 0", len(left))
	}
	want := map[string]bool{}
	for _, server := range servers {
		want[server.ID] = true
		if _, err := database.GetMCPServer(ctx, server.ID); !errors.Is(err, db.ErrNotFound) {
			t.Errorf("GetMCPServer error = %v, want ErrNotFound", err)
		}
		get := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/"+server.ID, key, nil)
		_ = get.Body.Close()
		if get.StatusCode != fiber.StatusNotFound {
			t.Errorf("get server status = %d, want 404", get.StatusCode)
		}
	}
	if len(notified) != len(servers) {
		t.Errorf("notified %d scopes, want %d", len(notified), len(servers))
	}
	for _, scope := range notified {
		if !want[scope.ID] {
			t.Errorf("notified unexpected server %s", scope.ID)
		}
	}

	logger.Stop()
	var teamEntries, serverEntries []auditEntry
	for _, e := range auditEntries(t, database) {
		switch e.resourceType {
		case "team":
			teamEntries = append(teamEntries, e)
		case "mcp_server":
			serverEntries = append(serverEntries, e)
		default:
			t.Errorf("unexpected entry %+v", e)
		}
	}
	if len(teamEntries) != 1 || len(serverEntries) != len(servers) {
		t.Fatalf("entries: team %+v, servers %+v, want 1 and %d", teamEntries, serverEntries, len(servers))
	}
	gotTeam := teamEntries[0]
	if gotTeam.action != "delete" || gotTeam.resourceID != team.ID || gotTeam.orgID != actorOrg.ID ||
		gotTeam.requestID == "" || gotTeam.actorKeyID == "" {
		t.Errorf("team entry = %+v", gotTeam)
	}
	for _, got := range serverEntries {
		if got.action != "delete" || !want[got.resourceID] || got.orgID != org.ID ||
			got.description != `{"removed_with_team":"`+team.ID+`"}` {
			t.Errorf("server entry = %+v", got)
		}
		delete(want, got.resourceID)
		if got.actorID != gotTeam.actorID || got.actorKeyID != gotTeam.actorKeyID || got.requestID != gotTeam.requestID {
			t.Errorf("actor or request differ: server %+v, team %+v", got, gotTeam)
		}
	}
}

// deletingResolver deletes a team during the URL check of a create, which runs
// between the handler's permission check and its insert.
type deletingResolver struct {
	database *db.DB
	teamID   string
}

// LookupHost deletes the team and fails the lookup, which the validator
// tolerates.
func (r deletingResolver) LookupHost(ctx context.Context, _ string) ([]string, error) {
	if _, err := r.database.DeleteTeam(ctx, r.teamID); err != nil && !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	return nil, errors.New("lookup disabled in tests")
}

func TestCreateTeamMCPServer_TeamDeletedDuringRequest(t *testing.T) {
	t.Parallel()

	_, database, keyCache := setupTestApp(t, "file:TestCreateTeamMCPServer_Deleted?mode=memory&cache=private")
	org := mustCreateOrg(t, database, "Late Org", "late-org")
	team := mustCreateTeam(t, database, org.ID, "Late", "late")
	app := fiber.New()
	admin.RegisterRoutes(app, &admin.Handler{
		Resolver:   deletingResolver{database: database, teamID: team.ID},
		DB:         database,
		HMACSecret: testHMACSecret,
		KeyCache:   keyCache,
		License:    license.NewHolder(license.Verify("", true)),
		Log:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, keyCache, testHMACSecret, nil)
	key := addTestKey(t, keyCache, auth.RoleOrgAdmin, org.ID)

	resp := mcpServerRequest(t, app, http.MethodPost, "/api/v1/orgs/"+org.ID+"/teams/"+team.ID+"/mcp-servers", key,
		map[string]any{"name": "Late", "alias": "late", "url": "https://mcp.example.com", "auth_type": "none"})
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if _, err := database.GetTeam(context.Background(), team.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("team was not deleted during the request: %v", err)
	}
	if resp.StatusCode != fiber.StatusNotFound {
		t.Errorf("status = %d, want 404; body: %s", resp.StatusCode, body)
	}
	var servers int
	if err := database.SQL().QueryRowContext(context.Background(), "SELECT COUNT(*) FROM mcp_servers").Scan(&servers); err != nil {
		t.Fatalf("count servers: %v", err)
	}
	if servers != 0 {
		t.Errorf("%d server rows stored, want 0", servers)
	}
}
