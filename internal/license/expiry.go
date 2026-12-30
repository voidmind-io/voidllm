// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery"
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
		check := func() {
			// A check that panics is logged, and the next one still comes.
			recovery.Run(cfg.Log, "license.expiry", func() { CheckExpiry(ctx, holder, cfg) })
		}
		check()
		ticker := time.NewTicker(cfg.Interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				check()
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
// have renewed the license. Otherwise the holder is swapped to community, the
// state is flagged, the expiry is logged once and an expired trial is recorded
// as ended. When the stored key cannot be read the trial is recorded only after
// a later read shows no newer key.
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

	var adopted License
	var readErr, recordErr error
	// Under the key lock, so no activation or refresh comes between the look
	// at the stored key and the swap.
	swapped := holder.Reconcile(func(active string) (License, string, bool) {
		if holder.Load() != cur {
			return nil, "", false
		}
		if cfg.DB == nil {
			holder.rememberLapsed(ent, active)
			return communityLicense{}, active, true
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
		holder.rememberLapsed(ent, active)
		return communityLicense{}, active, true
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
	cfg.State.record(ent)
	if readErr != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "failed to read the stored license", slog.String("error", readErr.Error()))
	}
	if recordErr != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "failed to persist ended trial", slog.String("error", recordErr.Error()))
	}
	log.LogAttrs(ctx, slog.LevelWarn, "license expired, reverting to community edition",
		slog.Time("expired_at", ent.expiresAt),
		slog.Bool("restart_required", cfg.State.RestartRequired()),
	)
	if cfg.OnExpired != nil {
		cfg.OnExpired(ctx)
	}
	return true
}
