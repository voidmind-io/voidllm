package admin_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

// TestSetLicense_PublishesWithoutKey verifies that an activation tells the
// other instances to reload, without putting the key in the message or a log.
func TestSetLicense_PublishesWithoutKey(t *testing.T) {
	pubKey, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pubKey)
	key := licensetest.SignTestJWT(t, priv, licensetest.NewEnterpriseClaims(nil))
	signature := key[strings.LastIndex(key, ".")+1:]

	_, database, _ := setupTestApp(t, "file:TestSetLicense_PublishesWithoutKey?mode=memory&cache=private")
	mr := miniredis.RunT(t)
	client, err := voidredis.New("redis://"+mr.Addr(), "test:")
	if err != nil {
		t.Fatalf("redis: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	raw := mr.NewSubscriber()
	raw.Subscribe("test:" + voidredis.ChannelLicense)
	// The publish blocks until its message is taken.
	payloads := make(chan string, 1)
	go func() { payloads <- (<-raw.Messages()).Message }()

	var logs bytes.Buffer
	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		DB: database, HMACSecret: testHMACSecret, KeyCache: keyCache, Redis: client,
		License: license.NewHolder(license.Verify("", false)),
		Log:     slog.New(slog.NewJSONHandler(io.Writer(&logs), &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	req := httptest.NewRequestWithContext(context.Background(), "PUT", "/api/v1/settings/license",
		strings.NewReader(`{"key":"`+key+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+addTestKey(t, keyCache, auth.RoleSystemAdmin, "org"))
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 4 * time.Second})
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Errorf("close: %v", err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	select {
	case msg := <-payloads:
		if msg != "reload" {
			t.Error("the payload is not \"reload\"")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("nothing published on the license channel")
	}
	if strings.Contains(logs.String(), signature) {
		t.Error("the license key was logged")
	}
}
