// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package audit_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/audit"
	"github.com/voidmind-io/voidllm/internal/config"
)

// A PII policy write whose handler records no change leaves a warning and no
// entry, so its body is never recorded and the entry is not filed under the
// caller's organization.
func TestMiddleware_PIIPolicyBodyNeverRecorded(t *testing.T) {
	t.Parallel()

	database := newTestDB(t)
	var logs bytes.Buffer
	logger := audit.NewLogger(database, config.AuditConfig{BufferSize: 10, FlushInterval: time.Hour},
		slog.New(slog.NewTextHandler(&logs, nil)))
	logger.Start()
	app := buildApp(t, logger, []middlewareRoute{
		{method: "PUT", path: "/orgs/:org_id/pii-policy", handler: handlerWithStatus(200)},
	})

	req := httptest.NewRequest("PUT", "/api/v1/orgs/o1/pii-policy",
		strings.NewReader(`{"always_mask":[{"term":"Zylkorp Holding","type":"ORG"}],"never_mask":["Quibblewick"]}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Errorf("drain body: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close body: %v", err)
	}
	logger.Stop()

	var entries int
	if err := database.SQL().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM audit_logs").Scan(&entries); err != nil {
		t.Fatalf("count: %v", err)
	}
	if entries != 0 {
		t.Errorf("entries = %d, want none", entries)
	}
	if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "pii policy write not recorded") ||
		strings.Contains(got, "Zylkorp") || strings.Contains(got, "Quibblewick") {
		t.Errorf("logs = %s", got)
	}
}
