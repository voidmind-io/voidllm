package app

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/config"
)

func TestPanicRecovery_ReturnsServerErrorWithoutPayload(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	a := &Application{log: slog.New(slog.NewTextHandler(&logs, nil))}
	app := fiber.New()
	app.Use(apierror.RequestIDMiddleware())
	app.Use(a.panicRecovery())
	app.Get("/boom", func(fiber.Ctx) error { panic("payload-marker-123") })
	app.Get("/ok", func(c fiber.Ctx) error { return c.SendString("fine") })

	resp, err := app.Test(httptest.NewRequest("GET", "/boom", nil))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if resp.StatusCode != fiber.StatusInternalServerError {
		t.Errorf("status = %d, want 500", resp.StatusCode)
	}
	if strings.Contains(logs.String(), "payload-marker-123") {
		t.Error("panic value was logged")
	}
	if !strings.Contains(logs.String(), "panic_type=string") || !strings.Contains(logs.String(), "stack=") {
		t.Errorf("panic type and stack missing from log: %q", logs.String())
	}
	if !strings.Contains(logs.String(), "request handler failed") {
		t.Errorf("fixed message not logged: %q", logs.String())
	}

	resp, err = app.Test(httptest.NewRequest("GET", "/ok", nil))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("status after panic = %d, want 200", resp.StatusCode)
	}
}

func TestSetupRoutes_ProxyAppRecoversFromPanics(t *testing.T) {
	t.Parallel()
	a := newTunnelTestApp(t, "http://127.0.0.1:1", 18090, 18490, config.ProxyConfig{})
	a.proxyApp.Get("/__panic", func(fiber.Ctx) error { panic("x") })
	resp, err := a.proxyApp.Test(httptest.NewRequest("GET", "/__panic", nil))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if resp.StatusCode != fiber.StatusInternalServerError {
		t.Errorf("status = %d, want 500", resp.StatusCode)
	}
}
