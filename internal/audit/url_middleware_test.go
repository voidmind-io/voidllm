package audit_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
)

// TestMiddleware_URLsReducedToOrigin sends create and update requests through
// the middleware and reads the stored descriptions back.
func TestMiddleware_URLsReducedToOrigin(t *testing.T) {
	t.Parallel()

	const secretURL = "https://zzsecret:zzsecret@up.example/zzsecret?k=zzsecret"
	logger, database := setupMiddlewareLogger(t, "TestMiddleware_URLsReducedToOrigin")
	app := buildApp(t, logger, []middlewareRoute{
		{method: "POST", path: "/mcp-servers", handler: handlerWithStatus(201)},
		{method: "PATCH", path: "/mcp-servers/:server_id", handler: handlerWithStatus(200)},
		{method: "POST", path: "/models", handler: handlerWithStatus(201)},
		{method: "PATCH", path: "/models/:model_id", handler: handlerWithStatus(200)},
		{method: "PUT", path: "/orgs/:org_id/sso", handler: handlerWithStatus(200)},
		{method: "POST", path: "/orgs/:org_id/budget-alerts", handler: handlerWithStatus(201)},
	})

	requests := []struct{ method, path, body string }{
		{"POST", "/mcp-servers", `{"url":"` + secretURL + `","oauth_token_url":"` + secretURL + `"}`},
		{"PATCH", "/mcp-servers/s1", `{"URL":"` + secretURL + `","oauthTokenUrl":"zzsecret"}`},
		{"POST", "/models", `{"base_url":"` + secretURL + `","deployments":[{"baseUrl":"` + secretURL + `","apiKey":"zzsecret"}],` +
			`"fallbacks":[[{"base-url":"` + secretURL + `"}]],"extra":{"deep":{"Base_URL":["` + secretURL + `"]}}}`},
		{"PATCH", "/models/m1", `{"base_url":{"href":"zzsecret"},"token_endpoint":12345,"redirect_uri":["zzsecret"]}`},
		{"PUT", "/orgs/o1/sso", `{"issuer":"` + secretURL + `","redirect_url":"` + secretURL + `"}`},
		{"POST", "/orgs/o1/budget-alerts", `{"url":"https://hooks.example/zzsecret","nested":[{"Url":"https://hooks.example/zzsecret"}]}`},
	}
	for _, r := range requests {
		req := httptest.NewRequest(r.method, "/api/v1"+r.path, strings.NewReader(r.body))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}
	logger.Stop()

	rows, err := database.SQL().QueryContext(context.Background(), "SELECT resource_type, description FROM audit_logs")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close() //nolint:errcheck // test query
	count := 0
	for rows.Next() {
		var resource, description string
		if err := rows.Scan(&resource, &description); err != nil {
			t.Fatalf("scan: %v", err)
		}
		count++
		if strings.Contains(description, "zzsecret") || strings.Contains(description, "12345") {
			t.Errorf("%s description leaks: %s", resource, description)
		}
		if resource == "budget_alert" {
			if strings.Contains(description, "hooks.example") {
				t.Errorf("budget alert url is not fully redacted: %s", description)
			}
		} else if !strings.Contains(description, "https://up.example") && !strings.Contains(description, "[REDACTED]") {
			t.Errorf("%s description lost the origin: %s", resource, description)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	if count != len(requests) {
		t.Errorf("audit rows = %d, want %d", count, len(requests))
	}
}
