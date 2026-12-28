// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// testClock is a manually advanced clock.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock { return &testClock{now: time.Now().UTC().Truncate(time.Second)} }

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// answers serves the given answers in order and repeats the last one. A status
// of 0 means 200 with the body.
type answer struct {
	status int
	body   string
}

func answerServer(t *testing.T, answers ...answer) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a := answers[min(int(calls.Add(1))-1, len(answers)-1)]
		if a.status != 0 {
			w.WriteHeader(a.status)
		}
		if _, err := w.Write([]byte(a.body)); err != nil {
			t.Errorf("write answer: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

var activeAnswer = answer{body: `{"status":"active"}`}

func TestHeartbeatRetrySchedule(t *testing.T) {
	t.Parallel()
	failing := answer{status: http.StatusInternalServerError}
	srv, calls := answerServer(t, failing, failing, failing, failing, failing, activeAnswer, failing)
	clock := newTestClock()
	asked := make(chan time.Duration)
	fire := make(chan time.Time)
	lic := testEnterprise("c", false, 240*time.Hour)
	holder := NewHolder(lic)

	stop := StartHeartbeat(holder, "secret-key", HeartbeatConfig{
		ServerURL: srv.URL, Log: discardLogger(), DB: newFakeSettings(),
		InitialDelay: time.Minute,
		now:          clock.Now,
		random:       func() float64 { return 0 },
		newTimer: func(d time.Duration) (<-chan time.Time, func()) {
			asked <- d
			return fire, func() {}
		},
	})

	var got []time.Duration
	for range 8 {
		d := <-asked
		got = append(got, d)
		if len(got) < 8 {
			clock.advance(d)
			fire <- clock.Now()
		}
	}
	stop()

	want := []time.Duration{time.Minute, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, time.Hour,
		DefaultInterval, time.Minute}
	if !slices.Equal(got, want) {
		t.Errorf("pauses = %v, want %v", got, want)
	}
	if calls.Load() != 7 {
		t.Errorf("requests = %d, want 7", calls.Load())
	}
	if holder.Load() != License(lic) {
		t.Error("a failed heartbeat changed the license")
	}
}

func TestHeartbeatRetryByFailure(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		answer answer
		want   time.Duration
	}{
		{"400", answer{status: 400}, time.Hour},
		{"401", answer{status: 401}, time.Hour},
		{"404", answer{status: 404}, time.Hour},
		{"408", answer{status: 408}, time.Minute},
		{"429", answer{status: 429}, time.Minute},
		{"502", answer{status: 502}, time.Minute},
		{"unreadable", answer{body: "<html>"}, time.Minute},
		{"server reported error", answer{body: `{"status":"error"}`}, time.Minute},
		{"answered", activeAnswer, DefaultInterval},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := answerServer(t, tt.answer)
			var logs bytes.Buffer
			lic := testEnterprise("c", false, 240*time.Hour)
			holder := NewHolder(lic)
			_, wait := runHeartbeat(context.Background(), holder, "secret-key", HeartbeatConfig{
				ServerURL: srv.URL, DB: newFakeSettings(), random: func() float64 { return 0 },
				Log: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			})
			if wait != tt.want {
				t.Errorf("wait = %v, want %v", wait, tt.want)
			}
			if holder.Load() != License(lic) {
				t.Error("the license changed")
			}
			if strings.Contains(logs.String(), "secret-key") {
				t.Errorf("the license key was logged: %s", logs.String())
			}
		})
	}

	t.Run("transport", func(t *testing.T) {
		t.Parallel()
		var logs bytes.Buffer
		_, wait := runHeartbeat(context.Background(), newCommunityHolder(), "secret-key", HeartbeatConfig{
			ServerURL: "http://127.0.0.1:1", random: func() float64 { return 1 },
			Log: slog.New(slog.NewJSONHandler(&logs, nil)),
		})
		if wait != time.Minute+6*time.Second {
			t.Errorf("wait = %v, want the first pause plus the full jitter", wait)
		}
		if strings.Contains(logs.String(), "secret-key") {
			t.Errorf("the license key was logged: %s", logs.String())
		}
	})
}

// Instances on one database follow one retry slot.
func TestHeartbeatRetrySlotIsShared(t *testing.T) {
	t.Parallel()
	srv, calls := answerServer(t, answer{status: 503}, answer{status: 503}, activeAnswer)
	db := newFakeSettings()
	clock := newTestClock()
	cfg := HeartbeatConfig{ServerURL: srv.URL, Log: discardLogger(), DB: db, now: clock.Now,
		random: func() float64 { return 0 }}
	beat := func() time.Duration {
		_, wait := runHeartbeat(context.Background(), newCommunityHolder(), "k", cfg)
		return wait
	}
	for i, step := range []struct {
		advance, wait time.Duration
		calls         int64
	}{
		{0, time.Minute, 1}, // first instance fails
		{0, time.Minute, 1}, // second one waits for the slot
		{30 * time.Second, 30 * time.Second, 1},
		{30 * time.Second, 5 * time.Minute, 2}, // next attempt, counted on
		{time.Minute, 4 * time.Minute, 2},
		{4 * time.Minute, DefaultInterval, 3},
		{0, DefaultInterval, 3}, // answered: the others do not ask
	} {
		clock.advance(step.advance)
		if got := beat(); got != step.wait || calls.Load() != step.calls {
			t.Errorf("step %d: wait %v, requests %d; want %v, %d", i, got, calls.Load(), step.wait, step.calls)
		}
	}
}

func TestHeartbeatReissuedKey(t *testing.T) {
	pub, priv := newTestKeypair(t)
	withTestPublicKey(t, pub)
	now := time.Now().UTC().Truncate(time.Second)
	exp := now.Add(240 * time.Hour)
	type mod = func(*LicenseClaims)
	sign := func(mods ...mod) string {
		claims := LicenseClaims{
			RegisteredClaims: jwt.RegisteredClaims{ID: "lic", Issuer: "voidllm.ai",
				IssuedAt: jwt.NewNumericDate(now.Add(-time.Hour)), ExpiresAt: jwt.NewNumericDate(exp)},
			Plan: "enterprise", Features: []string{FeatureAuditLogs, FeatureSSOOIDC},
			MaxOrgs: -1, MaxTeams: -1, CustomerID: "cust",
		}
		for _, m := range mods {
			m(&claims)
		}
		return signTestJWT(t, priv, claims)
	}
	newer := func(c *LicenseClaims) { c.IssuedAt = jwt.NewNumericDate(now) }
	fewer := func(c *LicenseClaims) { c.Features = []string{FeatureAuditLogs} }
	current := sign()

	for _, tt := range []struct {
		name  string
		key   string
		taken bool
	}{
		{"feature removed", sign(newer, fewer), true},
		{"plan changed", sign(newer, func(c *LicenseClaims) { c.Plan = "pro" }), true},
		{"limit changed", sign(newer, func(c *LicenseClaims) { c.MaxTeams = 7 }), true},
		{"later expiry and other features", sign(newer, fewer, func(c *LicenseClaims) {
			c.ExpiresAt = jwt.NewNumericDate(exp.Add(time.Hour))
		}), true},
		{"nothing changed", sign(newer), false},
		{"not issued later", sign(fewer), false},
		{"lower expiry", sign(newer, fewer, func(c *LicenseClaims) {
			c.ExpiresAt = jwt.NewNumericDate(exp.Add(-time.Hour))
		}), false},
		{"other customer", sign(newer, fewer, func(c *LicenseClaims) { c.CustomerID = "else" }), false},
		{"other ID", sign(newer, fewer, func(c *LicenseClaims) { c.ID = "else" }), false},
		{"no ID", sign(newer, fewer, func(c *LicenseClaims) { c.ID = "" }), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, err := json.Marshal(verifyResponse{Status: "active", Key: tt.key})
			if err != nil {
				t.Fatal(err)
			}
			srv, _ := answerServer(t, answer{body: string(body)})
			lic, err := ValidateKey(current)
			if err != nil {
				t.Fatal(err)
			}
			holder := NewHolder(lic)
			db := newFakeSettings()
			db.m[licenseSetting] = current
			renewed := 0
			got, _ := runHeartbeat(context.Background(), holder, current, HeartbeatConfig{
				ServerURL: srv.URL, Log: discardLogger(), DB: db,
				OnRenewed: func(context.Context) { renewed++ },
			})
			want, wantRenewed := current, 0
			if tt.taken {
				want, wantRenewed = tt.key, 1
			}
			if got != want || db.m[licenseSetting] != want || renewed != wantRenewed {
				t.Errorf("taken = %t, renewed = %d, want taken %t", got == tt.key, renewed, tt.taken)
			}
		})
	}
}

// refusingSettings fails every conditional write while down is set.
type refusingSettings struct {
	*fakeSettings
	down atomic.Bool
}

func (r *refusingSettings) CompareAndSwapSetting(ctx context.Context, k, old, v string) (bool, error) {
	if r.down.Load() && k == licenseSetting {
		return false, errors.New("database is down")
	}
	return r.fakeSettings.CompareAndSwapSetting(ctx, k, old, v)
}

// A renewal that cannot be stored is in force, does not count as sent and is
// stored as soon as the database accepts it.
func TestHeartbeatUnsavedRenewal(t *testing.T) {
	pub, priv := newTestKeypair(t)
	withTestPublicKey(t, pub)
	key := signTestJWT(t, priv, LicenseClaims{
		RegisteredClaims: jwt.RegisteredClaims{Issuer: "voidllm.ai",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(240 * time.Hour))},
		CustomerID: "cust",
	})
	body, err := json.Marshal(verifyResponse{Status: "active", Key: key})
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := answerServer(t, answer{body: string(body)})
	db := &refusingSettings{fakeSettings: newFakeSettings()}
	db.m[licenseSetting] = "old"
	db.down.Store(true)
	holder := newCommunityHolder()
	holder.seedKey("old")
	state := &beatState{}
	cfg := HeartbeatConfig{ServerURL: srv.URL, Log: discardLogger(), DB: db, state: state,
		random: func() float64 { return 0 }}

	got, wait := runHeartbeat(context.Background(), holder, "old", cfg)
	if got != key || wait != time.Minute || db.m[lastSentSetting] != "" {
		t.Fatalf("renewed = %t, wait %v, sent marker %q", got == key, wait, db.m[lastSentSetting])
	}
	if state.flush(context.Background(), holder, cfg) {
		t.Fatal("flush succeeded while the database is down")
	}
	db.down.Store(false)
	if !state.flush(context.Background(), holder, cfg) || db.m[licenseSetting] != key {
		t.Fatal("the renewal was not stored afterwards")
	}
}

// readOnlySettings refuses every write.
type readOnlySettings struct{ *fakeSettings }

func (readOnlySettings) SetSetting(context.Context, string, string) error {
	return errors.New("read-only")
}

func (readOnlySettings) CompareAndSwapSetting(context.Context, string, string, string) (bool, error) {
	return false, errors.New("read-only")
}

// A database that refuses writes must not pin the pause at its first step.
func TestHeartbeatRetryGrowsWithoutWrites(t *testing.T) {
	t.Parallel()
	srv, _ := answerServer(t, answer{status: 500})
	cfg := HeartbeatConfig{ServerURL: srv.URL, Log: discardLogger(), DB: readOnlySettings{newFakeSettings()},
		state: &beatState{}, random: func() float64 { return 0 }}
	for _, want := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour} {
		if _, got := runHeartbeat(context.Background(), newCommunityHolder(), "k", cfg); got != want {
			t.Errorf("wait = %v, want %v", got, want)
		}
	}
}
