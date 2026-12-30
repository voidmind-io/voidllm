// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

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
	"github.com/voidmind-io/voidllm/internal/recovery"
)

const (
	// Kind is how the heartbeat tells the license server what sends it.
	Kind = "ner-helper"
	// Product is the program name in the User-Agent of the heartbeat.
	Product = "VoidLLM-NER"

	keySetting      = "license_jwt"
	lastSentSetting = "heartbeat_last_sent"

	// defaultCheckInterval is how often the entitlement and the license file
	// are checked.
	defaultCheckInterval = time.Minute
	// defaultRetryInterval is how often the license server is asked while
	// there is a key that does not entitle the helper.
	defaultRetryInterval = time.Hour
)

// Store keeps the helper's settings across restarts.
type Store interface {
	license.SettingsReadWriter
	// SetSettings stores all values in one atomic write.
	SetSettings(ctx context.Context, values map[string]string) error
}

// Config configures Start.
type Config struct {
	// Key is the configured license key, empty when none is configured.
	Key string
	// Reload, when set, is asked at every check for the configured key, so
	// that a changed license file acts without a restart. An error or an
	// empty key keeps the license in force.
	Reload func() (string, error)
	// Store keeps the instance ID, the license key in force and the time of
	// the last heartbeat.
	Store Store
	// Version is the release of the helper.
	Version string
	// Log receives content free lines.
	Log *slog.Logger
	// ServerURL is the license server. Empty means license.DefaultServerURL.
	ServerURL string
	// InitialDelay and ActivationDelay are passed to the heartbeat.
	InitialDelay, ActivationDelay time.Duration
	// CheckInterval and RetryInterval override how often the entitlement and
	// the configured key are checked and the server is asked again.
	CheckInterval, RetryInterval time.Duration
}

// License is the license of a running helper. It is safe for concurrent use.
type License struct {
	holder    *license.Holder
	heartbeat *license.HeartbeatManager
	parent    atomic.Value // string

	cancel context.CancelFunc
	wg     sync.WaitGroup
	once   sync.Once
}

// Start picks the key that is in force, verifies it, records it in the store
// and starts the heartbeat when there is a genuine key to present, expired or
// not. A missing or unusable license is not an error: the helper then just is
// not entitled.
//
// The key in force is chosen as follows. Without a configured key the stored
// one is used. A configured key of another license (token ID) replaces the
// stored one; of two keys of the same license the one issued later wins, and
// when that does not decide, the one that expires later. A configured value that is not a license key puts no key in force: the
// stored key may belong to another license than the one the operator meant,
// so it is not used in its place.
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
	var key string
	if cfg.Key != "" && !genuine(cfg.Key) {
		cfg.Log.LogAttrs(ctx, slog.LevelError,
			"the configured license key is not a valid key, name detection is not served until it is fixed; a stored key is not used in its place")
	} else {
		key = choose(ctx, cfg.Key, stored, cfg.Log)
	}
	// A replaced key must not come back when the configuration goes away.
	if key != "" && key != stored {
		if err := remember(ctx, cfg.Store, key); err != nil {
			cfg.Log.LogAttrs(ctx, slog.LevelWarn, "failed to persist the license key", slog.String("error", err.Error()))
		}
	}

	l := &License{holder: license.NewHolder(load(ctx, cfg, key))}
	l.parent.Store("")
	l.heartbeat = license.NewHeartbeatManager(l.holder, license.HeartbeatConfig{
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
	})
	cfg.Log.LogAttrs(ctx, slog.LevelInfo, "license loaded",
		slog.String("instance_id", instanceID),
		slog.String("plan", l.holder.Load().Plan()),
		slog.Bool("entitled", l.Entitled()),
	)
	if l.Entitled() {
		l.heartbeat.Ensure(ctx, key)
	} else if key != "" {
		l.heartbeat.Activated(ctx, key)
	}
	wctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.wg.Add(1)
	go l.watch(wctx, cfg, l.Entitled())
	return l, nil
}

// genuine reports whether key was issued by the license server, expired or
// not.
func genuine(key string) bool {
	_, err := license.InspectKey(key)
	return err == nil
}

// remember stores key as the key in force and lets the next heartbeat go out
// even when one was sent recently. Both are one write: a new key must not be
// left behind with the timestamp of the old one.
func remember(ctx context.Context, store Store, key string) error {
	return store.SetSettings(ctx, map[string]string{keySetting: key, lastSentSetting: ""})
}

// choose returns the key in force out of the configured and the stored one. A
// configured key of another license (token ID) wins. Of two keys of the same
// license the one issued later wins; when the issue times are equal or one is
// missing, the one that expires later wins. A key that was not issued by the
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
		if c.ID != s.ID {
			return configured
		}
		if !c.IssuedAt.IsZero() && !s.IssuedAt.IsZero() && !c.IssuedAt.Equal(s.IssuedAt) {
			if s.IssuedAt.After(c.IssuedAt) {
				return stored
			}
			return configured
		}
		if s.ExpiresAt.After(c.ExpiresAt) {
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

// watch applies a changed license file, logs when the entitlement changes and
// asks the license server again while there is a key without entitlement, for
// example after the server was not reachable.
func (l *License) watch(ctx context.Context, cfg Config, was bool) {
	defer l.wg.Done()
	check := time.NewTicker(cfg.CheckInterval)
	defer check.Stop()
	retry := time.NewTicker(cfg.RetryInterval)
	defer retry.Stop()
	file := reloader{seen: cfg.Key}
	for {
		select {
		case <-ctx.Done():
			return
		case <-check.C:
			// A failed check leaves the next one to try again.
			recovery.Run(cfg.Log, "ner.license_check", func() {
				if cfg.Reload != nil {
					l.reload(ctx, cfg, &file)
				}
				if now := l.Entitled(); now != was {
					was = now
					if now {
						cfg.Log.LogAttrs(ctx, slog.LevelInfo, "license is valid, name detection is served")
					} else {
						cfg.Log.LogAttrs(ctx, slog.LevelWarn, "license no longer covers this service, detect requests are refused")
					}
				}
			})
		case <-retry.C:
			recovery.Run(cfg.Log, "ner.license_retry", func() {
				if key := l.holder.Key(); key != "" && !l.Entitled() {
					l.heartbeat.Activated(ctx, key)
				}
			})
		}
	}
}

// reloader remembers what the license file last held.
type reloader struct {
	seen   string
	failed bool
}

// reload puts a changed configured key in force, by the same rules as Start.
// A file that cannot be read or holds no key, for example one that is just
// being written, keeps the license in force.
func (l *License) reload(ctx context.Context, cfg Config, file *reloader) {
	configured, err := cfg.Reload()
	if err != nil || configured == "" {
		if !file.failed {
			file.failed = true
			reason := "it is empty"
			if err != nil {
				reason = err.Error()
			}
			cfg.Log.LogAttrs(ctx, slog.LevelWarn, "license file cannot be used, keeping the current license", slog.String("reason", reason))
		}
		return
	}
	file.failed = false
	if configured == file.seen {
		return
	}
	file.seen = configured
	if !genuine(configured) {
		cfg.Log.LogAttrs(ctx, slog.LevelWarn, "license file holds no valid key, keeping the current license")
		return
	}
	// The heartbeat may renew the key or end a trial at any time, so the key
	// is chosen against the one in force and applied in one step.
	applied := l.holder.Reconcile(func(active string) (license.License, string, bool) {
		current := active
		if current == "" {
			stored, err := cfg.Store.GetSetting(ctx, keySetting)
			if err != nil {
				cfg.Log.LogAttrs(ctx, slog.LevelWarn, "failed to read the stored license", slog.String("error", err.Error()))
				return nil, "", false
			}
			current = stored
		}
		key := choose(ctx, configured, current, cfg.Log)
		if key == active {
			return nil, "", false
		}
		// The store keeps the values in memory when it cannot write them, so
		// the key takes effect either way.
		if err := remember(ctx, cfg.Store, key); err != nil {
			cfg.Log.LogAttrs(ctx, slog.LevelWarn, "failed to persist the license key", slog.String("error", err.Error()))
		}
		lic := load(ctx, cfg, key)
		// An end that could not be written yet is not in the store.
		if l.holder.TrialEndPending(lic) {
			lic = license.Verify("", false)
		}
		return lic, key, true
	})
	if !applied {
		return
	}
	cfg.Log.LogAttrs(ctx, slog.LevelInfo, "license file changed",
		slog.String("plan", l.holder.Load().Plan()),
		slog.Bool("entitled", l.Entitled()),
	)
	l.heartbeat.Activated(ctx, l.holder.Key())
}

// Close stops the heartbeat and waits for it. It is safe to call more than
// once.
func (l *License) Close() {
	l.once.Do(func() {
		l.cancel()
		l.wg.Wait()
		l.heartbeat.Stop()
	})
}
