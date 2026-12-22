package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii"
)

const previewTestBody = `{"model":"test-model","messages":[{"role":"user","content":"mail jane@example.com"}]}`

// previewRequest posts body to path on app with an optional bearer key and
// returns status, headers and the response body.
func previewRequest(t *testing.T, app *fiber.App, path, key, body string) (int, http.Header, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := app.Test(req, tunnelTestTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close body: %v", err)
		}
	}()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, resp.Header, string(b)
}

func TestPlaygroundPIIPreview_NotSwallowedByTunnel(t *testing.T) {
	t.Parallel()

	modes := []struct {
		name        string
		proxyPort   int
		adminPort   int
		hostingApp  func(a *Application) *fiber.App
		withEngine  bool
		wantReason  string
		wantApplies bool
	}{
		{"single port, pii disabled", 18090, 0, func(a *Application) *fiber.App { return a.proxyApp }, false, "pii_disabled", false},
		{"dual port, pii disabled", 18091, 18544, func(a *Application) *fiber.App { return a.adminApp }, false, "pii_disabled", false},
		{"single port, private model", 18092, 0, func(a *Application) *fiber.App { return a.proxyApp }, true, "model_private", false},
		{"dual port, private model", 18093, 18545, func(a *Application) *fiber.App { return a.adminApp }, true, "model_private", false},
	}
	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			upstream, captured := tunnelUpstream(t)
			a := newTunnelTestApp(t, upstream.URL, tc.proxyPort, tc.adminPort, config.ProxyConfig{})
			if tc.withEngine {
				a.proxyHandler.PIIEngine = pii.NewEngine([]byte("preview-test-secret-32-bytes-0000"), nil)
			}
			key := issueTunnelTestKey(t, a, auth.KeyInfo{ID: "key-p", OrgID: "org-1", Role: "member"})

			status, hdr, body := previewRequest(t, tc.hostingApp(a), "/api/v1/playground/pii-preview", key, previewTestBody)
			if status != http.StatusOK {
				t.Fatalf("status = %d, body %s", status, body)
			}
			if !strings.Contains(body, `"reason":"`+tc.wantReason+`"`) {
				t.Errorf("body = %s, want reason %s", body, tc.wantReason)
			}
			if got := hdr.Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if got := hdr.Get("Pragma"); got != "no-cache" {
				t.Errorf("Pragma = %q, want no-cache", got)
			}
			if captured.Path != "" {
				t.Errorf("preview reached the upstream with path %q", captured.Path)
			}
		})
	}
}

func TestPlaygroundPIIPreview_RequiresAuth(t *testing.T) {
	t.Parallel()

	upstream, captured := tunnelUpstream(t)
	a := newTunnelTestApp(t, upstream.URL, 18094, 0, config.ProxyConfig{})
	status, _, body := previewRequest(t, a.proxyApp, "/api/v1/playground/pii-preview", "", previewTestBody)
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401, body %s", status, body)
	}
	if captured.Path != "" {
		t.Errorf("upstream was reached: %q", captured.Path)
	}
}

func TestPlaygroundPIIPreview_NotReachableOnV1(t *testing.T) {
	t.Parallel()

	upstream, captured := tunnelUpstream(t)
	a := newTunnelTestApp(t, upstream.URL, 18095, 0, config.ProxyConfig{})
	key := issueTunnelTestKey(t, a, auth.KeyInfo{ID: "key-v", OrgID: "org-1", Role: "member"})

	status, _, body := previewRequest(t, a.proxyApp, "/v1/pii-preview", key, previewTestBody)
	if status == http.StatusOK || strings.Contains(body, `"reason"`) {
		t.Fatalf("/v1/pii-preview answered like the preview: %d %s", status, body)
	}
	if captured.Path != "" {
		t.Errorf("upstream was reached: %q", captured.Path)
	}
}
