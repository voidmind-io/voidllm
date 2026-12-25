package license

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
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
// replaced. Sync reports whether the license changed.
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
// the stored one at the start: both are valid for this installation, stored is a
// trial, configured is a paid key and was issued after the trial. It then writes
// configured over the trial, so the instances that share the database take it
// over like an activation, and returns it. In every other case it returns
// stored.
//
// The write happens only while the trial is still stored. When another value is
// found, it is read and judged once more. An error means that configured wins
// but could not be stored.
func ReplaceStoredTrial(ctx context.Context, db SettingsReadWriter, stored, configured, instanceID string) (string, error) {
	for range 2 {
		if !paidAfterTrial(ctx, db, stored, configured, instanceID) {
			return stored, nil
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
	if !paidAfterTrial(ctx, db, stored, configured, instanceID) {
		return stored, nil
	}
	return "", errors.New("replace stored trial: the stored key kept changing")
}

// paidAfterTrial reports whether configured is a valid paid key that was issued
// after the valid trial key stored. A trial whose end cannot be looked up counts
// as valid, as at the start.
func paidAfterTrial(ctx context.Context, db SettingsReadWriter, stored, configured, instanceID string) bool {
	trial, err := ValidateKeyForInstance(stored, instanceID)
	if err != nil || !IsTrial(trial) || errors.Is(CheckTrialNotEnded(ctx, db, trial), ErrTrialEnded) {
		return false
	}
	paid, err := ValidateKeyForInstance(configured, instanceID)
	if err != nil || IsTrial(paid) {
		return false
	}
	before, err := InspectKey(stored)
	if err != nil || before.IssuedAt.IsZero() {
		return false
	}
	after, err := InspectKey(configured)
	return err == nil && after.IssuedAt.After(before.IssuedAt)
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
			Sync(ctx, holder, cfg)
		}
	}()
	return func() {
		cancel()
		wg.Wait()
	}
}
