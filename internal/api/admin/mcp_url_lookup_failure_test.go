package admin_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// TestMCPServerResponses_FailedRoleLookup breaks the query for the caller's
// admin teams: the request succeeds with reduced URLs, and a change that was
// committed is answered with success and audited.
func TestMCPServerResponses_FailedRoleLookup(t *testing.T) {
	t.Parallel()

	const full, origin = "https://team.example/secretpath", "https://team.example"
	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{Driver: "sqlite",
		DSN: "file:TestMCPServerResponses_FailedRoleLookup?mode=memory&cache=private", MaxOpenConns: 1, MaxIdleConns: 1})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	org := mustCreateTestOrg(t, database, "lookup-failure")
	team := mustCreateTeam(t, database, org.ID, "a", "lookup-a")
	user := mustCreateUserWithPassword(t, database, "lead@example.com", "lead", "password-123456")
	mustCreateOrgMembership(t, database, org.ID, user.ID, auth.RoleMember)
	if _, err := database.CreateTeamMembership(ctx, db.CreateTeamMembershipParams{
		TeamID: team.ID, UserID: user.ID, Role: auth.RoleTeamAdmin}); err != nil {
		t.Fatalf("team membership: %v", err)
	}
	create := func(alias string) db.MCPServer {
		s, err := database.CreateMCPServer(ctx, db.CreateMCPServerParams{
			Name: alias, Alias: alias, URL: full, AuthType: "none", OrgID: &org.ID, TeamID: &team.ID})
		if err != nil {
			t.Fatalf("create server: %v", err)
		}
		return *s
	}
	servers := []db.MCPServer{create("one"), create("two")}

	var logs bytes.Buffer
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver:   noLookupResolver{},
		DB:         database,
		HMACSecret: testHMACSecret,
		KeyCache:   keyCache,
		License:    license.NewHolder(license.Verify("", true)),
		Log:        slog.New(slog.NewTextHandler(&logs, nil)),
	}
	auditLogger := audit.NewLogger(database, config.AuditConfig{BufferSize: 10, FlushInterval: 24 * time.Hour},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	auditLogger.Start()
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, auditLogger)
	key, err := keygen.Generate(keygen.KeyTypeSession)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	info := auth.KeyInfo{ID: "lead-key", KeyType: keygen.KeyTypeSession, Role: auth.RoleMember, OrgID: org.ID, UserID: user.ID}
	keyCache.Set(keygen.Hash(key, testHMACSecret), info)
	listApp := fiber.New()
	listApp.Get("/list", auth.Middleware(keyCache, testHMACSecret), func(c fiber.Ctx) error {
		return handler.SendMCPServersForTest(c, servers)
	})

	// Only the admin team query reads teams.org_id on these two paths.
	if _, err := database.SQL().ExecContext(ctx, "ALTER TABLE teams RENAME COLUMN org_id TO org_id_gone"); err != nil {
		t.Fatalf("break lookup: %v", err)
	}

	do := func(a *fiber.App, method, path, body string) string {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := a.Test(req, fiber.TestConfig{Timeout: testTimeout})
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close() //nolint:errcheck // test response
		out, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s %s = %d: %s", method, path, resp.StatusCode, out)
		}
		if strings.Contains(string(out), "secretpath") || !strings.Contains(string(out), `"url":"`+origin+`"`) {
			t.Errorf("%s %s: want reduced url: %s", method, path, out)
		}
		return string(out)
	}

	do(listApp, http.MethodGet, "/list", "")
	if n := strings.Count(logs.String(), "list admin teams"); n != 1 {
		t.Errorf("lookup failure logged %d times for one list, want 1: %s", n, logs.String())
	}
	do(app, http.MethodPatch, "/api/v1/mcp-servers/"+servers[0].ID, `{"name":"renamed"}`)

	stored, err := database.GetMCPServer(ctx, servers[0].ID)
	if err != nil || stored.Name != "renamed" {
		t.Fatalf("change not committed: %v %+v", err, stored)
	}
	auditLogger.Stop()
	var entries int
	if err := database.SQL().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM audit_logs WHERE resource_type = 'mcp_server' AND action = 'update'").Scan(&entries); err != nil {
		t.Fatalf("count audit entries: %v", err)
	}
	if entries != 1 {
		t.Errorf("audit entries = %d, want 1", entries)
	}
}
