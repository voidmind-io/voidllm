package admin_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// TestAudit_DeploymentChangesAreRecorded drives the real deployment routes and
// checks the recorded entries, which must carry neither the upstream API key
// nor more of the URL than its origin.
func TestAudit_DeploymentChangesAreRecorded(t *testing.T) {
	t.Parallel()

	_, database, keyCache := setupTestApp(t, "file:TestAudit_Deployments?mode=memory&cache=private")
	logger := audit.NewLogger(database, config.AuditConfig{BufferSize: 10, FlushInterval: time.Hour},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	logger.Start()
	registry, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	app := fiber.New()
	admin.RegisterRoutes(app, &admin.Handler{
		Resolver:      noLookupResolver{},
		Registry:      registry,
		DB:            database,
		HMACSecret:    testHMACSecret,
		EncryptionKey: []byte("0123456789abcdef0123456789abcdef"),
		KeyCache:      keyCache,
		License:       license.NewHolder(license.Verify("", true)),
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)),
	}, keyCache, testHMACSecret, logger)
	key := addTestKey(t, keyCache, auth.RoleSystemAdmin, "")

	send := func(method, path string, body any, want int) []byte {
		t.Helper()
		resp := mcpServerRequest(t, app, method, path, key, body)
		defer func() { _ = resp.Body.Close() }()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s status = %d, want %d; body: %s", method, path, resp.StatusCode, want, raw)
		}
		return raw
	}
	id := func(raw []byte) string {
		t.Helper()
		var v struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &v); err != nil || v.ID == "" {
			t.Fatalf("no id in %s: %v", raw, err)
		}
		return v.ID
	}

	modelID := id(send(http.MethodPost, "/api/v1/models", map[string]any{
		"name": "audit-model", "provider": "openai", "base_url": "https://api.example.com/v1",
	}, fiber.StatusCreated))
	base := "/api/v1/models/" + modelID + "/deployments"
	depID := id(send(http.MethodPost, base, map[string]any{
		"name": "dep-a", "provider": "openai", "api_key": "sk-create-secret",
		"base_url": "https://user:pw-secret@llm.example.com:8443/tenant-secret/v1?token=query-secret",
	}, fiber.StatusCreated))
	send(http.MethodPatch, base+"/"+depID, map[string]any{
		"api_key": "sk-update-secret", "base_url": "https://llm.example.com/other-secret",
	}, fiber.StatusOK)
	send(http.MethodDelete, base+"/"+depID, nil, fiber.StatusNoContent)
	logger.Stop()

	rows, err := database.SQL().QueryContext(context.Background(),
		"SELECT action, resource_id, description FROM audit_logs WHERE resource_type = 'deployment'")
	if err != nil {
		t.Fatalf("query audit logs: %v", err)
	}
	defer func() { _ = rows.Close() }()
	ids := map[string]string{}
	for rows.Next() {
		var action, resourceID, description string
		if err := rows.Scan(&action, &resourceID, &description); err != nil {
			t.Fatalf("scan: %v", err)
		}
		ids[action] = resourceID
		if strings.Contains(description, "secret") {
			t.Errorf("%s description leaks a secret: %s", action, description)
		}
		if action != "delete" && !strings.Contains(description, "https://llm.example.com") {
			t.Errorf("%s description lacks the origin: %s", action, description)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	// A create carries no resource id, as with every other resource.
	want := map[string]string{"create": "", "update": depID, "delete": depID}
	if len(ids) != len(want) {
		t.Fatalf("actions = %v, want %v", ids, want)
	}
	for action, resourceID := range want {
		if got, ok := ids[action]; !ok || got != resourceID {
			t.Errorf("%s resource_id = %q (present %v), want %q", action, got, ok, resourceID)
		}
	}
}
