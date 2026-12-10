package mcp

import (
	"bytes"
	"container/list"
	"context"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// UserToolFetcher fetches the tool listing of serverID as seen by userID,
// using that user's own credential.
type UserToolFetcher func(ctx context.Context, serverID, userID string) (*ToolListing, error)

// DefaultUserToolCacheEntries bounds how many (server, user) listings a
// UserToolCache keeps when no bound is given.
const DefaultUserToolCacheEntries = 4096

// userToolEntry is one cached listing. It is immutable once published.
type userToolEntry struct {
	key          string
	serverID     string
	userID       string
	tools        []Tool
	headerParams map[string][]HeaderParam
	fetchedAt    time.Time
	// gen is the cache generation when the fetch that produced the entry
	// started. An entry whose generation is no longer current is never stored.
	gen uint64
}

// UserToolCache caches the tool listings of servers that use per-user OAuth.
// What such a server lists depends on who asks, so the cache is keyed by
// (server, user), is bounded (least recently used entries are dropped), and is
// never persisted: a listing fetched with one user's token is never visible to
// another user and never written to mcp_server_tools. All methods are safe for
// concurrent use.
type UserToolCache struct {
	fetcher    UserToolFetcher
	maxAge     time.Duration
	maxEntries int

	mu      sync.Mutex
	entries map[string]*list.Element // values are *userToolEntry; front = most recently used
	order   *list.List
	// gen counts invalidations. A fetch that started before an invalidation is
	// handed to its caller but not stored.
	gen      uint64
	onChange func(serverID, userID string)

	flight singleflight.Group
}

// NewUserToolCache creates a UserToolCache. A listing is considered fresh for
// maxAge (5 minutes when zero). maxEntries bounds the cache
// (DefaultUserToolCacheEntries when zero).
func NewUserToolCache(fetcher UserToolFetcher, maxAge time.Duration, maxEntries int) *UserToolCache {
	if maxAge <= 0 {
		maxAge = 5 * time.Minute
	}
	if maxEntries <= 0 {
		maxEntries = DefaultUserToolCacheEntries
	}
	return &UserToolCache{
		fetcher:    fetcher,
		maxAge:     maxAge,
		maxEntries: maxEntries,
		entries:    make(map[string]*list.Element),
		order:      list.New(),
	}
}

// SetOnChange installs fn, called with the server and user whenever a user's
// cached listing changes structurally or is invalidated. fn runs on the
// goroutine that caused the change and must not block.
func (c *UserToolCache) SetOnChange(fn func(serverID, userID string)) {
	c.mu.Lock()
	c.onChange = fn
	c.mu.Unlock()
}

func userToolKey(serverID, userID string) string { return serverID + "\x00" + userID }

// entryFor returns the fresh entry of (serverID, userID), fetching it when it
// is missing or stale.
func (c *UserToolCache) entryFor(ctx context.Context, serverID, userID string) (*userToolEntry, error) {
	for attempt := 0; ; attempt++ {
		if e := c.fresh(serverID, userID); e != nil {
			return e, nil
		}
		e, current, err := c.fetch(ctx, serverID, userID)
		if err != nil {
			return nil, err
		}
		// A listing fetched across an invalidation is stale: its waiters retry
		// once, under the new generation, instead of receiving it.
		if current || attempt >= 1 {
			return e, nil
		}
	}
}

func (c *UserToolCache) fresh(serverID, userID string) *userToolEntry {
	key := userToolKey(serverID, userID)
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.entries[key]
	if !ok {
		return nil
	}
	e := el.Value.(*userToolEntry)
	if time.Since(e.fetchedAt) >= c.maxAge {
		return nil
	}
	c.order.MoveToFront(el)
	return e
}

// fetch loads the listing from upstream with the user's token. Concurrent
// fetches of the same (server, user) share one upstream round trip; the
// shared call runs under the first caller's context, which carries that
// user's credential and no other user's.
//
// The second result reports whether the listing is still current: false when an
// invalidation happened while it was being fetched, in which case it was not
// stored.
func (c *UserToolCache) fetch(ctx context.Context, serverID, userID string) (*userToolEntry, bool, error) {
	key := userToolKey(serverID, userID)

	// The generation is captured on arrival and is part of the flight key: a
	// caller that arrives after an invalidation starts a fetch of its own and
	// never joins one that began before it, and a fetch is only published under
	// the generation it started in.
	c.mu.Lock()
	startGen := c.gen
	c.mu.Unlock()

	v, err, _ := c.flight.Do(key+"\x00"+strconv.FormatUint(startGen, 10), func() (any, error) {
		listing, fetchErr := c.fetcher(ctx, serverID, userID)
		if fetchErr != nil {
			return nil, fetchErr
		}
		entry := &userToolEntry{
			key:          key,
			serverID:     serverID,
			userID:       userID,
			tools:        copyTools(listing.Tools),
			headerParams: copyHeaderParamMap(listing.HeaderParams),
			fetchedAt:    time.Now(),
			gen:          startGen,
		}
		return entry, nil
	})
	if err != nil {
		return nil, false, err
	}
	entry := v.(*userToolEntry)

	c.mu.Lock()
	var notify func(serverID, userID string)
	current := c.gen == entry.gen
	if current {
		var previous *userToolEntry
		if el, ok := c.entries[key]; ok {
			previous = el.Value.(*userToolEntry)
			c.order.Remove(el)
		}
		c.entries[key] = c.order.PushFront(entry)
		for len(c.entries) > c.maxEntries {
			oldest := c.order.Back()
			if oldest == nil {
				break
			}
			c.order.Remove(oldest)
			delete(c.entries, oldest.Value.(*userToolEntry).key)
		}
		if c.onChange != nil && userToolsChanged(previous, entry) {
			notify = c.onChange
		}
	}
	c.mu.Unlock()
	if notify != nil {
		notify(serverID, userID)
	}
	return entry, current, nil
}

// userToolsChanged reports whether the rendered listing differs. A first
// listing, with no predecessor, counts as a change.
func userToolsChanged(before, after *userToolEntry) bool {
	if before == nil {
		return true
	}
	if len(before.tools) != len(after.tools) {
		return true
	}
	type fields struct {
		schema      []byte
		description string
	}
	byName := make(map[string]fields, len(before.tools))
	for _, t := range before.tools {
		byName[t.Name] = fields{schema: t.InputSchema, description: t.Description}
	}
	for _, t := range after.tools {
		old, ok := byName[t.Name]
		if !ok || !bytes.Equal(old.schema, t.InputSchema) || old.description != t.Description {
			return true
		}
	}
	return false
}

func copyHeaderParamMap(src map[string][]HeaderParam) map[string][]HeaderParam {
	if src == nil {
		return nil
	}
	dst := make(map[string][]HeaderParam, len(src))
	for name, params := range src {
		dst[name] = copyHeaderParams(params)
	}
	return dst
}

// GetTools returns the tools userID sees on serverID, fetching them with the
// user's credential when not cached. The caller's context must carry that
// user's UserAuth.
func (c *UserToolCache) GetTools(ctx context.Context, serverID, userID string) ([]Tool, error) {
	e, err := c.entryFor(ctx, serverID, userID)
	if err != nil {
		return nil, err
	}
	return copyTools(e.tools), nil
}

// HeaderParams returns toolName's validated x-mcp-header bindings as userID
// sees them on serverID.
func (c *UserToolCache) HeaderParams(ctx context.Context, serverID, userID, toolName string) ([]HeaderParam, error) {
	e, err := c.entryFor(ctx, serverID, userID)
	if err != nil {
		return nil, err
	}
	return copyHeaderParams(e.headerParams[toolName]), nil
}

// Snapshot returns the cached tools of (serverID, userID) without any upstream
// fetch. ok is false when nothing fresh is cached: an expired entry is not
// served.
func (c *UserToolCache) Snapshot(serverID, userID string) (tools []Tool, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, found := c.entries[userToolKey(serverID, userID)]
	if !found {
		return nil, false
	}
	e := el.Value.(*userToolEntry)
	if time.Since(e.fetchedAt) >= c.maxAge {
		return nil, false
	}
	return copyTools(e.tools), true
}

// ToolCount returns how many tools are cached for (serverID, userID), 0 when
// nothing fresh is cached.
func (c *UserToolCache) ToolCount(serverID, userID string) int {
	tools, ok := c.Snapshot(serverID, userID)
	if !ok {
		return 0
	}
	return len(tools)
}

// FreshFor returns how long ago the listing of (serverID, userID) was fetched,
// or a negative duration when nothing is cached.
func (c *UserToolCache) FreshFor(serverID, userID string) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.entries[userToolKey(serverID, userID)]; ok {
		return time.Since(el.Value.(*userToolEntry).fetchedAt)
	}
	return -1
}

// Refresh re-fetches the listing of (serverID, userID) regardless of freshness.
func (c *UserToolCache) Refresh(ctx context.Context, serverID, userID string) error {
	c.mu.Lock()
	if el, ok := c.entries[userToolKey(serverID, userID)]; ok {
		c.order.Remove(el)
		delete(c.entries, userToolKey(serverID, userID))
	}
	c.mu.Unlock()
	_, _, err := c.fetch(ctx, serverID, userID)
	return err
}

// Invalidate drops the cached listing of (serverID, userID) and notifies the
// change hook.
func (c *UserToolCache) Invalidate(serverID, userID string) {
	c.mu.Lock()
	c.gen++
	key := userToolKey(serverID, userID)
	el, ok := c.entries[key]
	if ok {
		c.order.Remove(el)
		delete(c.entries, key)
	}
	notify := c.onChange
	c.mu.Unlock()
	if ok && notify != nil {
		notify(serverID, userID)
	}
}

// InvalidateServer drops every cached listing of serverID, for every user.
func (c *UserToolCache) InvalidateServer(serverID string) {
	c.mu.Lock()
	c.gen++
	var users []string
	for key, el := range c.entries {
		e := el.Value.(*userToolEntry)
		if e.serverID != serverID {
			continue
		}
		users = append(users, e.userID)
		c.order.Remove(el)
		delete(c.entries, key)
	}
	notify := c.onChange
	c.mu.Unlock()
	if notify != nil {
		for _, userID := range users {
			notify(serverID, userID)
		}
	}
}
