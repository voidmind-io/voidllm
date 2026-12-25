// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	// endedTrialsSetting is the settings key holding the JSON list of token IDs
	// of trial licenses that have ended.
	endedTrialsSetting = "ended_trial_ids"

	// maxEndedTrials bounds the stored list; the oldest entries are dropped.
	maxEndedTrials = 100

	// endedWriteAttempts bounds how often RecordEndedTrial starts over when
	// another instance wrote the list meanwhile.
	endedWriteAttempts = 5
)

// ErrTrialEnded is wrapped by ErrInvalidKey errors returned for a trial license
// that already ended on this installation.
var ErrTrialEnded = errors.New("this trial has ended")

// endedMu serializes read-modify-write cycles on the ended-trials setting
// within this process. Other instances are kept apart by a conditional write.
var endedMu sync.Mutex

// LicenseID returns the unique token ID of lic, or an empty string for
// licenses without one.
func LicenseID(lic License) string {
	i, ok := lic.(interface{ ID() string })
	if !ok {
		return ""
	}
	return i.ID()
}

// loadEndedTrials returns the recorded token IDs and the stored value they
// were read from.
func loadEndedTrials(ctx context.Context, db SettingsReadWriter) ([]string, string, error) {
	raw, err := db.GetSetting(ctx, endedTrialsSetting)
	if err != nil {
		return nil, "", fmt.Errorf("read ended trials: %w", err)
	}
	if raw == "" {
		return nil, "", nil
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, "", fmt.Errorf("parse ended trials: %w", err)
	}
	return ids, raw, nil
}

// RecordEndedTrial remembers that the trial license lic ended, so the same key
// is not accepted again after a restart or re-activation. Licenses that are not
// trials, or have no token ID, are ignored.
func RecordEndedTrial(ctx context.Context, db SettingsReadWriter, lic License) error {
	id := LicenseID(lic)
	if db == nil || id == "" || !IsTrial(lic) {
		return nil
	}
	endedMu.Lock()
	defer endedMu.Unlock()

	for range endedWriteAttempts {
		ids, old, err := loadEndedTrials(ctx, db)
		if err != nil {
			return err
		}
		if slices.Contains(ids, id) {
			return nil
		}
		ids = append(ids, id)
		if len(ids) > maxEndedTrials {
			ids = ids[len(ids)-maxEndedTrials:]
		}
		raw, err := json.Marshal(ids)
		if err != nil {
			return fmt.Errorf("encode ended trials: %w", err)
		}
		stored, err := db.CompareAndSwapSetting(ctx, endedTrialsSetting, old, string(raw))
		if err != nil {
			return fmt.Errorf("store ended trials: %w", err)
		}
		if stored {
			return nil
		}
	}
	return errors.New("store ended trials: the list kept changing")
}

// HasEndedTrial reports whether a trial license is recorded as ended on this
// installation.
func HasEndedTrial(ctx context.Context, db SettingsReadWriter) (bool, error) {
	ids, _, err := loadEndedTrials(ctx, db)
	if err != nil {
		return false, err
	}
	return len(ids) > 0, nil
}

// RecordLapsedTrial records the trial of key as ended when the key has run out,
// which covers a trial that ended while no instance was running. It does nothing
// for a key that is not signed by the license server, is no trial, has not
// expired or is bound to another instance, and for a trial the current license
// is an issue of. A failed write is returned and tried again later.
func (h *Holder) RecordLapsedTrial(ctx context.Context, db SettingsReadWriter, key, instanceID string) error {
	claims := &LicenseClaims{}
	if _, err := jwt.ParseWithClaims(key, claims, verificationKey, jwt.WithoutClaimsValidation()); err != nil {
		return nil //nolint:nilerr // not a license key, so there is no trial to record
	}
	switch {
	case claims.Issuer != issuer || !claims.Trial || claims.ID == "" || claims.ExpiresAt == nil:
	case time.Now().Before(claims.ExpiresAt.Time):
	case claims.InstanceID != "" && claims.InstanceID != instanceID:
	case claims.ID == LicenseID(h.Load()):
	default:
		return h.recordEnd(ctx, db, &enterpriseLicense{id: claims.ID, trial: true, expiresAt: claims.ExpiresAt.Time})
	}
	return nil
}

// CheckTrialNotEnded returns an error wrapping ErrInvalidKey and ErrTrialEnded
// when lic is a trial whose token ID was recorded as ended. Paid licenses and
// trials without a recorded end pass.
func CheckTrialNotEnded(ctx context.Context, db SettingsReadWriter, lic License) error {
	id := LicenseID(lic)
	if db == nil || id == "" || !IsTrial(lic) {
		return nil
	}
	ids, _, err := loadEndedTrials(ctx, db)
	if err != nil {
		return err
	}
	if slices.Contains(ids, id) {
		return fmt.Errorf("%w: %w", ErrInvalidKey, ErrTrialEnded)
	}
	return nil
}

// LoadForStartup verifies key like VerifyForInstance and additionally falls
// back to community when the key is a trial that already ended on this
// installation. A failure to read the ended-trials list is returned so the
// caller can log it; the license is then accepted, because a storage hiccup
// must not lock out a legitimate key.
func LoadForStartup(ctx context.Context, db SettingsReadWriter, key string, enterpriseDev bool, instanceID string) (License, error) {
	lic := VerifyForInstance(key, enterpriseDev, instanceID)
	err := CheckTrialNotEnded(ctx, db, lic)
	if err == nil {
		return lic, nil
	}
	if errors.Is(err, ErrTrialEnded) {
		return communityLicense{}, err
	}
	return lic, err
}
