// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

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
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// auditEntry is one stored audit log row.
type auditEntry struct {
	action, resourceType, resourceID, description string
	orgID, actorID, actorKeyID, requestID         string
}

// auditEntries returns every stored audit log row.
func auditEntries(t *testing.T, database *db.DB) []auditEntry {
	t.Helper()
	rows, err := database.SQL().QueryContext(context.Background(),
		"SELECT action, resource_type, resource_id, description, org_id, actor_id, actor_key_id, request_id FROM audit_logs")
	if err != nil {
		t.Fatalf("query audit logs: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var entries []auditEntry
	for rows.Next() {
		var e auditEntry
		if err := rows.Scan(&e.action, &e.resourceType, &e.resourceID, &e.description,
			&e.orgID, &e.actorID, &e.actorKeyID, &e.requestID); err != nil {
			t.Fatalf("scan audit log: %v", err)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("audit log rows: %v", err)
	}
	return entries
}

// auditedApp is the real admin app with audit logging on.
type auditedApp struct {
	app      *fiber.App
	database *db.DB
	keyCache *cache.Cache[string, auth.KeyInfo]
	logger   *audit.Logger
}

func newAuditedApp(t *testing.T, dsn string) auditedApp {
	t.Helper()
	_, database, keyCache := setupTestApp(t, dsn)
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
	return auditedApp{app: app, database: database, keyCache: keyCache, logger: logger}
}

// send performs a request, checks the status and returns the response body.
func (a auditedApp) send(t *testing.T, key, method, path string, body any, want int) []byte {
	t.Helper()
	resp := mcpServerRequest(t, a.app, method, path, key, body)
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

// TestAudit_DeploymentChangesAreRecorded drives the real deployment routes and
// checks the recorded entries, which must carry neither the upstream API key
// nor more of the URL than its origin.
func TestAudit_DeploymentChangesAreRecorded(t *testing.T) {
	t.Parallel()

	a := newAuditedApp(t, "file:TestAudit_Deployments?mode=memory&cache=private")
	key := addTestKey(t, a.keyCache, auth.RoleSystemAdmin, "")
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

	modelID := id(a.send(t, key, http.MethodPost, "/api/v1/models", map[string]any{
		"name": "audit-model", "provider": "openai", "base_url": "https://api.example.com/v1",
	}, fiber.StatusCreated))
	base := "/api/v1/models/" + modelID + "/deployments"
	depID := id(a.send(t, key, http.MethodPost, base, map[string]any{
		"name": "dep-a", "provider": "openai", "api_key": "sk-create-secret",
		"base_url": "https://user:pw-secret@llm.example.com:8443/tenant-secret/v1?token=query-secret",
	}, fiber.StatusCreated))
	a.send(t, key, http.MethodPatch, base+"/"+depID, map[string]any{
		"api_key": "sk-update-secret", "base_url": "https://llm.example.com/other-secret",
	}, fiber.StatusOK)
	a.send(t, key, http.MethodDelete, base+"/"+depID, nil, fiber.StatusNoContent)
	a.logger.Stop()

	var got []auditEntry
	for _, e := range auditEntries(t, a.database) {
		if e.resourceType == "deployment" {
			got = append(got, e)
		}
	}
	// A create carries no resource id, as with every other resource.
	want := map[string]string{"create": "", "update": depID, "delete": depID}
	if len(got) != len(want) {
		t.Fatalf("deployment entries = %+v, want exactly one per action of %v", got, want)
	}
	for _, e := range got {
		resourceID, ok := want[e.action]
		if !ok || e.resourceID != resourceID {
			t.Errorf("entry %s resource_id = %q, want %q (action expected: %v)", e.action, e.resourceID, resourceID, ok)
		}
		delete(want, e.action)
		if strings.Contains(e.description, "secret") {
			t.Errorf("%s description leaks a secret: %s", e.action, e.description)
		}
		if e.action != "delete" && !strings.Contains(e.description, "https://llm.example.com") {
			t.Errorf("%s description lacks the origin: %s", e.action, e.description)
		}
	}
}

// TestAudit_LicenseAndKeyRotationAreRecorded drives the real routes, so an
// entry also shows that the route is inside the audited group.
//
// It must not run in parallel: it replaces the license package's public key.
func TestAudit_LicenseAndKeyRotationAreRecorded(t *testing.T) {
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	licenseKey := licensetest.SignTestJWT(t, priv, licensetest.NewEnterpriseClaims(nil))

	a := newAuditedApp(t, "file:TestAudit_LicenseRotate?mode=memory&cache=private")
	org := mustCreateOrg(t, a.database, "Audit Org", "audit-org")
	user := mustCreateUser(t, a.database, "audit-rotate@example.com", "Audit Rotate")
	team := mustCreateTeam(t, a.database, org.ID, "Audit", "audit")
	mustCreateUserMemberships(t, a.database, org.ID, team.ID, user.ID)
	member := addTestKeyWithUser(t, a.keyCache, auth.RoleMember, org.ID, user.ID)
	sysadmin := addTestKey(t, a.keyCache, auth.RoleSystemAdmin, org.ID)

	keyID, _ := mustCreateUserKeyViaAPI(t, a.app, org.ID, user.ID, team.ID, member)
	a.send(t, member, http.MethodPost, rotateKeyURL(org.ID, keyID), nil, fiber.StatusOK)
	// The handler ignores every field but key; none may be recorded.
	a.send(t, sysadmin, http.MethodPut, "/api/v1/settings/license", map[string]any{
		"key": licenseKey, "license_jwt": licenseKey, "authorization": "Bearer " + licenseKey, "note": licenseKey,
	}, fiber.StatusOK)
	a.logger.Stop()

	var rotate, licensed []auditEntry
	for _, e := range auditEntries(t, a.database) {
		switch {
		case e.resourceType == "license":
			licensed = append(licensed, e)
		case e.resourceType == "key" && e.action == "rotate":
			rotate = append(rotate, e)
		}
	}
	if len(rotate) != 1 || rotate[0].resourceID != keyID {
		t.Errorf("rotate entries = %+v, want one for key %s", rotate, keyID)
	}
	if len(licensed) != 1 || licensed[0].action != "update" || licensed[0].resourceID != "" ||
		licensed[0].description != "" {
		t.Errorf("license entries = %+v, want one update without id and description", licensed)
	}
}
