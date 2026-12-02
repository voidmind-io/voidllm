package app

import (
	"io"
	"log/slog"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
)

func TestSPAHandler_FrameHeaders(t *testing.T) {
	t.Parallel()

	fiberApp := fiber.New()
	fiberApp.Get("/v1/models", func(c fiber.Ctx) error { return c.SendString("{}") })
	registerSPAHandler(fiberApp, slog.New(slog.NewTextHandler(io.Discard, nil)))

	tests := []struct {
		path      string
		wantFrame bool
	}{
		{path: "/", wantFrame: true},
		{path: "/index.html", wantFrame: true},
		{path: "/some/client/route", wantFrame: true},
		{path: "/v1/models", wantFrame: false},
		{path: "/v1/unknown", wantFrame: true},
		{path: "/api/v1/unknown", wantFrame: true},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			resp, err := fiberApp.Test(httptest.NewRequest("GET", tc.path, nil))
			if err != nil {
				t.Fatalf("request: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()

			xfo := resp.Header.Get("X-Frame-Options")
			csp := resp.Header.Get("Content-Security-Policy")
			if tc.wantFrame {
				if xfo != "DENY" || csp != "frame-ancestors 'none'" {
					t.Errorf("X-Frame-Options = %q, CSP = %q; want DENY and frame-ancestors 'none'", xfo, csp)
				}
				return
			}
			if xfo != "" || csp != "" {
				t.Errorf("X-Frame-Options = %q, CSP = %q; want both absent", xfo, csp)
			}
		})
	}
}
