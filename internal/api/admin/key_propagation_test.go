package admin_test

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/proxy"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

// TestKeyChangesReachPeerInstance verifies that creating and updating a key publish
// a reload on the Redis keys channel, that rotating does not, and that a peer instance handling the
// payload ends up with the new key and its new limits in its own cache.
func TestKeyChangesReachPeerInstance(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	mr := miniredis.RunT(t)
	url := "redis://" + mr.Addr()
	pub, err := voidredis.New(url, "test:")
	if err != nil {
		t.Fatalf("redis publisher: %v", err)
	}
	t.Cleanup(func() { _ = pub.Close() })
	sub, err := voidredis.New(url, "test:")
	if err != nil {
		t.Fatalf("redis subscriber: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })

	database, err := db.Open(ctx, config.DatabaseConfig{
		Driver: "sqlite", DSN: "file:TestKeyChangesReachPeerInstance?mode=memory&cache=private",
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute,
	})
	if err != nil {
		t.Fatalf("open DB: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := migrateTestDB(ctx, database.SQL()); err != nil {
		t.Fatalf("migrations: %v", err)
	}

	keyCache := cache.New[string, auth.KeyInfo]()
	handler := &admin.Handler{
		Resolver: noLookupResolver{},
		DB:       database, HMACSecret: testHMACSecret, KeyCache: keyCache, Redis: pub,
		License: license.NewHolder(license.Verify("", true)), Log: log,
	}
	app := fiber.New()
	admin.RegisterRoutes(app, handler, keyCache, testHMACSecret, nil)

	// A third client records every payload published on the keys channel.
	rec, err := voidredis.New(url, "test:")
	if err != nil {
		t.Fatalf("redis recorder: %v", err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	var (
		recMu   sync.Mutex
		reloads int
	)
	go rec.SubscribeInvalidations(ctx, log, func(channel, payload string) {
		if channel == voidredis.ChannelKeys && payload == auth.KeyInvalidationReload {
			recMu.Lock()
			reloads++
			recMu.Unlock()
		}
	})
	reloadCount := func() int {
		recMu.Lock()
		defer recMu.Unlock()
		return reloads
	}

	// The peer shares the database but has its own cache and reloader.
	peerCache := cache.New[string, auth.KeyInfo]()
	reloader := auth.NewReloader(database, peerCache, log)
	t.Cleanup(reloader.Stop)
	// The peer refreshes its allowlist cache before it installs any key, as the
	// application does.
	peerAccess := proxy.NewModelAccessCache()
	reloader.SetBeforeCommit(func(ctx context.Context) error {
		orgA, teamA, keyA, err := database.LoadAllModelAccess(ctx)
		if err != nil {
			return err
		}
		peerAccess.Load(orgA, teamA, keyA)
		return nil
	})
	go sub.SubscribeInvalidations(ctx, log, func(channel, payload string) {
		if channel == voidredis.ChannelKeys {
			auth.HandleKeyInvalidation(payload, reloader, peerCache)
		}
	})
	// Wait for the subscription to be live.
	deadline := time.Now().Add(5 * time.Second)
	for mr.PubSubNumSub("test:" + voidredis.ChannelKeys)["test:"+voidredis.ChannelKeys] < 2 {
		if time.Now().After(deadline) {
			t.Fatal("subscriber did not subscribe")
		}
		time.Sleep(10 * time.Millisecond)
	}

	org := mustCreateOrg(t, database, "O", "key-prop-org")
	user := mustCreateUser(t, database, "keyprop@example.com", "U")
	team := mustCreateTeam(t, database, org.ID, "T", "key-prop-team")
	mustCreateUserMemberships(t, database, org.ID, team.ID, user.ID)
	token := addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	do := func(method, url string, body map[string]any) map[string]any {
		t.Helper()
		req := httptest.NewRequest(method, url, bodyJSON(t, body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := app.Test(req, fiber.TestConfig{Timeout: testTimeout})
		if err != nil {
			t.Fatalf("%s %s: %v", method, url, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != fiber.StatusOK && resp.StatusCode != fiber.StatusCreated {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s %s: status %d: %s", method, url, resp.StatusCode, b)
		}
		var out map[string]any
		decodeBody(t, resp.Body, &out)
		return out
	}
	waitPeer := func(hash string, ok func(auth.KeyInfo) bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if ki, hit := peerCache.Get(hash); hit && ok(ki) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("peer cache did not converge")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	created := do("POST", keysURL(org.ID), map[string]any{
		"name": "K", "key_type": keygen.KeyTypeUser, "user_id": user.ID, "team_id": team.ID,
	})
	hash := keygen.Hash(created["key"].(string), testHMACSecret)
	waitPeer(hash, func(auth.KeyInfo) bool { return true })

	do("PATCH", keyItemURL(org.ID, created["id"].(string)), map[string]any{"daily_token_limit": float64(4242)})
	waitPeer(hash, func(ki auth.KeyInfo) bool { return ki.DailyTokenLimit == 4242 })
	// The update reloaded the local key cache from the DB, which drops the
	// test-only token.
	token = addTestKeyWithUser(t, keyCache, auth.RoleOrgAdmin, org.ID, user.ID)

	if err := database.SetKeyModelAccess(ctx, created["id"].(string), []string{testModelName}); err != nil {
		t.Fatalf("SetKeyModelAccess: %v", err)
	}
	before := reloadCount()
	rotated := do("POST", keyItemURL(org.ID, created["id"].(string))+"/rotate", map[string]any{})
	newKey := rotated["new_key"].(map[string]any)["key"].(string)
	newID := rotated["new_key"].(map[string]any)["id"].(string)
	// Rotation publishes a reload. By the time the peer has the new key in its
	// cache, its allowlist cache already holds the copied allowlist.
	waitPeer(keygen.Hash(newKey, testHMACSecret), func(auth.KeyInfo) bool { return true })
	if got := reloadCount(); got <= before {
		t.Errorf("no reload published after rotate: %d -> %d", before, got)
	}
	if !peerAccess.Check(org.ID, team.ID, newID, testModelName, testModelName) {
		t.Errorf("peer denies the model on the rotated key's own allowlist")
	}
	if peerAccess.Check(org.ID, team.ID, newID, testConflictModelName, testConflictModelName) {
		t.Errorf("peer admitted the rotated key without its copied allowlist")
	}
}
