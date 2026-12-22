package proxy

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// teamPolicy is the resolved policy of one team and the org it belongs to.
type teamPolicy struct {
	orgID string
	eff   *piipolicy.Effective
}

// PIIPolicyCache holds the effective PII policy of every org and team that has
// a stored policy, so the proxy resolves a request's policy without a database
// query. Effective policies are computed on Load, never per request. A key's
// org or team without a stored policy resolves to the global policy.
type PIIPolicyCache struct {
	global    piipolicy.Global
	globalEff *piipolicy.Effective

	// seq numbers the loads in the order their database reads began. A load
	// whose read began before the one that is installed read an older state
	// and is dropped.
	seq atomic.Uint64

	mu      sync.RWMutex
	applied uint64
	orgs    map[string]*piipolicy.Effective
	team    map[string]teamPolicy
}

// NewPIIPolicyCache returns a cache that resolves everything to the global
// policy until Load is called.
func NewPIIPolicyCache(global piipolicy.Global) *PIIPolicyCache {
	return &PIIPolicyCache{
		global:    global,
		globalEff: piipolicy.GlobalEffective(global),
		orgs:      make(map[string]*piipolicy.Effective),
		team:      make(map[string]teamPolicy),
	}
}

// Global returns the global policy, the floor of every effective policy.
func (c *PIIPolicyCache) Global() piipolicy.Global { return c.global }

// Load installs entries as the newest snapshot. It is for callers that already
// hold the latest state (startup, tests); reloads from the database use Reload.
func (c *PIIPolicyCache) Load(entries []piipolicy.Entry) {
	c.install(c.seq.Add(1), entries)
}

// Reload fetches the stored policies and installs them unless a reload that
// began its read later has already been installed, so a slow reader can never
// replace newer state with older state. A fetch error leaves the cache as it
// is and is returned.
func (c *PIIPolicyCache) Reload(ctx context.Context, fetch func(context.Context) ([]piipolicy.Entry, error)) error {
	seq := c.seq.Add(1)
	entries, err := fetch(ctx)
	if err != nil {
		return err
	}
	c.install(seq, entries)
	return nil
}

// install recomputes every effective policy from entries and swaps them in
// when seq is newer than the installed snapshot.
func (c *PIIPolicyCache) install(seq uint64, entries []piipolicy.Entry) {
	orgLayers := make(map[string]*piipolicy.Layer)
	for _, e := range entries {
		if e.TeamID == "" {
			layer := e.Layer
			orgLayers[e.OrgID] = &layer
		}
	}
	orgs := make(map[string]*piipolicy.Effective, len(orgLayers))
	for orgID, layer := range orgLayers {
		orgs[orgID] = piipolicy.Merge(c.global, layer, nil)
	}
	teams := make(map[string]teamPolicy)
	for _, e := range entries {
		if e.TeamID == "" {
			continue
		}
		layer := e.Layer
		teams[e.TeamID] = teamPolicy{orgID: e.OrgID, eff: piipolicy.Merge(c.global, orgLayers[e.OrgID], &layer)}
	}

	c.mu.Lock()
	if seq > c.applied {
		c.applied = seq
		c.orgs = orgs
		c.team = teams
	}
	c.mu.Unlock()
}

// Resolve returns the effective policy for a key of orgID acting for teamID
// (empty for a key without a team). When licensed is false stored policies are
// ignored and the global policy applies; they stay in the cache untouched. The
// result is shared and must not be modified.
func (c *PIIPolicyCache) Resolve(orgID, teamID string, licensed bool) *piipolicy.Effective {
	if !licensed {
		return c.globalEff
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if teamID != "" {
		if t, ok := c.team[teamID]; ok && t.orgID == orgID {
			return t.eff
		}
	}
	if eff, ok := c.orgs[orgID]; ok {
		return eff
	}
	return c.globalEff
}

// Len returns the number of cached org and team policies.
func (c *PIIPolicyCache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.orgs) + len(c.team)
}
