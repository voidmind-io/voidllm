// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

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
