// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/voidmind-io/voidllm/internal/recovery"
)

const (
	// licenseSetting is the settings key holding the license key in force.
	licenseSetting = "license_jwt"

	// DefaultSyncInterval is how often a running instance reads the stored
	// license key.
	DefaultSyncInterval = time.Minute

	// syncReadTimeout bounds the database reads of one sync.
	syncReadTimeout = 5 * time.Second
)

// SyncConfig configures Sync and StartSync.
type SyncConfig struct {
	// DB holds the stored license key and the ended trials. Every instance of
	// one installation shares it.
	DB SettingsReadWriter
	// InstanceID is the installation's ID, for trial instance binding. When
	// empty it is read from DB.
	InstanceID string
	// ConfiguredKey is the license key of the configuration. When it is a valid
	// paid key, Sync writes it over a stored trial that has ended.
	ConfiguredKey string
	// Now returns the current time, by which the end of a stored trial is
	// judged. Defaults to time.Now.
	Now func() time.Time
	// Log receives content free lines. Defaults to slog.Default.
	Log *slog.Logger
	// State is updated when a sync ends a trial. May be nil.
	State *ExpiryState
	// OnAdopt, when set, runs after the stored key was put in force, for
	// example to re-gate the model registry.
	OnAdopt func(ctx context.Context)
	// OnDowngrade, when set, runs after a sync swapped an ended trial to
	// community.
	OnDowngrade func(ctx context.Context)
	// Interval is the poll period of StartSync. Defaults to
	// DefaultSyncInterval.
	Interval time.Duration
	// Trigger, when set, makes StartSync sync at once, for example when
	// another instance reported a change.
	Trigger <-chan struct{}
}

// Sync brings holder up to date with the license stored in the database, so
// that a key activated or renewed on one instance reaches the others.
//
// The stored key is put in force when it is valid for this installation, is not
// a trial that ended, and belongs to another license than the active key or is
// a newer issue of the same one (later "iat"). An active trial that was recorded
// as ended reverts to community. A failed read, an empty value and an invalid
// key leave the current license as it is. The development license is never
// replaced. Before that, a stored trial that ended gives way to
// cfg.ConfiguredKey (see ReplaceEndedTrial). Sync reports whether the license
// changed.
func Sync(ctx context.Context, holder *Holder, cfg SyncConfig) bool {
	if cfg.DB == nil || holder.Load().Edition() == EditionDev {
		return false
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	holder.retryEnded(ctx, cfg.DB, cfg.InstanceID, false, log)
	readCtx, cancel := context.WithTimeout(ctx, syncReadTimeout)
	defer cancel()

	instanceID := cfg.InstanceID
	if instanceID == "" {
		id, err := GetOrCreateInstanceID(readCtx, cfg.DB)
		if err != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "license sync: instance ID unavailable",
				slog.String("error", err.Error()))
		}
		instanceID = id
	}
	now := time.Now
	if cfg.Now != nil {
		now = cfg.Now
	}
	if err := ReplaceEndedTrial(readCtx, cfg.DB, cfg.ConfiguredKey, instanceID, holder.Load(), now()); err != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "license sync: failed to replace the ended trial, trying again later",
			slog.String("error", err.Error()))
	}

	var adopted License
	var ended *enterpriseLicense
	changed := holder.Reconcile(func(active string) (License, string, bool) {
		stored, err := cfg.DB.GetSetting(readCtx, licenseSetting)
		if err != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "license sync: failed to read the stored license, keeping the current one",
				slog.String("error", err.Error()))
			return nil, "", false
		}
		lic, err := supersedes(readCtx, cfg.DB, instanceID, false, active, stored)
		if err != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "license sync: trial check failed, keeping the current license",
				slog.String("error", err.Error()))
			return nil, "", false
		}
		if lic != nil {
			adopted = lic
			return lic, stored, true
		}
		ent, ok := holder.Load().(*enterpriseLicense)
		if !ok {
			return nil, "", false
		}
		switch err := CheckTrialNotEnded(readCtx, cfg.DB, ent); {
		case errors.Is(err, ErrTrialEnded):
			ended = ent
			return communityLicense{}, active, true
		case err != nil:
			log.LogAttrs(ctx, slog.LevelWarn, "license sync: trial check failed, keeping the current license",
				slog.String("error", err.Error()))
		}
		return nil, "", false
	})

	switch {
	case !changed:
		return false
	case ended != nil:
		cfg.State.record(ended)
		log.LogAttrs(ctx, slog.LevelWarn, "trial license ended, reverting to community edition")
		if cfg.OnDowngrade != nil {
			cfg.OnDowngrade(ctx)
		}
	default:
		log.LogAttrs(ctx, slog.LevelInfo, "license taken over from the database",
			slog.String("plan", adopted.Plan()),
			slog.Time("expires_at", adopted.ExpiresAt()),
		)
		if cfg.OnAdopt != nil {
			cfg.OnAdopt(ctx)
		}
	}
	return true
}

// storedSuccessor reads the stored key and returns its License and the key when
// it has to replace the active one (see supersedes), and a nil License when it
// does not. An empty instanceID is read from db.
func storedSuccessor(ctx context.Context, db SettingsReadWriter, instanceID string, ignoreBinding bool, active string) (License, string, error) {
	if instanceID == "" && !ignoreBinding {
		id, err := GetOrCreateInstanceID(ctx, db)
		if err != nil {
			return nil, "", err
		}
		instanceID = id
	}
	stored, err := db.GetSetting(ctx, licenseSetting)
	if err != nil {
		return nil, "", fmt.Errorf("read stored license: %w", err)
	}
	lic, err := supersedes(ctx, db, instanceID, ignoreBinding, active, stored)
	if err != nil {
		return nil, "", err
	}
	return lic, stored, nil
}

// supersedes returns the License of the stored key when it has to replace the
// active key, and nil when it does not. An error means the ended trials could
// not be read, so nothing is known.
func supersedes(ctx context.Context, db SettingsReadWriter, instanceID string, ignoreBinding bool, active, stored string) (License, error) {
	if stored == "" || stored == active {
		return nil, nil
	}
	var lic License
	var err error
	if ignoreBinding {
		lic, err = ValidateKey(stored)
	} else {
		lic, err = ValidateKeyForInstance(stored, instanceID)
	}
	if err != nil {
		return nil, nil // an unusable stored key never replaces anything
	}
	next, err := InspectKey(stored)
	if err != nil {
		return nil, nil
	}
	// An active value that is no license key has nothing to lose.
	if cur, err := InspectKey(active); err == nil && cur.ID == next.ID && !next.IssuedAt.After(cur.IssuedAt) {
		return nil, nil
	}
	if err := CheckTrialNotEnded(ctx, db, lic); err != nil {
		if errors.Is(err, ErrTrialEnded) {
			return nil, nil
		}
		return nil, err
	}
	return lic, nil
}

// ReplaceStoredTrial applies the one case in which the configured key wins over
// the stored one at the start while both are valid for this installation:
// stored is a trial, configured is a paid key and was issued after the trial. It
// then writes configured over the trial, so the instances that share the
// database take it over like an activation, and returns it. In every other case
// it returns stored.
//
// The write happens only while the trial is still stored. When another value is
// found, it is read and judged once more. An error means that configured wins
// but could not be stored.
func ReplaceStoredTrial(ctx context.Context, db SettingsReadWriter, stored, configured, instanceID string) (string, error) {
	return replaceTrial(ctx, db, stored, configured, func(stored string) (bool, error) {
		return paidAfterTrial(ctx, db, stored, configured, instanceID), nil
	})
}

// ReplaceEndedTrial writes configured over a stored trial that has ended, when
// configured is a valid paid key for this installation. Sync then puts it in
// force on every instance. A trial has ended when its end is not after now or
// its token ID is recorded as ended. In the first case it is recorded before it
// is replaced, and stays when that fails. Nothing else is ever replaced.
//
// active is the License in force, or nil: a stored trial that ran out while a
// later issue of it is still in force is left alone. Without a configured paid
// key the database is not read.
func ReplaceEndedTrial(ctx context.Context, db SettingsReadWriter, configured, instanceID string, active License, now time.Time) error {
	if !usablePaidKey(configured, instanceID, now) {
		return nil
	}
	stored, err := db.GetSetting(ctx, licenseSetting)
	if err != nil {
		return fmt.Errorf("read stored license: %w", err)
	}
	_, err = replaceTrial(ctx, db, stored, configured, func(stored string) (bool, error) {
		return endedTrial(ctx, db, stored, instanceID, active, now)
	})
	return err
}

// replaceTrial writes configured over the stored value while applies says so,
// and returns the value that is stored then. A write that finds another value
// reads it and asks applies once more.
func replaceTrial(ctx context.Context, db SettingsReadWriter, stored, configured string, applies func(stored string) (bool, error)) (string, error) {
	for attempt := 0; ; attempt++ {
		ok, err := applies(stored)
		if err != nil {
			return "", err
		}
		if !ok {
			return stored, nil
		}
		if attempt == 2 {
			return "", errors.New("replace stored trial: the stored key kept changing")
		}
		swapped, err := db.CompareAndSwapSetting(ctx, licenseSetting, stored, configured)
		if err != nil {
			return "", fmt.Errorf("replace stored trial: %w", err)
		}
		if swapped {
			return configured, nil
		}
		if stored, err = db.GetSetting(ctx, licenseSetting); err != nil {
			return "", fmt.Errorf("read stored license: %w", err)
		}
	}
}

// usablePaidKey reports whether key is a paid key that is valid for this
// installation and does not end before now.
func usablePaidKey(key, instanceID string, now time.Time) bool {
	lic, err := ValidateKeyForInstance(key, instanceID)
	return err == nil && !IsTrial(lic) && now.Before(lic.ExpiresAt())
}

// paidAfterTrial reports whether configured is a valid paid key that was issued
// after the valid trial key stored. A trial whose end cannot be looked up counts
// as valid, as at the start.
func paidAfterTrial(ctx context.Context, db SettingsReadWriter, stored, configured, instanceID string) bool {
	trial, err := ValidateKeyForInstance(stored, instanceID)
	if err != nil || !IsTrial(trial) || errors.Is(CheckTrialNotEnded(ctx, db, trial), ErrTrialEnded) {
		return false
	}
	if !usablePaidKey(configured, instanceID, time.Now()) {
		return false
	}
	before, err := InspectKey(stored)
	if err != nil || before.IssuedAt.IsZero() {
		return false
	}
	after, err := InspectKey(configured)
	return err == nil && after.IssuedAt.After(before.IssuedAt)
}

// endedTrial reports whether stored is a trial key that has ended, and records
// one whose end has passed (see ReplaceEndedTrial). A trial bound to another
// instance is not recorded, as in RecordLapsedTrial.
func endedTrial(ctx context.Context, db SettingsReadWriter, stored, instanceID string, active License, now time.Time) (bool, error) {
	claims := &LicenseClaims{}
	if _, err := jwt.ParseWithClaims(stored, claims, verificationKey, jwt.WithoutClaimsValidation()); err != nil {
		return false, nil //nolint:nilerr // not a license key, so no trial either
	}
	if claims.Issuer != issuer || !claims.Trial || claims.ExpiresAt == nil {
		return false, nil
	}
	// Without the instance ID nothing tells whose a bound trial is.
	if claims.InstanceID != "" && instanceID == "" {
		return false, nil
	}
	trial := &enterpriseLicense{id: claims.ID, trial: true, expiresAt: claims.ExpiresAt.Time}
	if now.Before(trial.expiresAt) {
		err := CheckTrialNotEnded(ctx, db, trial)
		if errors.Is(err, ErrTrialEnded) {
			return true, nil
		}
		return false, err
	}
	if claims.ID != "" && claims.ID == LicenseID(active) && now.Before(active.ExpiresAt()) {
		return false, nil
	}
	if claims.InstanceID == "" || claims.InstanceID == instanceID {
		if err := RecordEndedTrial(ctx, db, trial); err != nil {
			return false, err
		}
	}
	return true, nil
}

// StartSync runs Sync every cfg.Interval and whenever cfg.Trigger fires. The
// returned function stops the goroutine and blocks until it exits.
func StartSync(holder *Holder, cfg SyncConfig) func() {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultSyncInterval
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(cfg.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
			case <-cfg.Trigger:
			case <-ctx.Done():
				return
			}
			// A failed round leaves the next one to try again.
			recovery.Run(cfg.Log, "license.sync", func() { Sync(ctx, holder, cfg) })
		}
	}()
	return func() {
		cancel()
		wg.Wait()
	}
}
