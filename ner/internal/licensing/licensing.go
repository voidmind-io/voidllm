// Package licensing holds the license of the helper in serve mode: which key
// is in force, the heartbeat that renews it and the answer to whether name
// detection may run. It uses the license package of VoidLLM, so both programs
// judge a key the same way. It never logs a key.
package licensing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/voidmind-io/voidllm/internal/license"
)

const (
	// Kind is how the heartbeat tells the license server what sends it.
	Kind = "ner-helper"
	// Product is the program name in the User-Agent of the heartbeat.
	Product = "VoidLLM-NER"

	keySetting = "license_jwt"

	// defaultCheckInterval is how often a change of the entitlement is logged.
	defaultCheckInterval = time.Minute
	// defaultRetryInterval is how often the license server is asked while
	// there is a key that does not entitle the helper.
	defaultRetryInterval = time.Hour
)

// Config configures Start.
type Config struct {
	// Key is the configured license key, empty when none is configured.
	Key string
	// Store keeps the instance ID, the refreshed key and the time of the last
	// heartbeat.
	Store license.SettingsReadWriter
	// Version is the release of the helper.
	Version string
	// Log receives content free lines.
	Log *slog.Logger
	// ServerURL is the license server. Empty means license.DefaultServerURL.
	ServerURL string
	// InitialDelay and ActivationDelay are passed to the heartbeat.
	InitialDelay, ActivationDelay time.Duration
	// CheckInterval and RetryInterval override how often the entitlement is
	// checked and the server is asked again.
	CheckInterval, RetryInterval time.Duration
}

// License is the license of a running helper. It is safe for concurrent use.
type License struct {
	holder  *license.Holder
	parent  atomic.Value // string
	trigger chan struct{}

	cancel context.CancelFunc
	wg     sync.WaitGroup
	stopHB func()
	once   sync.Once
}

// Start picks the key that is in force, verifies it and starts the heartbeat
// when there is a genuine key to present, expired or not. A missing or
// unusable license is not an error: the helper then just is not entitled.
func Start(ctx context.Context, cfg Config) (*License, error) {
	if cfg.Store == nil {
		return nil, errors.New("licensing: a store is required")
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.CheckInterval <= 0 {
		cfg.CheckInterval = defaultCheckInterval
	}
	if cfg.RetryInterval <= 0 {
		cfg.RetryInterval = defaultRetryInterval
	}
	instanceID, err := license.GetOrCreateInstanceID(ctx, cfg.Store)
	if err != nil {
		// The store holds the ID in memory even when it cannot write it.
		cfg.Log.LogAttrs(ctx, slog.LevelWarn, "failed to persist the instance ID", slog.String("error", err.Error()))
		if instanceID, err = cfg.Store.GetSetting(ctx, "instance_id"); err != nil {
			return nil, fmt.Errorf("read instance ID: %w", err)
		}
	}
	stored, err := cfg.Store.GetSetting(ctx, keySetting)
	if err != nil {
		return nil, fmt.Errorf("read stored license: %w", err)
	}
	key := choose(ctx, cfg.Key, stored, cfg.Log)

	l := &License{holder: license.NewHolder(load(ctx, cfg, key)), trigger: make(chan struct{}, 1)}
	l.parent.Store("")
	cfg.Log.LogAttrs(ctx, slog.LevelInfo, "license loaded",
		slog.String("instance_id", instanceID),
		slog.String("plan", l.holder.Load().Plan()),
		slog.Bool("entitled", l.Entitled()),
	)
	if key != "" {
		if !l.Entitled() {
			l.askSoon()
		}
		l.stopHB = license.StartHeartbeat(l.holder, key, license.HeartbeatConfig{
			ServerURL:          cfg.ServerURL,
			Log:                cfg.Log,
			DB:                 cfg.Store,
			InstanceID:         instanceID,
			Version:            cfg.Version,
			Product:            Product,
			Kind:               Kind,
			ParentInstanceID:   l.Parent,
			IgnoreTrialBinding: true,
			InitialDelay:       cfg.InitialDelay,
			ActivationDelay:    cfg.ActivationDelay,
			Trigger:            l.trigger,
		})
	}
	wctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.wg.Add(1)
	go l.watch(wctx, cfg, key != "")
	return l, nil
}

// choose returns the key in force out of the configured and the stored one. A
// configured key of another license (token ID) wins; of two keys of the same
// license the one that expires later wins. A key that was not issued by the
// license server is ignored.
func choose(ctx context.Context, configured, stored string, log *slog.Logger) string {
	inspect := func(key, source string) (license.KeyInfo, bool) {
		if key == "" {
			return license.KeyInfo{}, false
		}
		info, err := license.InspectKey(key)
		if err != nil {
			log.LogAttrs(ctx, slog.LevelWarn, "ignoring a license key that is not valid", slog.String("source", source))
			return license.KeyInfo{}, false
		}
		return info, true
	}
	c, cok := inspect(configured, "configuration")
	s, sok := inspect(stored, "data directory")
	switch {
	case cok && sok:
		if c.ID == s.ID && s.ExpiresAt.After(c.ExpiresAt) {
			return stored
		}
		return configured
	case cok:
		return configured
	case sok:
		return stored
	}
	return ""
}

// load verifies key. The trial instance binding is not checked: a trial is
// bound to the VoidLLM installation, and the helper has its own instance ID. A
// trial the license server ended earlier stays ended.
func load(ctx context.Context, cfg Config, key string) license.License {
	community := license.Verify("", false)
	if key == "" {
		return community
	}
	lic, err := license.ValidateKey(key)
	if err != nil {
		cfg.Log.LogAttrs(ctx, slog.LevelWarn, "license key is not valid", slog.String("error", err.Error()))
		return community
	}
	if err := license.CheckTrialNotEnded(ctx, cfg.Store, lic); err != nil {
		cfg.Log.LogAttrs(ctx, slog.LevelWarn, "trial check", slog.String("error", err.Error()))
		if errors.Is(err, license.ErrTrialEnded) {
			return community
		}
	}
	return lic
}

// Entitled reports whether the license in force allows running name detection
// as its own service. It is evaluated on every call, so expiry and renewal act
// without a restart.
func (l *License) Entitled() bool {
	return license.NERServiceEnabled(l.holder.Load())
}

// SetParent records the instance ID of the VoidLLM installation the helper
// serves. Anything but a plain UUID is ignored.
func (l *License) SetParent(id string) {
	if len(id) != 36 {
		return
	}
	if _, err := uuid.Parse(id); err != nil {
		return
	}
	l.parent.Store(id)
}

// Parent returns the last instance ID given to SetParent, or an empty string.
func (l *License) Parent() string {
	id, _ := l.parent.Load().(string) // only strings are stored
	return id
}

// askSoon requests a heartbeat ahead of the schedule. It also clears the
// marker that would otherwise skip it after a recent one.
func (l *License) askSoon() {
	select {
	case l.trigger <- struct{}{}:
	default:
	}
}

// watch logs when the entitlement changes and asks the license server again
// while there is a key without entitlement, for example after the server was
// not reachable.
func (l *License) watch(ctx context.Context, cfg Config, haveKey bool) {
	defer l.wg.Done()
	check := time.NewTicker(cfg.CheckInterval)
	defer check.Stop()
	retry := time.NewTicker(cfg.RetryInterval)
	defer retry.Stop()
	was := l.Entitled()
	for {
		select {
		case <-ctx.Done():
			return
		case <-check.C:
			if now := l.Entitled(); now != was {
				was = now
				if now {
					cfg.Log.LogAttrs(ctx, slog.LevelInfo, "license is valid again, name detection is served")
				} else {
					cfg.Log.LogAttrs(ctx, slog.LevelWarn, "license no longer covers this service, detect requests are refused")
				}
			}
		case <-retry.C:
			if haveKey && !l.Entitled() {
				l.askSoon()
			}
		}
	}
}

// Close stops the heartbeat and waits for it. It is safe to call more than
// once.
func (l *License) Close() {
	l.once.Do(func() {
		l.cancel()
		l.wg.Wait()
		if l.stopHB != nil {
			l.stopHB()
		}
	})
}
