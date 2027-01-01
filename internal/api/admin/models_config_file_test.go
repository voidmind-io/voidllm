package admin_test

import (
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
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// TestModelResponses_InConfigFile checks in_config_file on every endpoint that
// returns a model, and that such a model can still be deleted.
func TestModelResponses_InConfigFile(t *testing.T) {
	t.Parallel()

	fileNames := map[string]struct{}{"in-file": {}, "taken-by-api": {}}
	tests := []struct {
		name   string
		file   map[string]struct{}
		model  string
		source string
		want   bool
	}{
		{name: "yaml model in the file", file: fileNames, model: "in-file", source: "yaml", want: true},
		{name: "yaml model no longer in the file", file: fileNames, model: "gone", source: "yaml"},
		{name: "api model with a name of the file", file: fileNames, model: "taken-by-api", source: "api"},
		{name: "no file names", model: "in-file", source: "yaml"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, err := db.Open(ctx, config.DatabaseConfig{
				Driver:          "sqlite",
				DSN:             "file:" + t.Name() + "?mode=memory&cache=private",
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
			registry, err := proxy.NewRegistry(nil)
			if err != nil {
				t.Fatalf("proxy.NewRegistry: %v", err)
			}
			keyCache := cache.New[string, auth.KeyInfo]()
			app := fiber.New()
			admin.RegisterRoutes(app, &admin.Handler{
				Resolver:         noLookupResolver{},
				DB:               database,
				HMACSecret:       testHMACSecret,
				EncryptionKey:    testEncryptionKey,
				Registry:         registry,
				ConfigFileModels: tc.file,
				KeyCache:         keyCache,
				License:          license.NewHolder(license.Verify("", true)),
				Log:              slog.New(slog.DiscardHandler),
			}, keyCache, testHMACSecret, nil)
			key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")

			m, err := database.CreateModel(ctx, db.CreateModelParams{
				Name: tc.model, Provider: "openai", BaseURL: "https://api.openai.com/v1", Source: tc.source,
			})
			if err != nil {
				t.Fatalf("CreateModel: %v", err)
			}

			call := func(method, url, body string, status int) []byte {
				t.Helper()
				req := httptest.NewRequest(method, url, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+key)
				resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
				if err != nil {
					t.Fatalf("app.Test: %v", err)
				}
				defer func() { _ = resp.Body.Close() }()
				out, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatalf("%s %s: read body: %v", method, url, err)
				}
				if resp.StatusCode != status {
					t.Fatalf("%s %s: status = %d, want %d, body = %s", method, url, resp.StatusCode, status, out)
				}
				return out
			}
			check := func(endpoint string, model map[string]any) {
				t.Helper()
				if got, ok := model["in_config_file"].(bool); !ok || got != tc.want {
					t.Errorf("%s: in_config_file = %v, want %v", endpoint, model["in_config_file"], tc.want)
				}
			}
			one := func(endpoint, method, url, body string) {
				t.Helper()
				var model map[string]any
				if err := jsonx.Unmarshal(call(method, url, body, http.StatusOK), &model); err != nil {
					t.Fatalf("%s: decode: %v", endpoint, err)
				}
				check(endpoint, model)
			}

			var list struct {
				Data []map[string]any `json:"data"`
			}
			if err := jsonx.Unmarshal(call("GET", modelURL(), "", http.StatusOK), &list); err != nil {
				t.Fatalf("list: decode: %v", err)
			}
			if len(list.Data) != 1 {
				t.Fatalf("list: %d models, want 1", len(list.Data))
			}
			check("list", list.Data[0])
			one("get", "GET", modelItemURL(m.ID), "")
			one("update", "PATCH", modelItemURL(m.ID), `{"max_context_tokens":1000}`)
			one("deactivate", "PATCH", modelDeactivateURL(m.ID), "")
			one("activate", "PATCH", modelActivateURL(m.ID), "")

			var created map[string]any
			body := call("POST", modelURL(),
				`{"name":"new-one","provider":"openai","base_url":"https://api.openai.com/v1"}`, http.StatusCreated)
			if err := jsonx.Unmarshal(body, &created); err != nil {
				t.Fatalf("create: decode: %v", err)
			}
			if got, ok := created["in_config_file"].(bool); !ok || got {
				t.Errorf("create: in_config_file = %v, want false", created["in_config_file"])
			}

			call("DELETE", modelItemURL(m.ID), "", http.StatusNoContent)
		})
	}
}
