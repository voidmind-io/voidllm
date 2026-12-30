package pricing

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery"
)

// CacheSettingKey is the settings table key holding the last refreshed
// catalog so a restart does not need the network.
const CacheSettingKey = "pricing.catalog_cache"

// DefaultRefreshInterval is how often an enabled manager refreshes.
const DefaultRefreshInterval = 24 * time.Hour

// Store persists the catalog cache. *db.DB implements it.
type Store interface {
	// GetSetting returns the value for key, or an empty string when unset.
	GetSetting(ctx context.Context, key string) (string, error)
	// SetSetting stores value under key.
	SetSetting(ctx context.Context, key, value string) error
}

// Options configures a Manager.
type Options struct {
	// Enabled turns on the cache load and the periodic online refresh.
	Enabled bool
	// Store persists the refreshed catalog. Nil disables caching.
	Store Store
	// Client downloads the data. Nil uses a default client for models.dev.
	Client *Client
	// UserAgent is sent with downloads when Client is nil.
	UserAgent string
	// Interval between refreshes; DefaultRefreshInterval when zero.
	Interval time.Duration
	// Now returns the current time; time.Now when nil.
	Now func() time.Time
	// Log receives warnings; slog.Default when nil.
	Log *slog.Logger
}

// Status describes the refresh state of a Manager.
type Status struct {
	// Enabled reports whether online refresh is configured.
	Enabled bool
	// LastRefreshAt is the time of the last refresh attempt, or the zero
	// time when none happened.
	LastRefreshAt time.Time
	// LastErrorCode is the error code of the last attempt, empty on success.
	LastErrorCode string
}

// Manager holds the active catalog and refreshes it. The active catalog is
// swapped atomically; readers never block.
type Manager struct {
	opts     Options
	client   *Client
	embedded *Catalog
	cur      atomic.Pointer[Catalog]

	// refreshMu serializes RefreshOnce.
	refreshMu sync.Mutex
	// mu guards the fields below; the catalog and the status are published
	// together under it.
	mu        sync.Mutex
	indexETag string
	lastAt    time.Time
	lastCode  string
	failing   bool
	// dirty is true while the active catalog is not yet stored in the cache.
	dirty bool
}

// NewManager creates a Manager serving the embedded catalog.
func NewManager(opts Options) (*Manager, error) {
	emb, err := Embedded()
	if err != nil {
		return nil, err
	}
	if opts.Interval <= 0 {
		opts.Interval = DefaultRefreshInterval
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	m := &Manager{opts: opts, client: opts.Client, embedded: emb}
	if m.client == nil {
		ua := opts.UserAgent
		if ua == "" {
			ua = "VoidLLM"
		}
		m.client = NewClient("", ua, nil)
	}
	m.cur.Store(emb)
	return m, nil
}

// Catalog returns the active catalog. It is never nil.
func (m *Manager) Catalog() *Catalog { return m.cur.Load() }

// Status returns the refresh state.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Status{Enabled: m.opts.Enabled, LastRefreshAt: m.lastAt, LastErrorCode: m.lastCode}
}

// LoadCache replaces the active catalog with the cached one from the store
// when it is valid and newer than the embedded snapshot. A missing or unusable
// cache is not an error.
func (m *Manager) LoadCache(ctx context.Context) {
	if m.opts.Store == nil {
		return
	}
	raw, err := m.opts.Store.GetSetting(ctx, CacheSettingKey)
	if err != nil {
		m.opts.Log.LogAttrs(ctx, slog.LevelWarn, "pricing catalog cache unreadable",
			slog.String("error", err.Error()))
		return
	}
	if raw == "" {
		return
	}
	c, err := Parse([]byte(raw))
	if err != nil {
		m.opts.Log.LogAttrs(ctx, slog.LevelWarn, "pricing catalog cache invalid, ignoring")
		return
	}
	fetched, err := time.Parse(time.RFC3339, c.FetchedAt)
	if err != nil {
		return
	}
	generated, err := time.Parse(time.RFC3339, m.embedded.GeneratedAt)
	if err != nil {
		return
	}
	if fetched.After(generated) {
		m.mu.Lock()
		m.cur.Store(c)
		m.mu.Unlock()
	}
}

// Start loads the cache and begins the periodic refresh when the manager is
// enabled. The returned function stops the refresh and waits for it. When
// disabled it does nothing and the stop function is a no-op.
func (m *Manager) Start(ctx context.Context) (stop func()) {
	if !m.opts.Enabled {
		return func() {}
	}
	m.LoadCache(ctx)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.RefreshOnce(runCtx)
		t := time.NewTicker(m.opts.Interval)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
				m.RefreshOnce(runCtx)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// RefreshOnce runs one refresh. On failure the previous catalog stays active
// and one warning is logged per streak of failures. A catalog whose cache
// write failed is written again by the next run.
func (m *Manager) RefreshOnce(ctx context.Context) {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()

	// A cache write that failed earlier is retried first, whatever the
	// network does.
	m.flushCache(ctx)

	m.mu.Lock()
	etag := m.indexETag
	m.mu.Unlock()

	now := m.opts.Now()
	// A recovered fetch is a failed refresh: the previous catalog stays.
	var newETag string
	cat, err := recovery.Value(m.opts.Log, "pricing.refresh", func() (cat *Catalog, err error) {
		cat, newETag, err = m.client.Build(ctx, m.cur.Load(), etag, now)
		return cat, err
	})

	m.mu.Lock()
	m.lastAt = now.UTC()
	if err != nil {
		code := ErrorCode(err)
		m.lastCode = code
		first := !m.failing
		m.failing = true
		m.mu.Unlock()
		if first && ctx.Err() == nil {
			m.opts.Log.LogAttrs(ctx, slog.LevelWarn, "pricing catalog refresh failed, keeping previous catalog",
				slog.String("code", code))
		}
		return
	}
	m.lastCode = ""
	m.failing = false
	m.indexETag = newETag
	if cat != nil {
		m.cur.Store(cat)
		m.dirty = true
	}
	m.mu.Unlock()

	m.flushCache(ctx)
}

// flushCache writes the active catalog to the cache when a write is pending.
func (m *Manager) flushCache(ctx context.Context) {
	m.mu.Lock()
	pending := m.dirty
	m.mu.Unlock()
	if !pending {
		return
	}
	if err := m.cache(ctx, m.cur.Load()); err != nil {
		m.opts.Log.LogAttrs(ctx, slog.LevelWarn, "pricing catalog cache write failed",
			slog.String("error", err.Error()))
		return
	}
	m.mu.Lock()
	m.dirty = false
	m.mu.Unlock()
}

func (m *Manager) cache(ctx context.Context, c *Catalog) error {
	if m.opts.Store == nil {
		return nil
	}
	data, err := c.Marshal()
	if err != nil {
		return err
	}
	if len(data) > maxCatalogBytes {
		return fmt.Errorf("catalog of %d bytes exceeds the cache limit", len(data))
	}
	if err := m.opts.Store.SetSetting(ctx, CacheSettingKey, string(data)); err != nil {
		return fmt.Errorf("store catalog cache: %w", err)
	}
	return nil
}
