// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package license

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery"
	"github.com/voidmind-io/voidllm/internal/storedtime"
	"github.com/voidmind-io/voidllm/internal/transporterr"
)

const (
	// DefaultServerURL is the production license verification endpoint.
	DefaultServerURL = "https://license.voidllm.ai"

	// DefaultInterval is the default heartbeat interval.
	DefaultInterval = 24 * time.Hour

	// refreshThreshold is how close to expiry the license must be before
	// the heartbeat will accept and store a refreshed JWT.
	refreshThreshold = 7 * 24 * time.Hour

	requestTimeout = 30 * time.Second

	// maxResponseSize limits the license server response body to prevent
	// memory exhaustion from a compromised or misconfigured server.
	maxResponseSize = 1 << 20 // 1 MB

	// lastSentSetting holds when the license server last answered.
	lastSentSetting = "heartbeat_last_sent"
)

// HeartbeatConfig configures the license heartbeat background goroutine.
type HeartbeatConfig struct {
	// ServerURL is the base URL of the license server (e.g. "https://license.voidllm.ai").
	ServerURL string
	// Interval is the pause after a heartbeat the license server answered.
	// Defaults to DefaultInterval. A failed one is retried sooner.
	Interval time.Duration
	// Log is the structured logger for heartbeat events.
	Log *slog.Logger
	// DB persists refreshed license JWTs, tracks the last heartbeat timestamp
	// and holds the retry slot.
	// When nil, refreshed JWTs are stored in memory only and per-pod deduplication
	// is skipped.
	DB SettingsReadWriter
	// InstanceID is the stable UUID for this deployment, included in heartbeat
	// requests so the license server can track instance count.
	InstanceID string
	// Version is the release of the running program, sent in the User-Agent.
	Version string
	// Product is the program name in the User-Agent. Empty means "VoidLLM".
	Product string
	// IgnoreTrialBinding accepts a refreshed trial key that is bound to
	// another instance, for a helper that serves a VoidLLM installation and
	// has an instance ID of its own.
	IgnoreTrialBinding bool
	// InitialDelay is how long the first heartbeat waits after the start.
	// Zero means one minute.
	InitialDelay time.Duration
	// ActivationDelay is how long the heartbeat requested through Trigger
	// waits. Zero means ten seconds.
	ActivationDelay time.Duration
	// Kind, when set, tells the license server what sends the heartbeat, for
	// a program other than VoidLLM.
	Kind string
	// ParentInstanceID, when set, is asked before every request for the
	// instance ID of the installation this program currently serves. An empty
	// result is not sent. It is called from the heartbeat goroutine, so it must
	// be safe for concurrent use and must not block.
	ParentInstanceID func() string
	// Trigger, when set, requests an extra heartbeat soon after a new license
	// key was activated, ahead of the regular schedule.
	Trigger <-chan struct{}
	// State, when set, is updated if the heartbeat ends a trial license.
	State *ExpiryState
	// OnDowngrade, when set, runs after the heartbeat swapped a trial license
	// to community, for example to re-gate the model registry.
	OnDowngrade func(ctx context.Context)
	// OnRenewed, when set, runs after a key from the license server was put in
	// force and stored.
	OnRenewed func(ctx context.Context)
	// Sync, when set, brings the holder up to date with the stored key. It
	// runs before every beat and after a renewal was dropped because another
	// key had been stored meanwhile. It must not start or stop a heartbeat.
	Sync func(ctx context.Context)

	// state carries retries from one beat to the next.
	state *beatState
	// now, newTimer and random replace the clock and the jitter in tests.
	now      func() time.Time
	newTimer func(time.Duration) (<-chan time.Time, func())
	random   func() float64
}

// initialDelay lets the application fully start before the first heartbeat.
// It is a variable so tests can shorten it.
var initialDelay = 1 * time.Minute

// activationDelay is how long after a key activation the extra heartbeat
// fires. It is a variable so tests can shorten it.
var activationDelay = 10 * time.Second

var heartbeatClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
	},
}

type verifyRequest struct {
	Key        string `json:"key"`
	InstanceID string `json:"instance_id,omitempty"`
	Kind       string `json:"kind,omitempty"`
	// ParentInstanceID is the installation a helper program belongs to.
	ParentInstanceID string `json:"parent_instance_id,omitempty"`
}

type verifyResponse struct {
	Status         string `json:"status"`
	Plan           string `json:"plan,omitempty"`
	ExpiresAt      string `json:"expires_at,omitempty"`
	RevokedAt      string `json:"revoked_at,omitempty"`
	Key            string `json:"key,omitempty"`
	PaymentWarning string `json:"payment_warning,omitempty"`
}

// statusError is an answer of the license server with a status other than 200.
type statusError struct{ code int }

// Error names the status.
func (e statusError) Error() string {
	return fmt.Sprintf("unexpected status %d from license server", e.code)
}

// retryable reports whether asking again soon can help.
func (e statusError) retryable() bool {
	return e.code == http.StatusRequestTimeout || e.code == http.StatusTooManyRequests ||
		e.code >= http.StatusInternalServerError
}

// reason says what the status means, in fixed words.
func (e statusError) reason() string {
	switch {
	case e.code == http.StatusBadRequest:
		return "key_rejected"
	case e.code == http.StatusUnauthorized || e.code == http.StatusForbidden:
		return "request_refused"
	case e.code == http.StatusNotFound:
		return "license_unknown"
	case e.code == http.StatusTooManyRequests:
		return "rate_limited"
	case e.code >= http.StatusInternalServerError:
		return "server_error"
	}
	return "unexpected_status"
}

// StartHeartbeat launches a background goroutine that periodically verifies
// the license key against the license server. A key the server returns is put
// in force and stored when the current license is about to expire, or when it
// is a newer issue of the same license with other features, plan or limits. A
// failed beat is retried on retrySchedule and never touches the license.
//
// The returned function stops the goroutine, cancels any in-flight HTTP request,
// and blocks until the goroutine exits.
func StartHeartbeat(holder *Holder, rawKey string, cfg HeartbeatConfig) func() {
	if cfg.ServerURL == "" {
		cfg.ServerURL = DefaultServerURL
	}
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.InitialDelay <= 0 {
		cfg.InitialDelay = initialDelay
	}
	if cfg.ActivationDelay <= 0 {
		cfg.ActivationDelay = activationDelay
	}

	done := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)

	go func() {
		defer wg.Done()

		log := cfg.Log.With(slog.String("component", "license.heartbeat"))
		holder.seedKey(rawKey)
		state := &beatState{}
		attempt := cfg
		attempt.Log = log
		attempt.state = state
		newTimer := cfg.newTimer
		if newTimer == nil {
			newTimer = func(d time.Duration) (<-chan time.Time, func()) {
				t := time.NewTimer(d)
				return t.C, func() { t.Stop() }
			}
		}

		// beat sends the key that is active right now, which may differ from
		// the one this goroutine started with. It returns the pause until the
		// next one.
		beat := func(ctx context.Context) time.Duration {
			// A step that cannot be done is tried again after a short pause.
			pause := func() time.Duration { return cfg.jittered(retryDelay(1), retryDelay(1)) }
			flushed := false
			if !recovery.Run(log, "license.heartbeat", func() {
				holder.retryEnded(ctx, cfg.DB, cfg.InstanceID, cfg.IgnoreTrialBinding, log)
				flushed = state.flush(ctx, holder, attempt)
			}) || !flushed {
				return pause()
			}
			if cfg.Sync != nil {
				// The beat goes on with the license that is in force.
				recovery.Run(log, "license.sync", func() { cfg.Sync(ctx) })
			}
			key := holder.Key()
			if key == "" {
				return cfg.Interval
			}
			before := holder.Load()
			// A beat that ends this way counts as a failed attempt, once.
			var wait time.Duration
			state.counted = false
			if !recovery.Run(log, "license.heartbeat", func() {
				_, wait = runHeartbeat(ctx, holder, key, attempt)
			}) && (state.counted || !recovery.Run(log, "license.heartbeat", func() {
				wait = state.failed(ctx, attempt, true)
			})) {
				delay := retryDelay(state.failures)
				wait = cfg.jittered(delay, delay)
			}
			ent, wasEnterprise := before.(*enterpriseLicense)
			if _, nowCommunity := holder.Load().(communityLicense); wasEnterprise && ent.trial && nowCommunity {
				if !recovery.Run(log, "license.heartbeat", func() {
					cfg.State.record(ent)
					if cfg.OnDowngrade != nil {
						cfg.OnDowngrade(ctx)
					}
				}) {
					return pause()
				}
			}
			return wait
		}

		// triggered waits briefly after an activation, then clears the
		// multi-pod dedup marker and the retry slot so the new key is verified
		// right away.
		triggered := func() bool {
			select {
			case <-time.After(cfg.ActivationDelay):
			case <-done:
				return false
			}
			state.failures = 0
			if cfg.DB != nil {
				for _, key := range []string{lastSentSetting, retrySetting} {
					if err := cfg.DB.SetSetting(ctx, key, ""); err != nil {
						log.LogAttrs(ctx, slog.LevelDebug, "failed to clear heartbeat timestamp",
							slog.String("error", err.Error()))
					}
				}
			}
			return true
		}

		// Wait before the first heartbeat to let the app fully start.
		wait := cfg.InitialDelay
		for {
			timer, stopTimer := newTimer(wait)
			select {
			case <-timer:
			case <-cfg.Trigger:
				stopTimer()
				if !triggered() {
					return
				}
			case <-done:
				stopTimer()
				return
			}
			wait = beat(ctx)
		}
	}()

	return func() {
		close(done)
		cancel()
		wg.Wait()
	}
}

// runHeartbeat performs a single heartbeat check against the license server.
// It returns the (possibly updated) raw license key and how long to wait until
// the next check.
func runHeartbeat(ctx context.Context, holder *Holder, rawKey string, cfg HeartbeatConfig) (string, time.Duration) {
	instanceID, log, db := cfg.InstanceID, cfg.Log, cfg.DB
	interval := cfg.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	state := cfg.state
	if state == nil {
		state = &beatState{}
	}

	// Check if heartbeat was already sent recently (by this or another pod).
	if db != nil {
		lastSent, settErr := db.GetSetting(ctx, lastSentSetting)
		if settErr != nil {
			log.LogAttrs(ctx, slog.LevelDebug, "failed to read heartbeat timestamp, proceeding",
				slog.String("error", settErr.Error()),
			)
		}
		if lastSent != "" {
			t, err := time.Parse(time.RFC3339, lastSent)
			// A time further ahead than the clocks of two instances differ
			// comes from a wrong clock and must not stop the heartbeat.
			if age := cfg.currentTime().Sub(t); err == nil && age >= -time.Hour && age < 23*time.Hour {
				log.LogAttrs(ctx, slog.LevelDebug, "heartbeat already sent recently, skipping",
					slog.String("last_sent", lastSent),
				)
				return rawKey, interval
			}
		}
	}

	// The stored key is read before the request: a renewal replaces exactly
	// this value or is dropped.
	var stored string
	if db != nil {
		var err error
		if stored, err = db.GetSetting(ctx, licenseSetting); err != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "failed to read the stored license, trying again later",
				slog.String("error", err.Error()))
			return rawKey, cfg.jittered(retryDelay(1), retryDelay(1))
		}
		newer, err := supersedes(ctx, db, instanceID, cfg.IgnoreTrialBinding, rawKey, stored)
		if err != nil || newer != nil {
			log.LogAttrs(ctx, slog.LevelDebug, "another license key was stored, not sending the current one")
			return rawKey, cfg.jittered(retryDelay(1), retryDelay(1))
		}
	}

	if wait, ok := state.claim(ctx, cfg); !ok {
		log.LogAttrs(ctx, slog.LevelDebug, "another instance attempted the heartbeat, waiting")
		return rawKey, wait
	}

	resp, err := sendVerifyRequest(ctx, rawKey, cfg)
	var status statusError
	if errors.As(err, &status) {
		log.Warn("license server returned an error",
			slog.Int("http_status", status.code),
			slog.String("reason", status.reason()),
		)
		return rawKey, state.failed(ctx, cfg, status.retryable())
	}
	if err != nil {
		// The raw error can name the configured proxy (host:port), so only a
		// fixed category is logged.
		log.Warn("network error, continuing offline", slog.String("category", transporterr.Category(err)))
		return rawKey, state.failed(ctx, cfg, true)
	}

	// answered records the heartbeat for the other instances (dedup for
	// multi-pod) and clears the retries. When another key was activated while
	// the request ran, the answer must not delay the check of that key.
	answered := func() (string, time.Duration) {
		current := true
		if db != nil {
			// Under the key lock, so a local activation waits for the write.
			holder.Reconcile(func(active string) (License, string, bool) {
				now, err := db.GetSetting(ctx, licenseSetting)
				current = err == nil && (active == "" || active == rawKey) && (now == stored || now == rawKey)
				if current {
					if err := db.SetSetting(ctx, lastSentSetting, storedtime.Format(cfg.currentTime())); err != nil {
						log.LogAttrs(ctx, slog.LevelDebug, "failed to write heartbeat timestamp",
							slog.String("error", err.Error()))
					}
				}
				return nil, "", false
			})
		}
		state.succeeded(ctx, cfg)
		if !current {
			return rawKey, cfg.jittered(retryDelay(1), retryDelay(1))
		}
		return rawKey, interval
	}

	switch resp.Status {
	case "active":
		if resp.PaymentWarning != "" {
			log.Warn("subscription payment issue",
				slog.String("warning", resp.PaymentWarning),
			)
		}
		if resp.Key == "" || resp.Key == rawKey {
			log.Info("license active",
				slog.String("plan", resp.Plan),
			)
			return answered()
		}
		newLic, ok := acceptKey(ctx, holder.Load(), resp, cfg)
		if !ok || holder.TrialEndPending(newLic) {
			return answered()
		}

		var saveErr error
		var persist func() (bool, error)
		if db != nil {
			persist = func() (bool, error) {
				var swapped bool
				swapped, saveErr = db.CompareAndSwapSetting(ctx, licenseSetting, stored, resp.Key)
				return swapped, saveErr
			}
		}
		applied, refreshErr := holder.refresh(rawKey, resp.Key, newLic, persist)
		if !applied {
			log.Info("refreshed license dropped, another key was activated meanwhile")
			if cfg.Sync != nil {
				cfg.Sync(ctx)
			}
			state.succeeded(ctx, cfg)
			return rawKey, cfg.jittered(retryDelay(1), retryDelay(1))
		}
		rawKey = resp.Key
		log.Info("license refreshed",
			slog.String("plan", resp.Plan),
			slog.String("expires_at", resp.ExpiresAt),
		)
		if refreshErr != nil {
			log.Warn("failed to persist refreshed license to database",
				slog.String("error", saveErr.Error()),
			)
			state.unsaved = &unsavedKey{old: stored, key: resp.Key}
			if cfg.OnRenewed != nil {
				cfg.OnRenewed(ctx)
			}
			return rawKey, cfg.jittered(retryDelay(1), retryDelay(1))
		}
		key, wait := answered()
		if cfg.OnRenewed != nil {
			cfg.OnRenewed(ctx)
		}
		return key, wait

	case "revoked":
		if endTrial(ctx, holder, rawKey, resp.Status, log, db) {
			return answered()
		}
		log.Warn("license revoked by server — proxy will fall back to community edition when current license expires",
			slog.String("revoked_at", resp.RevokedAt),
		)

	case "expired":
		if endTrial(ctx, holder, rawKey, resp.Status, log, db) {
			return answered()
		}
		log.Warn("license expired according to server",
			slog.String("plan", resp.Plan),
		)

	case "instance_mismatch":
		if endTrial(ctx, holder, rawKey, resp.Status, log, db) {
			return answered()
		}
		log.Warn("license is bound to a different instance according to server")

	case "unknown":
		log.Warn("license not recognized by server")

	case "error":
		// The server's message is free text and is not logged.
		log.Warn("license server returned an error",
			slog.Int("http_status", http.StatusOK),
			slog.String("reason", "server_reported_error"),
		)
		return rawKey, state.failed(ctx, cfg, true)

	default:
		log.Warn("license server returned an error",
			slog.Int("http_status", http.StatusOK),
			slog.String("reason", "unknown_answer"),
		)
		return rawKey, state.failed(ctx, cfg, true)
	}

	return answered()
}

// acceptKey decides whether the key of an "active" answer replaces lic and
// returns its License. A key is taken when lic is not an enterprise license
// (for example after it expired), when lic expires within refreshThreshold and
// the key expires later, or when the key is a reissue of lic (see reissued).
func acceptKey(ctx context.Context, lic License, resp *verifyResponse, cfg HeartbeatConfig) (License, bool) {
	log := cfg.Log
	var newLic License
	var valErr error
	if cfg.IgnoreTrialBinding {
		newLic, valErr = ValidateKey(resp.Key)
	} else {
		newLic, valErr = ValidateKeyForInstance(resp.Key, cfg.InstanceID)
	}
	if valErr != nil {
		log.Warn("received invalid refresh key from server",
			slog.String("error", valErr.Error()),
		)
		return nil, false
	}

	if lic.Edition() == EditionEnterprise && !reissued(lic, newLic) {
		expiresAt := lic.ExpiresAt()
		if expiresAt.IsZero() || expiresAt.Sub(cfg.currentTime()) >= refreshThreshold {
			log.Info("license active, no refresh needed",
				slog.String("plan", resp.Plan),
				slog.Time("expires_at", expiresAt),
			)
			return nil, false
		}
		// Verify the refreshed JWT belongs to the same customer.
		if newLic.CustomerID() != lic.CustomerID() {
			log.Warn("refreshed license has different customer ID, rejecting",
				slog.String("expected", lic.CustomerID()),
				slog.String("received", newLic.CustomerID()),
			)
			return nil, false
		}
		if !newLic.ExpiresAt().After(expiresAt) {
			log.Warn("refresh JWT does not extend expiry, rejecting",
				slog.Time("current_expires", expiresAt),
				slog.Time("refresh_expires", newLic.ExpiresAt()),
			)
			return nil, false
		}
	}

	// A trial that ended on this installation stays ended, whatever the server
	// sends afterwards.
	if err := CheckTrialNotEnded(ctx, cfg.DB, newLic); errors.Is(err, ErrTrialEnded) {
		log.Warn("server sent a key of a trial that already ended, rejecting")
		return nil, false
	} else if err != nil {
		log.Warn("failed to check for ended trials", slog.String("error", err.Error()))
	}
	return newLic, true
}

// reissued reports whether next is a later issue of the license cur with other
// features, plan or limits: the same non-empty ID and the same customer, issued
// later and expiring no earlier. Removed features count as a change.
func reissued(cur, next License) bool {
	c, ok := cur.(*enterpriseLicense)
	if !ok {
		return false
	}
	n, ok := next.(*enterpriseLicense)
	if !ok || c.id == "" || n.id != c.id || n.customerID != c.customerID ||
		n.expiresAt.Before(c.expiresAt) || !n.issuedAt.After(c.issuedAt) {
		return false
	}
	return n.plan != c.plan || n.maxOrgs != c.maxOrgs || n.maxTeams != c.maxTeams ||
		!maps.Equal(n.features, c.features)
}

// endTrial swaps a trial license to community when the license server reports
// that the trial ended or does not belong to this instance. It acts only when
// sentKey, the key the request was sent with, is still the active key; paid
// licenses are left alone. The ended trial's token ID is persisted so the key
// is not accepted again. It reports whether the swap happened.
func endTrial(ctx context.Context, holder *Holder, sentKey, status string, log *slog.Logger, db SettingsReadWriter) bool {
	var recordErr error
	if !holder.endTrialFor(sentKey, func(ent *enterpriseLicense) {
		recordErr = holder.recordEnd(ctx, db, ent)
	}) {
		return false
	}
	log.LogAttrs(ctx, slog.LevelWarn, "trial license ended according to server, reverting to community edition",
		slog.String("status", status))
	if recordErr != nil {
		log.LogAttrs(ctx, slog.LevelWarn, "failed to persist ended trial", slog.String("error", recordErr.Error()))
	}
	return true
}

// sendVerifyRequest posts the license key to the server and returns the parsed response.
func sendVerifyRequest(ctx context.Context, key string, cfg HeartbeatConfig) (*verifyResponse, error) {
	payload := verifyRequest{Key: key, InstanceID: cfg.InstanceID, Kind: cfg.Kind}
	if cfg.ParentInstanceID != nil {
		payload.ParentInstanceID = cfg.ParentInstanceID()
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal request: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.ServerURL+"/v1/verify", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	product := cfg.Product
	if product == "" {
		product = "VoidLLM"
	}
	req.Header.Set("User-Agent", product+"/"+cfg.Version)

	resp, err := heartbeatClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, statusError{code: resp.StatusCode}
	}

	var vr verifyResponse
	if decErr := json.NewDecoder(io.LimitReader(resp.Body, maxResponseSize)).Decode(&vr); decErr != nil {
		return nil, fmt.Errorf("decode response: %w", decErr)
	}
	return &vr, nil
}
