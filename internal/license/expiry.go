package license

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultExpiryCheckInterval is how often the expiry watcher inspects the
// current license.
const DefaultExpiryCheckInterval = time.Hour

// ExpiryState records whether the running process observed its license
// expiring, and whether startup-gated features were active at boot.
// It is safe for concurrent use.
type ExpiryState struct {
	expired      atomic.Bool
	expiredAtNs  atomic.Int64
	wasTrial     atomic.Bool
	startupGated bool
}

// NewExpiryState returns an ExpiryState. startupGated must be true when a
// feature that is only initialized at process start (audit logs, SSO, OTel)
// was enabled by the license at startup, so that an expiry requires a restart
// to fully take effect.
func NewExpiryState(startupGated bool) *ExpiryState {
	return &ExpiryState{startupGated: startupGated}
}

// Expired reports whether the watcher has swapped an expired license out.
func (s *ExpiryState) Expired() bool {
	return s != nil && s.expired.Load()
}

// ExpiredAt returns the expiry time of the license that was swapped out, or the
// zero time when no expiry was observed.
func (s *ExpiryState) ExpiredAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	ns := s.expiredAtNs.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

// WasTrial reports whether the license that was swapped out was a trial.
func (s *ExpiryState) WasTrial() bool {
	return s != nil && s.wasTrial.Load()
}

// clear forgets an observed expiry after the license was put back in force.
func (s *ExpiryState) clear() {
	if s == nil {
		return
	}
	s.expired.Store(false)
	s.expiredAtNs.Store(0)
}

// record notes that ent ended while the process was running.
func (s *ExpiryState) record(ent *enterpriseLicense) {
	if s == nil {
		return
	}
	s.wasTrial.Store(ent.trial)
	s.expiredAtNs.Store(ent.expiresAt.UnixNano())
	s.expired.Store(true)
}

// StartupGated reports whether a feature that is only initialized at process
// start was enabled by the license then.
func (s *ExpiryState) StartupGated() bool {
	return s != nil && s.startupGated
}

// RestartRequired reports whether the license expired while startup-gated
// features are still running and a restart is needed to disable them.
func (s *ExpiryState) RestartRequired() bool {
	return s != nil && s.startupGated && s.expired.Load()
}

// ExpiryWatcherConfig configures StartExpiryWatcher.
type ExpiryWatcherConfig struct {
	// Interval is the check period. Defaults to DefaultExpiryCheckInterval.
	Interval time.Duration
	// Now returns the current time. Defaults to time.Now.
	Now func() time.Time
	// Log receives the one-time expiry message. Defaults to slog.Default.
	Log *slog.Logger
	// DB, when set, is asked for a stored key that replaces the expired one,
	// and persists the token ID of an expired trial so the key is not accepted
	// again after a restart.
	DB SettingsReadWriter
	// InstanceID is the installation's ID, for trial instance binding of a
	// stored key. When empty it is read from DB.
	InstanceID string
	// ConfiguredKey is the license key of the configuration. It takes over
	// from an expired license when no stored key does and it is valid then.
	ConfiguredKey string
	// OnAdopt, when set, runs after another license replaced the expired one,
	// or an expired license was put back in force.
	OnAdopt func(ctx context.Context)
	// State is updated when an expiry is detected. May be nil.
	State *ExpiryState
	// OnExpired is invoked once after the holder was swapped to community, for
	// example to re-gate the model registry. May be nil.
	OnExpired func(ctx context.Context)
}

// StartExpiryWatcher launches a goroutine that periodically checks whether the
// holder's license has expired and, if so, swaps in a community license. It
// runs one check immediately. The returned function stops the goroutine and
// blocks until it exits.
func StartExpiryWatcher(holder *Holder, cfg ExpiryWatcherConfig) func() {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultExpiryCheckInterval
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		CheckExpiry(ctx, holder, cfg)
		ticker := time.NewTicker(cfg.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				CheckExpiry(ctx, holder, cfg)
			case <-ctx.Done():
				return
			}
		}
	}()

	return func() {
		cancel()
		wg.Wait()
	}
}

// CheckExpiry performs a single expiry check. When the holder contains an
// enterprise license whose expiry is at or before cfg.Now, a stored key that
// supersedes the active one (see Sync) is put in force: another instance may
// have renewed the license. Without one, a valid cfg.ConfiguredKey takes over.
// Otherwise the holder is swapped to community, the state is flagged and the
// expiry is logged once. An expired trial is recorded as ended; when the stored
// key cannot be read it is recorded only after a later read shows no newer key.
//
// An expired paid license is remembered. A later check that finds its end in
// the future again, after the clock was corrected, puts it back, unless another
// license or key came into force meanwhile. An ended trial stays ended.
// CheckExpiry reports whether the license was replaced.
func CheckExpiry(ctx context.Context, holder *Holder, cfg ExpiryWatcherConfig) bool {
	now := time.Now
	if cfg.Now != nil {
		now = cfg.Now
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	holder.retryEnded(ctx, cfg.DB, cfg.InstanceID, false, log)

	if restored := holder.restoreLapsed(now()); restored != nil {
		cfg.State.clear()
		log.LogAttrs(ctx, slog.LevelInfo, "license is valid again, putting it back in force",
			slog.String("plan", restored.plan),
			slog.Time("expires_at", restored.expiresAt),
		)
		if cfg.OnAdopt != nil {
			cfg.OnAdopt(ctx)
		}
		return true
	}

	cur := holder.Load()
	ent, ok := cur.(*enterpriseLicense)
	if !ok || ent.expiresAt.IsZero() || now().Before(ent.expiresAt) {
		return false
	}

	var adopted, configured License
	var readErr, recordErr error
	// Under the key lock, so no activation or refresh comes between the look
	// at the stored key and the swap.
	swapped := holder.Reconcile(func(active string) (License, string, bool) {
		if holder.Load() != cur {
			return nil, "", false
		}
		// fallBack is what follows when no stored key takes over.
		fallBack := func(ctx context.Context) (License, string, bool) {
			if lic := holder.configuredSuccessor(ctx, cfg, now()); lic != nil {
				configured = lic
				return lic, cfg.ConfiguredKey, true
			}
			holder.rememberLapsed(ent, active)
			return communityLicense{}, active, true
		}
		if cfg.DB == nil {
			return fallBack(ctx)
		}
		readCtx, cancel := context.WithTimeout(ctx, syncReadTimeout)
		defer cancel()
		lic, stored, err := storedSuccessor(readCtx, cfg.DB, cfg.InstanceID, false, active)
		switch {
		case err != nil:
			readErr = err
			if ent.trial {
				holder.addPending(&pendingEnd{lic: ent, key: active, unconfirmed: true})
			}
		case lic != nil:
			adopted = lic
			return lic, stored, true
		default:
			recordErr = holder.recordEnd(readCtx, cfg.DB, ent)
		}
		return fallBack(readCtx)
	})

	switch {
	case !swapped:
		return false
	case adopted != nil:
		log.LogAttrs(ctx, slog.LevelInfo, "license expired, taking over the newer one from the database",
			slog.String("plan", adopted.Plan()),
			slog.Time("expires_at", adopted.ExpiresAt()),
		)
		if cfg.OnAdopt != nil {
			cfg.OnAdopt(ctx)
		}
		return true
	}
	if readErr != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "failed to read the stored license", slog.String("error", readErr.Error()))
	}
	if recordErr != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "failed to persist ended trial", slog.String("error", recordErr.Error()))
	}
	if configured != nil {
		log.LogAttrs(ctx, slog.LevelInfo, "license expired, taking over the configured one",
			slog.String("plan", configured.Plan()),
			slog.Time("expires_at", configured.ExpiresAt()),
		)
		if cfg.OnAdopt != nil {
			cfg.OnAdopt(ctx)
		}
		return true
	}
	cfg.State.record(ent)
	log.LogAttrs(ctx, slog.LevelWarn, "license expired, reverting to community edition",
		slog.Time("expired_at", ent.expiresAt),
		slog.Bool("restart_required", cfg.State.RestartRequired()),
	)
	if cfg.OnExpired != nil {
		cfg.OnExpired(ctx)
	}
	return true
}

// configuredSuccessor returns the License of cfg.ConfiguredKey when it can take
// over from an expired license, and nil when it cannot. It applies the checks
// of the start: signature, expiry, trial binding and ended trials.
func (h *Holder) configuredSuccessor(ctx context.Context, cfg ExpiryWatcherConfig, now time.Time) License {
	if cfg.ConfiguredKey == "" {
		return nil
	}
	instanceID := cfg.InstanceID
	if instanceID == "" && cfg.DB != nil {
		// Without an instance ID only a bound trial key is rejected.
		if id, err := GetOrCreateInstanceID(ctx, cfg.DB); err == nil {
			instanceID = id
		}
	}
	lic, err := ValidateKeyForInstance(cfg.ConfiguredKey, instanceID)
	if err != nil || !now.Before(lic.ExpiresAt()) || h.TrialEndPending(lic) {
		return nil
	}
	if err := CheckTrialNotEnded(ctx, cfg.DB, lic); err != nil {
		return nil
	}
	return lic
}
