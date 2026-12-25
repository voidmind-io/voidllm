// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"context"
	"testing"
	"time"
)

func TestReplaceEndedTrial(t *testing.T) {
	sign := keySigner(t)
	trial := sign("trial", time.Hour, asTrial)
	ranOutTrial := sign("trial", -time.Minute, asTrial)
	boundTrial := sign("trial", time.Hour, asTrial, func(c *LicenseClaims) { c.InstanceID = "elsewhere" })
	foreignTrial := sign("trial", time.Hour, asTrial, func(c *LicenseClaims) { c.Issuer = "someone" })
	paid := sign("paid", 48*time.Hour)
	otherPaid := sign("other", 72*time.Hour)
	shortPaid := sign("short", time.Hour)
	longPaid := sign("long", 2*365*24*time.Hour)

	const recorded = `["trial"]`
	tests := []struct {
		name               string
		stored, configured string
		later              time.Duration // the clock, from the real time
		ended              string        // recorded before
		active             License
		other              string // written by another instance before the swap
		readErr, writeErr  string // setting that fails
		wantStored         string
		wantEnded          string
		wantErr            bool
		noInstanceID       bool
	}{
		{name: "end passed", stored: trial, configured: paid, later: 2 * time.Hour, wantStored: paid, wantEnded: recorded},
		{name: "ran out", stored: ranOutTrial, configured: paid, wantStored: paid, wantEnded: recorded},
		{name: "recorded while running", stored: trial, configured: paid, ended: recorded,
			wantStored: paid, wantEnded: recorded},
		{name: "running", stored: trial, configured: paid, wantStored: trial},
		{name: "a paid license that ran out", stored: shortPaid, configured: paid, later: 2 * time.Hour, wantStored: shortPaid},
		{name: "a paid license with the clock a year ahead", stored: otherPaid, configured: longPaid,
			later: 365 * 24 * time.Hour, wantStored: otherPaid},
		{name: "configured is a trial", stored: ranOutTrial, configured: trial, wantStored: ranOutTrial},
		{name: "configured ran out", stored: ranOutTrial, configured: shortPaid, later: 2 * time.Hour, wantStored: ranOutTrial},
		{name: "nothing configured", stored: ranOutTrial, wantStored: ranOutTrial},
		{name: "not signed by the license server", stored: foreignTrial, configured: paid,
			later: 2 * time.Hour, wantStored: foreignTrial},
		{name: "trial of another instance", stored: boundTrial, configured: paid, later: 2 * time.Hour, wantStored: paid},
		{name: "bound trial and unknown instance", stored: boundTrial, configured: paid, later: 2 * time.Hour,
			noInstanceID: true, wantStored: boundTrial},
		{name: "a later issue is in force", stored: trial, configured: paid, later: 2 * time.Hour,
			active: &enterpriseLicense{id: "trial", trial: true, expiresAt: time.Now().Add(72 * time.Hour)}, wantStored: trial},
		{name: "the same issue is in force", stored: trial, configured: paid, later: 2 * time.Hour,
			active: mustValidate(t, trial), wantStored: paid, wantEnded: recorded},
		{name: "another instance replaced it first", stored: ranOutTrial, configured: paid, other: otherPaid,
			wantStored: otherPaid, wantEnded: recorded},
		{name: "recording fails", stored: ranOutTrial, configured: paid, writeErr: endedTrialsSetting,
			wantStored: ranOutTrial, wantErr: true},
		{name: "the ended trials cannot be read", stored: trial, configured: paid, readErr: endedTrialsSetting,
			wantStored: trial, wantErr: true},
		{name: "the stored key cannot be read", stored: ranOutTrial, configured: paid, readErr: licenseSetting,
			wantStored: ranOutTrial, wantErr: true},
		{name: "the write fails", stored: ranOutTrial, configured: paid, writeErr: licenseSetting,
			wantStored: ranOutTrial, wantEnded: recorded, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &swapRace{other: tt.other, hookSettings: &hookSettings{
				fakeSettings: newFakeSettings(), readErr: tt.readErr, writeErr: tt.writeErr}}
			db.m[licenseSetting] = tt.stored
			db.m[endedTrialsSetting] = tt.ended
			instanceID := "i"
			if tt.noInstanceID {
				instanceID = ""
			}
			err := ReplaceEndedTrial(context.Background(), db, tt.configured, instanceID, tt.active, time.Now().Add(tt.later))
			if (err != nil) != tt.wantErr {
				t.Errorf("error = %v", err)
			}
			if db.m[licenseSetting] != tt.wantStored {
				t.Error("wrong key stored")
			}
			if got := db.m[endedTrialsSetting]; got != tt.wantEnded {
				t.Errorf("ended trials = %q, want %q", got, tt.wantEnded)
			}
		})
	}
}

// Instances on one database end on the same license, whether an expiry check or
// a sync notices the end of the trial first, and also one without a configured
// key that was on community before the key was stored.
func TestEndedTrial_InstancesConverge(t *testing.T) {
	sign := keySigner(t)
	trial := sign("trial", time.Hour, asTrial, issued(time.Hour))
	paid := sign("paid", 48*time.Hour, issued(2*time.Hour))
	ctx := context.Background()
	later := func() time.Time { return time.Now().Add(2 * time.Hour) }

	for _, syncFirst := range []bool{false, true} {
		db := newFakeSettings()
		db.m[licenseSetting] = trial
		expiry := func(h *Holder) {
			CheckExpiry(ctx, h, ExpiryWatcherConfig{DB: db, InstanceID: "i", Log: discardLogger(), Now: later})
		}
		sync := func(h *Holder, configured string) {
			Sync(ctx, h, SyncConfig{DB: db, InstanceID: "i", Log: discardLogger(), ConfiguredKey: configured, Now: later})
		}
		first, second, unconfigured := oldHolder(t, trial), oldHolder(t, trial), oldHolder(t, trial)

		if syncFirst {
			sync(first, paid)
			if first.Key() != paid {
				t.Error("the sync that noticed the end first did not take the paid key over")
			}
			expiry(second)
			expiry(unconfigured)
		} else {
			expiry(first)
			expiry(unconfigured)
			sync(second, paid)
		}
		sync(first, paid)
		sync(second, paid)
		sync(unconfigured, "")

		for i, h := range []*Holder{first, second, unconfigured} {
			if h.Key() != paid || h.Load().Edition() != EditionEnterprise {
				t.Errorf("sync first = %v: instance %d does not use the paid key", syncFirst, i)
			}
		}
		if used, err := HasEndedTrial(ctx, db); err != nil || !used {
			t.Errorf("sync first = %v: trial used = %v, error = %v", syncFirst, used, err)
		}
	}
}

// A trial the license server ended gives way at the next sync.
func TestEndedTrial_EndedByHeartbeat(t *testing.T) {
	sign := keySigner(t)
	trial := sign("trial", 24*time.Hour, asTrial)
	paid := sign("paid", 48*time.Hour)
	db := newFakeSettings()
	db.m[licenseSetting] = trial
	holder := oldHolder(t, trial)

	srv := mockVerifyServer(t, verifyResponse{Status: "revoked"})
	cfg := SyncConfig{DB: db, InstanceID: "i", Log: discardLogger(), ConfiguredKey: paid}
	runHeartbeat(context.Background(), holder, trial, HeartbeatConfig{
		ServerURL: srv.URL, InstanceID: "i", Log: discardLogger(), DB: db,
	})
	if holder.Load().Edition() != EditionCommunity {
		t.Fatal("the trial did not end")
	}
	Sync(context.Background(), holder, cfg)
	if holder.Key() != paid || db.m[licenseSetting] != paid || holder.Load().Edition() != EditionEnterprise {
		t.Error("the paid key is not in force")
	}
}

// readCounter counts the reads of the stored license.
type readCounter struct {
	*fakeSettings
	reads int
}

func (r *readCounter) GetSetting(ctx context.Context, k string) (string, error) {
	if k == licenseSetting {
		r.reads++
	}
	return r.fakeSettings.GetSetting(ctx, k)
}

// Without a configured paid key a sync reads no more than the stored key.
func TestSync_NoExtraReadWithoutPaidKey(t *testing.T) {
	sign := keySigner(t)
	for _, configured := range []string{"", sign("trial", time.Hour, asTrial)} {
		db := &readCounter{fakeSettings: newFakeSettings()}
		Sync(context.Background(), newCommunityHolder(), SyncConfig{
			DB: db, InstanceID: "i", Log: discardLogger(), ConfiguredKey: configured,
		})
		if db.reads != 1 {
			t.Errorf("reads of the stored license = %d, want 1", db.reads)
		}
	}
}
