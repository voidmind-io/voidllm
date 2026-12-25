package license

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// keySigner returns a function that signs paid license keys which end ttl from
// now.
func keySigner(t *testing.T) func(id string, ttl time.Duration, mod ...func(*LicenseClaims)) string {
	t.Helper()
	pub, priv := newTestKeypair(t)
	withTestPublicKey(t, pub)
	now := time.Now().UTC().Truncate(time.Second)
	return func(id string, ttl time.Duration, mod ...func(*LicenseClaims)) string {
		claims := LicenseClaims{
			RegisteredClaims: jwt.RegisteredClaims{ID: id, Issuer: issuer,
				IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(ttl))},
			CustomerID: "cust",
		}
		for _, m := range mod {
			m(&claims)
		}
		return signTestJWT(t, priv, claims)
	}
}

func asTrial(c *LicenseClaims) { c.Trial = true }

func TestCheckExpiry_ConfiguredKey(t *testing.T) {
	sign := keySigner(t)
	active := sign("active", time.Hour)
	activeTrial := sign("active-trial", time.Hour, asTrial)
	paid := sign("configured", 48*time.Hour)
	renewal := sign("renewal", 72*time.Hour)
	ranOut := sign("ran-out", 90*time.Minute)
	bound := sign("bound", 48*time.Hour, asTrial, func(c *LicenseClaims) { c.InstanceID = "elsewhere" })
	ended := sign("ended", 48*time.Hour, asTrial)

	tests := []struct {
		name               string
		active, configured string
		stored             string
		noDB, unreadable   bool
		want               string // key in force afterwards, "" for community
		wantEnded          string
	}{
		{name: "takes over", active: active, configured: paid, stored: active, want: paid},
		{name: "without a database", active: active, configured: paid, noDB: true, want: paid},
		{name: "stored key unreadable", active: active, configured: paid, unreadable: true, want: paid},
		{name: "after a trial", active: activeTrial, configured: paid, stored: activeTrial,
			want: paid, wantEnded: `["ended","active-trial"]`},
		{name: "a stored renewal wins", active: active, configured: paid, stored: renewal, want: renewal},
		{name: "configured ran out", active: active, configured: ranOut, stored: active},
		{name: "configured is the expired one", active: active, configured: active, stored: active},
		{name: "trial of another instance", active: active, configured: bound, stored: active},
		{name: "ended trial", active: active, configured: ended, stored: active},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &hookSettings{fakeSettings: newFakeSettings()}
			db.m[licenseSetting] = tt.stored
			db.m[endedTrialsSetting] = `["ended"]`
			if tt.unreadable {
				db.readErr = licenseSetting
			}
			holder := oldHolder(t, tt.active)
			state := NewExpiryState(true)
			var adopted, expired atomic.Int32
			cfg := ExpiryWatcherConfig{
				DB: db, InstanceID: "i", Log: discardLogger(), State: state, ConfiguredKey: tt.configured,
				Now:       func() time.Time { return time.Now().Add(2 * time.Hour) },
				OnAdopt:   func(context.Context) { adopted.Add(1) },
				OnExpired: func(context.Context) { expired.Add(1) },
			}
			if tt.noDB {
				cfg.DB = nil
			}
			if !CheckExpiry(context.Background(), holder, cfg) {
				t.Fatal("the expired license was not replaced")
			}
			community := holder.Load().Edition() == EditionCommunity
			if community != (tt.want == "") || (tt.want != "" && holder.Key() != tt.want) {
				t.Fatalf("community = %v, configured in force = %v", community, holder.Key() == tt.configured)
			}
			wantAdopted, wantExpired := int32(1), int32(0)
			if community {
				wantAdopted, wantExpired = 0, 1
			}
			if adopted.Load() != wantAdopted || expired.Load() != wantExpired || state.Expired() != community {
				t.Errorf("adopted %d, expired %d, state %v", adopted.Load(), expired.Load(), state.Expired())
			}
			if tt.wantEnded != "" && endedIDs(t, db.fakeSettings) != tt.wantEnded {
				t.Errorf("ended trials = %s, want %s", endedIDs(t, db.fakeSettings), tt.wantEnded)
			}
		})
	}
}

// A renewal of the configured key replaces the expired key that is still
// stored.
func TestCheckExpiry_ConfiguredKeyRenewalIsStored(t *testing.T) {
	sign := keySigner(t)
	active := sign("active", -time.Hour)
	configured := sign("configured", 48*time.Hour)
	renewed := sign("configured", 720*time.Hour)

	db := newFakeSettings()
	db.m[licenseSetting] = active
	holder := NewHolder(newExpiringLicense(time.Now().Add(-time.Hour), false))
	holder.seedKey(active)
	CheckExpiry(context.Background(), holder, ExpiryWatcherConfig{
		DB: db, InstanceID: "i", Log: discardLogger(), ConfiguredKey: configured,
	})
	srv := mockVerifyServer(t, verifyResponse{Status: "active", Key: renewed})
	runHeartbeat(context.Background(), holder, holder.Key(), HeartbeatConfig{
		ServerURL: srv.URL, InstanceID: "i", Log: discardLogger(), DB: db,
		// Within the refresh threshold of the configured key.
		now: func() time.Time { return time.Now().Add(47 * time.Hour) },
	})
	if db.m[licenseSetting] != renewed || holder.Key() != renewed {
		t.Error("the renewal of the configured key was not stored")
	}
}

func TestCheckExpiry_ClockCorrected(t *testing.T) {
	sign := keySigner(t)
	paid := sign("paid", 24*time.Hour)
	other := sign("other", 72*time.Hour)
	trialKey := sign("trial", 24*time.Hour, asTrial)
	otherTrial := sign("other-trial", 72*time.Hour, asTrial)

	activate := func(key string) func(*testing.T, *Holder, *fakeSettings) {
		return func(t *testing.T, h *Holder, db *fakeSettings) {
			if err := h.Activate(mustValidate(t, key), key, func() error {
				return db.SetSetting(context.Background(), licenseSetting, key)
			}); err != nil {
				t.Fatal(err)
			}
		}
	}

	tests := []struct {
		name    string
		active  string
		between func(*testing.T, *Holder, *fakeSettings)
		// later is the clock of the second check, from the real time.
		later        time.Duration
		wantRestored bool
		wantKey      string
		community    bool
	}{
		{name: "paid license comes back", active: paid, wantRestored: true, wantKey: paid},
		{name: "end still passed", active: paid, later: 48 * time.Hour, wantKey: paid, community: true},
		{name: "ended trial stays ended", active: trialKey, wantKey: trialKey, community: true},
		{name: "activation wins", active: paid, between: activate(other), wantKey: other},
		{name: "the same key activated again", active: paid, between: activate(paid), wantKey: paid},
		{name: "a trial activated and ended wins", active: paid,
			between: func(t *testing.T, h *Holder, db *fakeSettings) {
				activate(otherTrial)(t, h, db)
				if !endTrial(context.Background(), h, otherTrial, "revoked", discardLogger(), db) {
					t.Fatal("the trial did not end")
				}
			},
			wantKey: otherTrial, community: true},
		{name: "adoption wins", active: paid,
			between: func(t *testing.T, h *Holder, db *fakeSettings) {
				if err := db.SetSetting(context.Background(), licenseSetting, other); err != nil {
					t.Fatal(err)
				}
				Sync(context.Background(), h, SyncConfig{DB: db, InstanceID: "i", Log: discardLogger()})
			},
			wantKey: other},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := newFakeSettings()
			db.m[licenseSetting] = tt.active
			holder := oldHolder(t, tt.active)
			state := NewExpiryState(true)
			var adopted atomic.Int32
			var ahead atomic.Int64
			ahead.Store(int64(48 * time.Hour))
			cfg := ExpiryWatcherConfig{
				DB: db, InstanceID: "i", Log: discardLogger(), State: state,
				Now:     func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) },
				OnAdopt: func(context.Context) { adopted.Add(1) },
			}
			if !CheckExpiry(context.Background(), holder, cfg) || holder.Load().Edition() != EditionCommunity {
				t.Fatal("the clock jump did not expire the license")
			}
			if tt.between != nil {
				tt.between(t, holder, db)
			}
			adopted.Store(0)
			ahead.Store(int64(tt.later))

			if got := CheckExpiry(context.Background(), holder, cfg); got != tt.wantRestored {
				t.Errorf("second check = %v, want %v", got, tt.wantRestored)
			}
			if community := holder.Load().Edition() == EditionCommunity; community != tt.community {
				t.Errorf("community = %v, want %v", community, tt.community)
			}
			if holder.Key() != tt.wantKey {
				t.Error("wrong key in force")
			}
			if tt.wantRestored && (adopted.Load() != 1 || state.Expired() || state.RestartRequired()) {
				t.Errorf("adopted %d, expired %v after the license came back", adopted.Load(), state.Expired())
			}
		})
	}
}

// A heartbeat time far ahead of the clock does not stop the heartbeat.
func TestRunHeartbeat_LastSent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		age   time.Duration
		calls int64
	}{
		{"recent", time.Hour, 0},
		{"a day old", 23 * time.Hour, 1},
		{"slightly ahead", -30 * time.Minute, 0},
		{"one hour ahead", -time.Hour, 0},
		{"far ahead", -2 * time.Hour, 1},
		{"a year ahead", -365 * 24 * time.Hour, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, calls := answerServer(t, activeAnswer)
			clock := newTestClock()
			db := newFakeSettings()
			db.m[lastSentSetting] = clock.Now().Add(-tt.age).Format(time.RFC3339)
			runHeartbeat(context.Background(), newCommunityHolder(), "k", HeartbeatConfig{
				ServerURL: srv.URL, Log: discardLogger(), DB: db, now: clock.Now,
			})
			if calls.Load() != tt.calls {
				t.Errorf("requests = %d, want %d", calls.Load(), tt.calls)
			}
		})
	}
}
