// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package audit_test

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/audit"
)

// TestMiddleware_PersonalResourceRecordsOnlyIDAndAlias verifies that a request
// a handler marked with audit.MarkPersonal never persists the request body: the
// URL and every other field stay out of the audit description, only the alias
// and the resource id are recorded.
func TestMiddleware_PersonalResourceRecordsOnlyIDAndAlias(t *testing.T) {
	t.Parallel()

	logger, database := setupMiddlewareLogger(t)
	app := buildApp(t, logger, []middlewareRoute{
		{method: "POST", path: "/me/mcp-servers", handler: func(c fiber.Ctx) error {
			audit.MarkPersonal(c, "srv-123")
			return c.Status(201).JSON(fiber.Map{})
		}},
	})

	body := `{"name":"Private Name","alias":"my-alias","url":"https://private.example.com/mcp","auth_header":"X-Token"}`
	req := httptest.NewRequest("POST", "/api/v1/me/mcp-servers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()
	logger.Stop()

	var description, resourceID, resourceType string
	row := database.SQL().QueryRowContext(context.Background(),
		"SELECT description, resource_id, resource_type FROM audit_logs LIMIT 1")
	if err := row.Scan(&description, &resourceID, &resourceType); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if resourceType != "mcp_server" || resourceID != "srv-123" {
		t.Errorf("resource = %s/%s, want mcp_server/srv-123", resourceType, resourceID)
	}
	if !strings.Contains(description, "my-alias") {
		t.Errorf("description %q must carry the alias", description)
	}
	for _, leaked := range []string{"private.example.com", "Private Name", "X-Token"} {
		if strings.Contains(description, leaked) {
			t.Errorf("description %q leaks %q", description, leaked)
		}
	}
}
