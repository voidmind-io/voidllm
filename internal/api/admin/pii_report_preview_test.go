// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package admin_test

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// previewApp mounts the PII preview of p behind the key authentication.
func previewApp(f *piiFixture, p *proxy.ProxyHandler) *fiber.App {
	app := fiber.New()
	app.Post("/preview", auth.Middleware(f.keyCache, testHMACSecret), p.PIIPreview)
	return app
}

func runPreview(t *testing.T, app *fiber.App, token, model string) map[string]any {
	t.Helper()
	req := httptest.NewRequest("POST", "/preview", strings.NewReader(
		`{"model":"`+model+`","messages":[{"role":"user","content":"mail jane@example.com"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read preview: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("preview %s: status %d: %s", model, resp.StatusCode, raw)
	}
	out := map[string]any{}
	decodeBody(t, strings.NewReader(string(raw)), &out)
	return out
}
