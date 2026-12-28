// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// swapRace lets another instance write the license right before the first swap.
type swapRace struct {
	*hookSettings
	other string
}

func (s *swapRace) CompareAndSwapSetting(ctx context.Context, k, old, v string) (bool, error) {
	if s.other != "" && k == licenseSetting {
		if err := s.fakeSettings.SetSetting(ctx, k, s.other); err != nil {
			return false, err
		}
		s.other = ""
	}
	return s.hookSettings.CompareAndSwapSetting(ctx, k, old, v)
}

func issued(ago time.Duration) func(*LicenseClaims) {
	return func(c *LicenseClaims) { c.IssuedAt = jwt.NewNumericDate(time.Now().Add(-ago)) }
}

func TestReplaceStoredTrial(t *testing.T) {
	sign := keySigner(t)
	trial := sign("trial", 24*time.Hour, asTrial, issued(2*time.Hour))
	olderTrial := sign("older-trial", 24*time.Hour, asTrial, issued(3*time.Hour))
	newerTrial := sign("newer-trial", 24*time.Hour, asTrial, issued(0))
	paid := sign("paid", 48*time.Hour, issued(time.Hour))
	paidBefore := sign("before", 48*time.Hour, issued(4*time.Hour))
	paidSameTime := sign("same-time", 48*time.Hour, func(c *LicenseClaims) {
		info, err := InspectKey(trial)
		if err != nil {
			t.Fatal(err)
		}
		c.IssuedAt = jwt.NewNumericDate(info.IssuedAt)
	})
	otherPaid := sign("other", 48*time.Hour, issued(5*time.Hour))
	ranOutTrial := sign("ran-out", -time.Minute, asTrial, issued(2*time.Hour))
	boundTrial := sign("bound", 24*time.Hour, asTrial, issued(2*time.Hour),
		func(c *LicenseClaims) { c.InstanceID = "elsewhere" })
	undatedTrial := sign("undated", 24*time.Hour, asTrial, func(c *LicenseClaims) { c.IssuedAt = nil })
	ranOutPaid := sign("ran-out-paid", -time.Minute, issued(time.Hour))

	tests := []struct {
		name               string
		stored, configured string
		ended              string
		other              string // written by another instance before the swap
		readErr, writeErr  bool
		want               string // key returned
		wantStored         string
		wantErr            bool
	}{
		{name: "paid issued after the trial", stored: trial, configured: paid, want: paid, wantStored: paid},
		{name: "paid issued before the trial", stored: trial, configured: paidBefore, want: trial, wantStored: trial},
		{name: "issued at the same time", stored: trial, configured: paidSameTime, want: trial, wantStored: trial},
		{name: "stored is paid", stored: otherPaid, configured: paid, want: otherPaid, wantStored: otherPaid},
		{name: "configured is a trial", stored: trial, configured: newerTrial, want: trial, wantStored: trial},
		{name: "nothing configured", stored: trial, want: trial, wantStored: trial},
		{name: "nothing stored", configured: paid},
		{name: "configured ran out", stored: trial, configured: ranOutPaid, want: trial, wantStored: trial},
		{name: "stored trial ran out", stored: ranOutTrial, configured: paid, want: ranOutTrial, wantStored: ranOutTrial},
		{name: "stored trial ended", stored: trial, configured: paid, ended: `["trial"]`, want: trial, wantStored: trial},
		{name: "stored trial of another instance", stored: boundTrial, configured: paid, want: boundTrial, wantStored: boundTrial},
		{name: "trial without issue date", stored: undatedTrial, configured: paid, want: undatedTrial, wantStored: undatedTrial},
		{name: "another instance stored the same key", stored: trial, configured: paid, other: paid, want: paid, wantStored: paid},
		{name: "a newer trial was activated meanwhile", stored: trial, configured: paid, other: newerTrial,
			want: newerTrial, wantStored: newerTrial},
		{name: "another older trial was stored meanwhile", stored: trial, configured: paid, other: olderTrial,
			want: paid, wantStored: paid},
		{name: "the write fails", stored: trial, configured: paid, writeErr: true, wantStored: trial, wantErr: true},
		{name: "the second read fails", stored: trial, configured: paid, other: olderTrial, readErr: true,
			wantStored: olderTrial, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &swapRace{hookSettings: &hookSettings{fakeSettings: newFakeSettings()}, other: tt.other}
			db.m[licenseSetting] = tt.stored
			db.m[endedTrialsSetting] = tt.ended
			if tt.readErr {
				db.readErr = licenseSetting
			}
			if tt.writeErr {
				db.writeErr = licenseSetting
			}
			got, err := ReplaceStoredTrial(context.Background(), db, tt.stored, tt.configured, "i")
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("returned the wanted key = %v, error = %v", got == tt.want, err)
			}
			if db.m[licenseSetting] != tt.wantStored {
				t.Error("wrong key stored")
			}
			if db.m[endedTrialsSetting] != tt.ended {
				t.Errorf("ended trials = %s", db.m[endedTrialsSetting])
			}
		})
	}
}

// An instance that runs on the replaced trial takes the paid key over, also
// when the trial was recorded as ended there.
func TestReplaceStoredTrial_OtherInstanceFollows(t *testing.T) {
	sign := keySigner(t)
	trial := sign("trial", 24*time.Hour, asTrial, issued(2*time.Hour))
	paid := sign("paid", 48*time.Hour, issued(time.Hour))

	for _, ended := range []bool{false, true} {
		db := newFakeSettings()
		db.m[licenseSetting] = trial
		holder := oldHolder(t, trial)
		if _, err := ReplaceStoredTrial(context.Background(), db, trial, paid, "i"); err != nil {
			t.Fatal(err)
		}
		if ended && !endTrial(context.Background(), holder, trial, "revoked", discardLogger(), db) {
			t.Fatal(errors.New("the trial did not end"))
		}
		Sync(context.Background(), holder, SyncConfig{DB: db, InstanceID: "i", Log: discardLogger()})
		if holder.Key() != paid || holder.Load().Edition() != EditionEnterprise {
			t.Errorf("ended = %v: the paid key is not in force", ended)
		}
	}
}
