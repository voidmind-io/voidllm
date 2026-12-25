// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package audit_test

import (
	"context"
	"encoding/json"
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
	logger, database := setupMiddlewareLogger(t)
	app := buildApp(t, logger, []middlewareRoute{
		{method: "POST", path: "/mcp-servers", handler: handlerWithStatus(201)},
		{method: "PATCH", path: "/mcp-servers/:server_id", handler: handlerWithStatus(200)},
		{method: "POST", path: "/models", handler: handlerWithStatus(201)},
		{method: "PATCH", path: "/models/:model_id", handler: handlerWithStatus(200)},
		{method: "PUT", path: "/orgs/:org_id/sso", handler: handlerWithStatus(200)},
		{method: "POST", path: "/orgs/:org_id/budget-alerts", handler: handlerWithStatus(201)},
	})

	const origin, redacted = `"https://up.example"`, `"[REDACTED]"`
	// want is the stored description of each request, per field.
	requests := []struct{ method, path, body, want string }{
		{"POST", "/mcp-servers", `{"url":"` + secretURL + `","oauth_token_url":"` + secretURL + `"}`,
			`{"url":` + origin + `,"oauth_token_url":` + origin + `}`},
		{"PATCH", "/mcp-servers/s1", `{"URL":"` + secretURL + `","oauthTokenUrl":"zzsecret"}`,
			`{"URL":` + origin + `,"oauthTokenUrl":` + redacted + `}`},
		{"POST", "/models", `{"base_url":"` + secretURL + `","deployments":[{"baseUrl":"` + secretURL + `","apiKey":"zzsecret"}],` +
			`"fallbacks":[[{"base-url":"` + secretURL + `"}]],"extra":{"deep":{"Base_URL":["` + secretURL + `"]}}}`,
			`{"base_url":` + origin + `,"deployments":[{"baseUrl":` + origin + `,"apiKey":` + redacted + `}],` +
				`"fallbacks":[[{"base-url":` + origin + `}]],"extra":{"deep":{"Base_URL":[` + origin + `]}}}`},
		{"PATCH", "/models/m1", `{"base_url":{"href":"zzsecret"},"token_endpoint":12345,"redirect_uri":["zzsecret"]}`,
			`{"base_url":` + redacted + `,"token_endpoint":` + redacted + `,"redirect_uri":[` + redacted + `]}`},
		{"PUT", "/orgs/o1/sso", `{"issuer":"` + secretURL + `","redirect_url":"` + secretURL + `"}`,
			`{"issuer":` + origin + `,"redirect_url":` + origin + `}`},
		{"POST", "/orgs/o1/budget-alerts", `{"url":"https://hooks.example/zzsecret","nested":[{"Url":"https://hooks.example/zzsecret"}]}`,
			`{"url":` + redacted + `,"nested":[{"Url":` + redacted + `}]}`},
	}
	want := map[string]bool{}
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
		want[canonicalJSON(t, r.want)] = true
	}
	logger.Stop()

	rows, err := database.SQL().QueryContext(context.Background(), "SELECT description FROM audit_logs")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close() //nolint:errcheck // test query
	for rows.Next() {
		var description string
		if err := rows.Scan(&description); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got := canonicalJSON(t, description)
		if !want[got] {
			t.Errorf("unexpected description: %s", got)
		}
		delete(want, got)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	for missing := range want {
		t.Errorf("no entry with description %s", missing)
	}
}

// canonicalJSON re-encodes raw with sorted object keys.
func canonicalJSON(t *testing.T, raw string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(out)
}
