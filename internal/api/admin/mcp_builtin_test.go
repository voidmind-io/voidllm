package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/mcp"
)

// setupBuiltinMCPTestApp builds an admin app whose handler has in-process
// built-in tools and, when codeMode is true, a ToolCache that fails every
// fetch (the built-in server must never go through it). It returns the app, a
// system_admin key, a member key, and the built-in server ID.
func setupBuiltinMCPTestApp(t *testing.T, dsn string, codeMode bool) (*fiber.App, string, string, string, *db.DB, *mcp.ToolCache) {
	t.Helper()

	ctx := context.Background()
	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver:          "sqlite",
		DSN:             dsn,
		MaxOpenConns:    1,
		MaxIdleConns:    1,
		ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open test DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("run migrations: %v", err)
	}
	builtin, err := database.EnsureBuiltinMCPServer(ctx)
	if err != nil {
		t.Fatalf("ensure builtin: %v", err)
	}

	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver:      noLookupResolver{},
		DB:            database,
		HMACSecret:    testHMACSecret,
		EncryptionKey: testEncryptionKey,
		KeyCache:      keyCache,
		License:       license.NewHolder(license.Verify("", true)),
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		BuiltinTools: func() []mcp.Tool {
			return []mcp.Tool{{Name: "list_models"}, {Name: "get_usage"}, {Name: "list_keys"}}
		},
	}
	var toolCache *mcp.ToolCache
	if codeMode {
		toolCache = mcp.NewToolCache(func(context.Context, string) (*mcp.ToolListing, error) {
			return nil, io.ErrUnexpectedEOF
		}, time.Hour)
		handler.ToolCache = toolCache
	}

	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	adminKey := addTestKey(t, keyCache, auth.RoleSystemAdmin, "org-builtin")
	memberKey := addTestKey(t, keyCache, auth.RoleMember, "org-builtin")
	return app, adminKey, memberKey, builtin.ID, database, toolCache
}

func TestBuiltinMCPServer_InProcess(t *testing.T) {
	t.Parallel()

	for _, codeMode := range []bool{false, true} {
		name := "code_mode_off"
		if codeMode {
			name = "code_mode_on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, adminKey, _, id, _, _ := setupBuiltinMCPTestApp(t, "file:TestBuiltinMCPServer_InProcess_"+name+"?mode=memory&cache=private", codeMode)

			resp := mcpServerRequest(t, app, http.MethodPost, "/api/v1/mcp-servers/"+id+"/test", adminKey, nil)
			t.Cleanup(func() { _ = resp.Body.Close() })
			var testBody struct {
				Success bool   `json:"success"`
				Tools   int    `json:"tools"`
				Error   string `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&testBody); err != nil {
				t.Fatalf("decode test: %v", err)
			}
			if resp.StatusCode != fiber.StatusOK || !testBody.Success || testBody.Tools != 3 {
				t.Errorf("test = %d %+v, want 200 success with 3 tools", resp.StatusCode, testBody)
			}

			refresh := mcpServerRequest(t, app, http.MethodPost, "/api/v1/mcp-servers/"+id+"/refresh-tools", adminKey, nil)
			t.Cleanup(func() { _ = refresh.Body.Close() })
			var refreshBody struct {
				ToolCount int `json:"tool_count"`
			}
			if err := json.NewDecoder(refresh.Body).Decode(&refreshBody); err != nil {
				t.Fatalf("decode refresh: %v", err)
			}
			if refresh.StatusCode != fiber.StatusOK || refreshBody.ToolCount != 3 {
				t.Errorf("refresh = %d %+v, want 200 with 3 tools", refresh.StatusCode, refreshBody)
			}

			list := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/"+id+"/tools", adminKey, nil)
			t.Cleanup(func() { _ = list.Body.Close() })
			var tools []struct {
				Name    string `json:"name"`
				Blocked bool   `json:"blocked"`
			}
			if err := json.NewDecoder(list.Body).Decode(&tools); err != nil {
				t.Fatalf("decode tools: %v", err)
			}
			if list.StatusCode != fiber.StatusOK || len(tools) != 3 || tools[0].Name != "list_models" {
				t.Errorf("tools = %d %+v, want 200 with 3 tools", list.StatusCode, tools)
			}
		})
	}
}

func TestListMCPProtocolVersions_CodeModeEnabled(t *testing.T) {
	t.Parallel()

	for _, codeMode := range []bool{false, true} {
		name := "off"
		if codeMode {
			name = "on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, _, memberKey, _, _, _ := setupBuiltinMCPTestApp(t, "file:TestListMCPProtocolVersions_CodeMode_"+name+"?mode=memory&cache=private", codeMode)

			resp := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/protocol-versions", memberKey, nil)
			t.Cleanup(func() { _ = resp.Body.Close() })
			if resp.StatusCode != fiber.StatusOK {
				t.Fatalf("status = %d, want 200", resp.StatusCode)
			}
			var body struct {
				Versions        []string `json:"supported_protocol_versions"`
				CodeModeEnabled *bool    `json:"code_mode_enabled"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if body.CodeModeEnabled == nil || *body.CodeModeEnabled != codeMode {
				t.Errorf("code_mode_enabled = %v, want %v", body.CodeModeEnabled, codeMode)
			}
			if len(body.Versions) == 0 {
				t.Error("supported_protocol_versions is empty")
			}

			anon := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/protocol-versions", "", nil)
			t.Cleanup(func() { _ = anon.Body.Close() })
			if anon.StatusCode != fiber.StatusUnauthorized {
				t.Errorf("anonymous status = %d, want 401", anon.StatusCode)
			}
		})
	}
}

func TestBuiltinMCPServer_RefreshRepublishesToolCache(t *testing.T) {
	t.Parallel()

	app, adminKey, _, id, _, toolCache := setupBuiltinMCPTestApp(t, "file:TestBuiltinMCPServer_Republish?mode=memory&cache=private", true)

	if _, err := toolCache.GetTools(context.Background(), id); err == nil {
		t.Fatal("expected the cache entry to be missing before refresh")
	}

	resp := mcpServerRequest(t, app, http.MethodPost, "/api/v1/mcp-servers/"+id+"/refresh-tools", adminKey, nil)
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("refresh status = %d, want 200", resp.StatusCode)
	}

	tools, err := toolCache.GetTools(context.Background(), id)
	if err != nil || len(tools) != 3 {
		t.Fatalf("GetTools after refresh = %d tools, err %v; want 3, nil", len(tools), err)
	}
	if all := toolCache.GetAllTools(); len(all[id]) != 3 {
		t.Errorf("GetAllTools[%s] = %d tools, want 3", id, len(all[id]))
	}
}

func TestBuiltinMCPServer_MemberForbidden(t *testing.T) {
	t.Parallel()

	app, _, memberKey, id, _, _ := setupBuiltinMCPTestApp(t, "file:TestBuiltinMCPServer_Member?mode=memory&cache=private", false)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/test"},
		{http.MethodPost, "/refresh-tools"},
		{http.MethodGet, "/blocklist"},
	} {
		resp := mcpServerRequest(t, app, tc.method, "/api/v1/mcp-servers/"+id+tc.path, memberKey, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != fiber.StatusForbidden {
			t.Errorf("%s %s status = %d, want 403", tc.method, tc.path, resp.StatusCode)
		}
	}
}

func TestBuiltinMCPServer_BlockedToolFlag(t *testing.T) {
	t.Parallel()

	app, adminKey, _, id, database, _ := setupBuiltinMCPTestApp(t, "file:TestBuiltinMCPServer_Blocked?mode=memory&cache=private", false)
	if _, err := database.CreateToolBlocklistEntry(context.Background(), id, "get_usage", "test", ""); err != nil {
		t.Fatalf("create blocklist entry: %v", err)
	}

	resp := mcpServerRequest(t, app, http.MethodGet, "/api/v1/mcp-servers/"+id+"/tools", adminKey, nil)
	t.Cleanup(func() { _ = resp.Body.Close() })
	var tools []struct {
		Name    string `json:"name"`
		Blocked bool   `json:"blocked"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tools); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, tl := range tools {
		if want := tl.Name == "get_usage"; tl.Blocked != want {
			t.Errorf("tool %s blocked = %v, want %v", tl.Name, tl.Blocked, want)
		}
	}
	if len(tools) != 3 {
		t.Errorf("got %d tools, want 3", len(tools))
	}
}
