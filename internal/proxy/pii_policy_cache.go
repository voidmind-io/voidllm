package proxy

import (
	"context"
	"sync"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// teamPolicy is the resolved policy of one team, the org it belongs to and
// the stored policy it was built from.
type teamPolicy struct {
	orgID string
	eff   *piipolicy.Effective
	layer piipolicy.Layer
}

// PIIPolicyCache holds the effective PII policy of every org and team that has
// a stored policy, so the proxy resolves a request's policy without a database
// query. Effective policies are computed on Load, never per request. A key's
// org or team without a stored policy resolves to the global policy.
type PIIPolicyCache struct {
	global    piipolicy.Global
	globalEff *piipolicy.Effective

	mu sync.RWMutex
	// mark is the database mark of the installed snapshot; marked is false
	// until a snapshot that carries one was installed.
	mark   piipolicy.Snapshot
	marked bool
	orgs   map[string]*piipolicy.Effective
	team   map[string]teamPolicy
	// orgLayers are the stored organization policies orgs was built from.
	orgLayers map[string]*piipolicy.Layer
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

// Load installs entries unconditionally. It is for callers that hold the
// state themselves (tests); reloads from the database use Reload.
func (c *PIIPolicyCache) Load(entries []piipolicy.Entry) {
	c.install(piipolicy.Snapshot{Entries: entries}, false)
}

// Reload reads a snapshot and installs it unless it is older than the one
// installed. The snapshot carries the database mark it was read at, so the
// order of the reads decides nothing: a slow reader that read after a commit
// still wins over a fast one that read before it. A fetch error leaves the
// cache as it is and is returned.
func (c *PIIPolicyCache) Reload(ctx context.Context, fetch func(context.Context) (piipolicy.Snapshot, error)) error {
	snap, err := fetch(ctx)
	if err != nil {
		return err
	}
	c.install(snap, true)
	return nil
}

// install recomputes every effective policy from the snapshot and swaps them
// in. A snapshot that carries a mark must not be older than the installed one.
func (c *PIIPolicyCache) install(snap piipolicy.Snapshot, marked bool) {
	entries := snap.Entries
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
		teams[e.TeamID] = teamPolicy{orgID: e.OrgID, eff: piipolicy.Merge(c.global, orgLayers[e.OrgID], &layer), layer: e.Layer}
	}

	c.mu.Lock()
	if !marked || !c.marked || snap.NotOlderThan(c.mark) {
		c.mark, c.marked = snap, marked
		c.orgs = orgs
		c.team = teams
		c.orgLayers = orgLayers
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

// PIIAppliedPolicy is one stored policy as the proxy enforces it, without its
// term lists.
type PIIAppliedPolicy struct {
	// Settings is the policy document without term lists.
	Settings piipolicy.Policy
	// Version is the policy's write counter.
	Version int
	// Effective is what applies to requests of the policy's scope, with term
	// counts only.
	Effective piipolicy.View

	// fingerprint identifies the effective policy, terms included.
	fingerprint string
}

// applied strips a layer and its effective policy of their terms.
func applied(layer piipolicy.Layer, eff *piipolicy.Effective) PIIAppliedPolicy {
	return PIIAppliedPolicy{
		Settings:    layer.Policy.Settings(),
		Version:     layer.Version,
		Effective:   eff.View(false),
		fingerprint: eff.Fingerprint(),
	}
}

// Enforcement returns the policies in force for orgID, without any term. Its
// Detectors are not set.
func (c *PIIPolicyCache) Enforcement(orgID string) PIIEnforcement {
	c.mu.RLock()
	defer c.mu.RUnlock()

	global := c.global
	stripped := c.global
	stripped.NeverMask = nil
	out := PIIEnforcement{
		Global:       stripped,
		OrgEffective: c.globalEff.View(false),
		Teams:        make(map[string]PIIAppliedPolicy),
		global:       &global,
	}
	if layer, ok := c.orgLayers[orgID]; ok {
		org := applied(*layer, c.orgs[orgID])
		out.Org, out.OrgEffective = &org, org.Effective
	}
	for teamID, t := range c.team {
		if t.orgID == orgID {
			out.Teams[teamID] = applied(t.layer, t.eff)
		}
	}
	return out
}

// Len returns the number of cached org and team policies.
func (c *PIIPolicyCache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.orgs) + len(c.team)
}
