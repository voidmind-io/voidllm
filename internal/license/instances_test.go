// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/dbtest"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/licensetest"
)

type syncLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// cluster is two database handles on one SQLite file and a key signer.
type cluster struct {
	a, b *db.DB
	log  *slog.Logger
	logs *syncLog
	keys []string
	sign func(id string, issued, ttl time.Duration, mod ...func(*license.LicenseClaims)) string
}

func newCluster(t *testing.T) *cluster {
	t.Helper()
	pub, priv := licensetest.NewTestKeypair(t)
	licensetest.WithTestPublicKey(t, pub)
	ctx := context.Background()
	cfg := config.DatabaseConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "v.db"),
		MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Minute}
	open := func() *db.DB {
		d, err := db.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := d.Close(); err != nil {
				t.Errorf("close: %v", err)
			}
		})
		return d
	}
	dbtest.Write(t, cfg.DSN)
	c := &cluster{a: open(), logs: &syncLog{}}
	c.b = open()
	c.log = slog.New(slog.NewJSONHandler(c.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	now := time.Now().UTC().Truncate(time.Second)
	c.sign = func(id string, issued, ttl time.Duration, mod ...func(*license.LicenseClaims)) string {
		claims := licensetest.NewEnterpriseClaims([]string{license.FeatureAuditLogs})
		claims.ID = id
		claims.IssuedAt = jwt.NewNumericDate(now.Add(issued))
		claims.ExpiresAt = jwt.NewNumericDate(now.Add(ttl))
		for _, m := range mod {
			m(&claims)
		}
		key := licensetest.SignTestJWT(t, priv, claims)
		c.keys = append(c.keys, key)
		return key
	}
	t.Cleanup(func() {
		for _, key := range c.keys {
			// The signature is the part that makes a key usable.
			if strings.Contains(c.logs.String(), key[strings.LastIndex(key, ".")+1:]) {
				t.Error("a license key was logged")
			}
		}
	})
	return c
}

func (c *cluster) holder(t *testing.T, key string) *license.Holder {
	t.Helper()
	h := license.NewHolder(license.Verify("", false))
	if key != "" {
		c.activate(t, h, c.a, key)
	}
	return h
}

func (c *cluster) activate(t *testing.T, h *license.Holder, d *db.DB, key string) {
	t.Helper()
	lic, err := license.ValidateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Activate(lic, key, func() error {
		return d.SetSetting(context.Background(), "license_jwt", key)
	}); err != nil {
		t.Fatal(err)
	}
}

func (c *cluster) stored(t *testing.T) string {
	t.Helper()
	v, err := c.a.GetSetting(context.Background(), "license_jwt")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func trial(c *license.LicenseClaims) { c.Trial = true }

func TestSync_Activation(t *testing.T) {
	c := newCluster(t)
	ha, hb := c.holder(t, ""), c.holder(t, "")
	adopted := 0
	cfg := license.SyncConfig{DB: c.b, Log: c.log, OnAdopt: func(context.Context) { adopted++ }}
	step := func(name, activate, want string, wantAdopted int) {
		t.Helper()
		if activate != "" {
			c.activate(t, ha, c.a, activate)
		}
		license.Sync(context.Background(), hb, cfg)
		if hb.Key() != want || adopted != wantAdopted {
			t.Errorf("%s: took wrong key or adopted %d times, want %d", name, adopted, wantAdopted)
		}
	}
	first := c.sign("one", -time.Hour, 24*time.Hour)
	step("first activation", first, first, 1)
	step("unchanged", "", first, 1)
	newer := c.sign("one", 0, 24*time.Hour)
	step("newer issue", newer, newer, 2)
	step("older issue of the same license", c.sign("one", -time.Minute, 48*time.Hour), newer, 2)
	other := c.sign("two", -2*time.Hour, 24*time.Hour)
	step("another license", other, other, 3)
	if !hb.Load().HasFeature(license.FeatureAuditLogs) {
		t.Error("the adopted license is not in force")
	}
}

type brokenDB struct{ *db.DB }

func (brokenDB) GetSetting(context.Context, string) (string, error) {
	return "", errors.New("database is down")
}

func TestSync_KeepsCurrentLicense(t *testing.T) {
	c := newCluster(t)
	current := c.sign("one", -time.Hour, 24*time.Hour)
	ended := c.sign("trial", 0, 24*time.Hour, trial)
	endedLic, err := license.ValidateKey(ended)
	if err != nil {
		t.Fatal(err)
	}
	if err := license.RecordEndedTrial(context.Background(), c.a, endedLic); err != nil {
		t.Fatal(err)
	}
	foreign := c.sign("bound", 0, 24*time.Hour, trial, func(l *license.LicenseClaims) { l.InstanceID = "elsewhere" })
	expiredIssue := c.sign("two", 0, -time.Hour)
	for name, value := range map[string]string{
		"empty": "", "garbage": "not-a-key", "expired": expiredIssue, "ended trial": ended,
		"trial of another instance": foreign,
	} {
		h := c.holder(t, current)
		if err := c.a.SetSetting(context.Background(), "license_jwt", value); err != nil {
			t.Fatal(err)
		}
		if license.Sync(context.Background(), h, license.SyncConfig{DB: c.b, Log: c.log}) || h.Key() != current {
			t.Errorf("%s: the current license was replaced", name)
		}
	}

	h := c.holder(t, current)
	if err := c.a.SetSetting(context.Background(), "license_jwt", c.sign("two", 0, 24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if license.Sync(context.Background(), h, license.SyncConfig{DB: brokenDB{c.b}, Log: c.log, InstanceID: "i"}) || h.Key() != current {
		t.Error("a database error replaced the license")
	}
	dev := license.NewHolder(license.Verify("", true))
	if license.Sync(context.Background(), dev, license.SyncConfig{DB: c.b, Log: c.log}) {
		t.Error("the development license was replaced")
	}
}

// verifyServer answers every request with resp, after running before.
func verifyServer(t *testing.T, before func(), resp map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if before != nil {
			before()
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// heartbeat runs one instance's heartbeat until done is signalled.
func heartbeat(t *testing.T, h *license.Holder, cfg license.HeartbeatConfig, done <-chan struct{}) {
	t.Helper()
	cfg.InitialDelay = time.Millisecond
	stop := license.StartHeartbeat(h, h.Key(), cfg)
	defer stop()
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("the heartbeat did not finish")
	}
}

func signal(ch chan struct{}) func(context.Context) {
	return func(context.Context) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func TestRenewal_ReachesOtherInstance(t *testing.T) {
	c := newCluster(t)
	old := c.sign("one", -time.Hour, 24*time.Hour)
	renewed := c.sign("one", 0, 720*time.Hour)
	ha := c.holder(t, old)
	hb := c.holder(t, old)
	srv := verifyServer(t, nil, map[string]string{"status": "active", "key": renewed})
	done := make(chan struct{}, 1)
	heartbeat(t, ha, license.HeartbeatConfig{ServerURL: srv.URL, Log: c.log, DB: c.a, OnRenewed: signal(done)}, done)

	if c.stored(t) != renewed {
		t.Fatal("the renewal was not stored")
	}
	license.Sync(context.Background(), hb, license.SyncConfig{DB: c.b, Log: c.log})
	if hb.Key() != renewed {
		t.Error("the other instance does not use the renewal")
	}
}

// A renewal that arrives after another instance stored a new key is dropped.
func TestRenewal_StaleAgainstNewKey(t *testing.T) {
	c := newCluster(t)
	old := c.sign("one", -time.Hour, 24*time.Hour)
	renewed := c.sign("one", 0, 720*time.Hour)
	entered := c.sign("two", 0, 24*time.Hour)
	ha := c.holder(t, old)
	srv := verifyServer(t, func() {
		if err := c.b.SetSetting(context.Background(), "license_jwt", entered); err != nil {
			t.Error(err)
		}
	}, map[string]string{"status": "active", "key": renewed})

	// The first call runs before the beat, the second one after the drop.
	done := make(chan struct{}, 1)
	calls := 0
	heartbeat(t, ha, license.HeartbeatConfig{ServerURL: srv.URL, Log: c.log, DB: c.a,
		Sync: func(ctx context.Context) {
			license.Sync(ctx, ha, license.SyncConfig{DB: c.a, Log: c.log})
			if calls++; calls == 2 {
				done <- struct{}{}
			}
		},
		OnRenewed: func(context.Context) { t.Error("a stale renewal was applied") },
	}, done)

	if c.stored(t) != entered || ha.Key() != entered {
		t.Error("the new key was lost")
	}
}

func TestTrialEnd_ReachesOtherInstance(t *testing.T) {
	c := newCluster(t)
	key := c.sign("trial", 0, 24*time.Hour, trial)
	ha := c.holder(t, key)
	hb := c.holder(t, key)
	srv := verifyServer(t, nil, map[string]string{"status": "revoked"})
	done := make(chan struct{}, 1)
	heartbeat(t, ha, license.HeartbeatConfig{ServerURL: srv.URL, Log: c.log, DB: c.a, OnDowngrade: signal(done)}, done)

	state := license.NewExpiryState(false)
	downgraded := 0
	cfg := license.SyncConfig{DB: c.b, Log: c.log, State: state,
		OnDowngrade: func(context.Context) { downgraded++ }}
	license.Sync(context.Background(), hb, cfg)
	license.Sync(context.Background(), hb, cfg)
	if hb.Load().Edition() != license.EditionCommunity || downgraded != 1 || !state.Expired() || !state.WasTrial() {
		t.Errorf("edition = %s, downgraded %d times", hb.Load().Edition(), downgraded)
	}
}

func TestStartSync_TriggerAndStop(t *testing.T) {
	c := newCluster(t)
	h := c.holder(t, "")
	key := c.sign("one", 0, 24*time.Hour)
	if err := c.a.SetSetting(context.Background(), "license_jwt", key); err != nil {
		t.Fatal(err)
	}
	trigger := make(chan struct{}, 1)
	done := make(chan struct{}, 1)
	stopSync := license.StartSync(h, license.SyncConfig{DB: c.b, Log: c.log, Interval: time.Hour,
		Trigger: trigger, OnAdopt: signal(done)})
	trigger <- struct{}{}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("the trigger did not sync")
	}
	stopHeartbeat := license.StartHeartbeat(h, key, license.HeartbeatConfig{Log: c.log, InitialDelay: time.Hour})
	stopSync()
	stopHeartbeat()

	buf := make([]byte, 1<<20)
	for range 1000 {
		stacks := string(buf[:runtime.Stack(buf, true)])
		if !strings.Contains(stacks, "license.StartSync.func") && !strings.Contains(stacks, "license.StartHeartbeat.func") {
			return
		}
		runtime.Gosched()
	}
	t.Error("a goroutine is left after stop")
}
