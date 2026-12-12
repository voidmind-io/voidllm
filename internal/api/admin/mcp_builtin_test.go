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
func setupBuiltinMCPTestApp(t *testing.T, dsn string, codeMode bool) (*fiber.App, string, string, string) {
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
	if codeMode {
		handler.ToolCache = mcp.NewToolCache(func(context.Context, string) (*mcp.ToolListing, error) {
			return nil, io.ErrUnexpectedEOF
		}, time.Hour)
	}

	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	adminKey := addTestKey(t, keyCache, auth.RoleSystemAdmin, "org-builtin")
	memberKey := addTestKey(t, keyCache, auth.RoleMember, "org-builtin")
	return app, adminKey, memberKey, builtin.ID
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
			app, adminKey, _, id := setupBuiltinMCPTestApp(t, "file:TestBuiltinMCPServer_InProcess_"+name+"?mode=memory&cache=private", codeMode)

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
			app, _, memberKey, _ := setupBuiltinMCPTestApp(t, "file:TestListMCPProtocolVersions_CodeMode_"+name+"?mode=memory&cache=private", codeMode)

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
