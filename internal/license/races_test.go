// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// hookSettings runs hooks around a fakeSettings to force an interleaving.
type hookSettings struct {
	*fakeSettings
	// afterGet runs after a value was read and before it is returned.
	afterGet func(key string)
	// readErr and writeErr, when set for a key, fail its reads or writes.
	readErr, writeErr string
}

func (h *hookSettings) GetSetting(ctx context.Context, k string) (string, error) {
	if k == h.readErr {
		return "", errors.New("database is down")
	}
	v, err := h.fakeSettings.GetSetting(ctx, k)
	if h.afterGet != nil {
		h.afterGet(k)
	}
	return v, err
}

func (h *hookSettings) SetSetting(ctx context.Context, k, v string) error {
	if k == h.writeErr {
		return errors.New("database is down")
	}
	return h.fakeSettings.SetSetting(ctx, k, v)
}

func (h *hookSettings) CompareAndSwapSetting(ctx context.Context, k, old, v string) (bool, error) {
	if k == h.writeErr {
		return false, errors.New("database is down")
	}
	return h.fakeSettings.CompareAndSwapSetting(ctx, k, old, v)
}

// signedTrials returns an old trial key and a later renewal of it, both valid.
func signedTrials(t *testing.T) (old, renewed string) {
	t.Helper()
	pub, priv := newTestKeypair(t)
	withTestPublicKey(t, pub)
	now := time.Now().UTC()
	sign := func(issued, expires time.Duration) string {
		return signTestJWT(t, priv, LicenseClaims{
			RegisteredClaims: jwt.RegisteredClaims{ID: "trial", Issuer: "voidllm.ai",
				IssuedAt: jwt.NewNumericDate(now.Add(issued)), ExpiresAt: jwt.NewNumericDate(now.Add(expires))},
			Trial: true, CustomerID: "cust",
		})
	}
	return sign(-time.Hour, time.Hour), sign(0, 48*time.Hour)
}

func endedIDs(t *testing.T, db *fakeSettings) string {
	t.Helper()
	v, err := db.GetSetting(context.Background(), endedTrialsSetting)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// expire runs an expiry check two hours from now, when the old key has run out.
func expire(holder *Holder, db SettingsReadWriter) bool {
	return CheckExpiry(context.Background(), holder, ExpiryWatcherConfig{
		DB: db, Log: discardLogger(), InstanceID: "i",
		Now: func() time.Time { return time.Now().Add(2 * time.Hour) },
	})
}

func oldHolder(t *testing.T, key string) *Holder {
	t.Helper()
	holder := NewHolder(mustValidate(t, key))
	holder.seedKey(key)
	return holder
}

// An instance that missed a renewal must not record the trial as ended.
func TestCheckExpiry_TakesStoredRenewal(t *testing.T) {
	old, renewed := signedTrials(t)
	db := newFakeSettings()
	db.m[licenseSetting] = renewed
	holder := oldHolder(t, old)

	expire(holder, db)
	if holder.Key() != renewed || holder.Load().Edition() != EditionEnterprise {
		t.Error("the stored renewal is not in force")
	}
	if got := endedIDs(t, db); got != "" {
		t.Errorf("ended trials = %s, want none", got)
	}
}

func TestCheckExpiry_UnreadableStoredKey(t *testing.T) {
	old, renewed := signedTrials(t)
	for _, tt := range []struct {
		name, stored, wantEnded string
	}{
		{"a renewal is found later", renewed, ""},
		{"no newer key", old, `["trial"]`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := &hookSettings{fakeSettings: newFakeSettings(), readErr: licenseSetting}
			db.m[licenseSetting] = tt.stored
			holder := oldHolder(t, old)

			expire(holder, db)
			if holder.Load().Edition() != EditionCommunity || endedIDs(t, db.fakeSettings) != "" {
				t.Fatal("want community without a recorded end")
			}
			db.readErr = ""
			Sync(context.Background(), holder, SyncConfig{DB: db, InstanceID: "i", Log: discardLogger()})
			Sync(context.Background(), holder, SyncConfig{DB: db, InstanceID: "i", Log: discardLogger()})
			if got := endedIDs(t, db.fakeSettings); got != tt.wantEnded {
				t.Errorf("ended trials = %q, want %q", got, tt.wantEnded)
			}
			if wantKey := tt.stored; holder.Key() != wantKey {
				t.Error("wrong key in force")
			}
		})
	}
}

// Another instance records its trial between the read and the write.
func TestRecordEndedTrial_ConcurrentInstance(t *testing.T) {
	db := &hookSettings{fakeSettings: newFakeSettings()}
	var once atomic.Bool
	db.afterGet = func(k string) {
		if k == endedTrialsSetting && once.CompareAndSwap(false, true) {
			db.mu.Lock()
			defer db.mu.Unlock()
			db.m[endedTrialsSetting] = `["theirs"]`
		}
	}
	lic := testEnterprise("c", true, time.Hour)
	lic.id = "ours"
	if err := RecordEndedTrial(context.Background(), db, lic); err != nil {
		t.Fatal(err)
	}
	if got := endedIDs(t, db.fakeSettings); got != `["theirs","ours"]` {
		t.Errorf("ended trials = %s, want both", got)
	}
}

// A trial the server ended is recorded later when the database refuses it now.
func TestEndTrial_RecordedLater(t *testing.T) {
	db := &hookSettings{fakeSettings: newFakeSettings(), writeErr: endedTrialsSetting}
	lic := testEnterprise("c", true, time.Hour)
	lic.id = "jti"
	holder := NewHolder(lic)
	holder.seedKey("k")
	if !endTrial(context.Background(), holder, "k", "revoked", discardLogger(), db) {
		t.Fatal("the trial did not end")
	}
	if !holder.TrialEndPending(lic) {
		t.Error("the unrecorded end is not known")
	}
	db.writeErr = ""
	Sync(context.Background(), holder, SyncConfig{DB: db, InstanceID: "i", Log: discardLogger()})
	if got := endedIDs(t, db.fakeSettings); got != `["jti"]` || holder.TrialEndPending(lic) {
		t.Errorf("ended trials = %q after the database is back", got)
	}
}

// A key activated while a request runs is checked soon, not after a day.
func TestHeartbeatLateAnswerKeepsNewKeyDue(t *testing.T) {
	for _, local := range []bool{true, false} {
		db := newFakeSettings()
		db.m[licenseSetting] = "old"
		holder := newCommunityHolder()
		holder.seedKey("old")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			persist := func() error { return db.SetSetting(context.Background(), licenseSetting, "new") }
			var err error
			if local {
				err = holder.Activate(communityLicense{}, "new", persist)
			} else {
				err = persist() // another instance
			}
			if err != nil {
				t.Error(err)
			}
			if err := json.NewEncoder(w).Encode(verifyResponse{Status: "active"}); err != nil {
				t.Error(err)
			}
		}))
		_, wait := runHeartbeat(context.Background(), holder, "old", HeartbeatConfig{
			ServerURL: srv.URL, Log: discardLogger(), DB: db, random: func() float64 { return 0 },
		})
		srv.Close()
		if db.m[lastSentSetting] != "" || wait != time.Minute {
			t.Errorf("local=%t: marker %q, wait %v; want none and a prompt attempt", local, db.m[lastSentSetting], wait)
		}
	}
}

// A late failure does not move the slot another instance claimed meanwhile.
func TestHeartbeatFailureKeepsForeignSlot(t *testing.T) {
	t.Parallel()
	db := newFakeSettings()
	foreign := formatRetrySlot(time.Now().Add(15*time.Minute), 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := db.SetSetting(context.Background(), retrySetting, foreign); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	runHeartbeat(context.Background(), newCommunityHolder(), "k", HeartbeatConfig{
		ServerURL: srv.URL, Log: discardLogger(), DB: db,
	})
	if got := db.m[retrySetting]; got != foreign {
		t.Errorf("slot = %q, want the foreign claim %q", got, foreign)
	}
}
