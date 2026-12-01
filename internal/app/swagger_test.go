package app

import (
	"io"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
)

func TestSwaggerUIPage(t *testing.T) {
	t.Parallel()

	fiberApp := fiber.New()
	registerSwaggerHandlers(fiberApp)

	resp, err := fiberApp.Test(httptest.NewRequest("GET", "/api/docs", nil))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "script-src 'self'", "object-src 'none'", "form-action 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q missing %q", csp, want)
		}
	}
	if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP must not allow unsafe-eval: %q", csp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	html := string(body)
	if strings.Contains(html, "http://") || strings.Contains(html, "https://") {
		t.Errorf("page references an absolute URL:\n%s", html)
	}
	if strings.Contains(html, "<script>") {
		t.Errorf("page contains an inline script")
	}
	refs := regexp.MustCompile(`(?:src|href)="([^"]+)"`).FindAllStringSubmatch(html, -1)
	if len(refs) != 3 {
		t.Fatalf("got %d asset references, want 3", len(refs))
	}
	for _, m := range refs {
		if !strings.HasPrefix(m[1], "/swagger-ui/") {
			t.Errorf("asset %q is not under /swagger-ui/", m[1])
		}
	}
}
