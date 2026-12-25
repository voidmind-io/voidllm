package proxy

import (
	"context"
	"log/slog"
	"slices"
	"sync"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// teamPolicy is the resolved policy of one team, the org it belongs to and
// the stored policy it was built from.
type teamPolicy struct {
	orgID string
	eff   *piipolicy.Effective
	layer piipolicy.Layer
	// row is the stored row of the team policy.
	row PIIStored
}

// PIIStored identifies the state of one stored policy row.
type PIIStored struct {
	// ID is the id of the row.
	ID string
	// Version is its write counter.
	Version int
	// Unreadable is set when the row cannot be read.
	Unreadable bool
}

// PIIPolicyCache holds the effective PII policy of every org and team that has
// a stored policy, so the proxy resolves a request's policy without a database
// query. Effective policies are computed on Load, never per request. A key's
// org or team without a stored policy resolves to the global policy. Stored
// policies apply whatever the license says; only writing them is licensed.
type PIIPolicyCache struct {
	// Log receives a line for every stored policy that cannot be read. Set it
	// before the first load; nil means slog.Default().
	Log *slog.Logger

	global    piipolicy.Global
	globalEff *piipolicy.Effective

	mu sync.RWMutex
	// mark is the database mark of the installed snapshot; marked is false
	// until a snapshot that carries one was installed.
	mark   piipolicy.Snapshot
	marked bool
	orgs   map[string]*piipolicy.Effective
	team   map[string]teamPolicy
	// orgLayers are the stored organization policies orgs was built from. An
	// organization whose policy cannot be read has none.
	orgLayers map[string]*piipolicy.Layer
	// orgRows are the stored rows of the organization policies.
	orgRows map[string]PIIStored
	// unreadable holds the ids of the rows that could not be read.
	unreadable []string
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
// A policy that cannot be read refuses its own scope; an organization policy
// also covers the teams of the organization.
func (c *PIIPolicyCache) install(snap piipolicy.Snapshot, marked bool) {
	entries := snap.Entries
	orgs := make(map[string]*piipolicy.Effective)
	orgLayers := make(map[string]*piipolicy.Layer)
	orgRows := make(map[string]PIIStored)
	var unreadable []piipolicy.Entry
	for _, e := range entries {
		if e.Unreadable {
			unreadable = append(unreadable, e)
		}
		if e.TeamID != "" {
			continue
		}
		orgRows[e.OrgID] = PIIStored{ID: e.ID, Version: e.Version, Unreadable: e.Unreadable}
		if e.Unreadable {
			orgs[e.OrgID] = piipolicy.Refused(piipolicy.ScopeOrg)
			continue
		}
		layer := e.Layer
		orgLayers[e.OrgID] = &layer
		orgs[e.OrgID] = piipolicy.Merge(c.global, &layer, nil)
	}
	teams := make(map[string]teamPolicy)
	for _, e := range entries {
		if e.TeamID == "" {
			continue
		}
		t := teamPolicy{orgID: e.OrgID, layer: e.Layer, row: PIIStored{ID: e.ID, Version: e.Version, Unreadable: e.Unreadable}}
		orgEff := orgs[e.OrgID]
		switch {
		case orgEff != nil && orgEff.Unreadable:
			t.eff = orgEff
		case e.Unreadable:
			t.eff = piipolicy.Refused(piipolicy.ScopeTeam)
		default:
			layer := e.Layer
			t.eff = piipolicy.Merge(c.global, orgLayers[e.OrgID], &layer)
		}
		teams[e.TeamID] = t
	}
	ids := make([]string, len(unreadable))
	for i, e := range unreadable {
		ids[i] = e.ID
	}

	c.mu.Lock()
	var report []piipolicy.Entry
	if !marked || !c.marked || snap.NotOlderThan(c.mark) {
		// Every reload reads the same rows again, so only new ones are logged.
		for _, e := range unreadable {
			if !slices.Contains(c.unreadable, e.ID) {
				report = append(report, e)
			}
		}
		c.mark, c.marked = snap, marked
		c.orgs = orgs
		c.team = teams
		c.orgLayers = orgLayers
		c.orgRows = orgRows
		c.unreadable = ids
	}
	c.mu.Unlock()

	log := c.Log
	if log == nil {
		log = slog.Default()
	}
	for _, e := range report {
		log.LogAttrs(context.Background(), slog.LevelError,
			"stored PII policy cannot be read, requests of its scope that need the filter are refused",
			slog.String("policy_id", e.ID), slog.String("org_id", e.OrgID), slog.String("team_id", e.TeamID))
	}
}

// Resolve returns the effective policy for a key of orgID acting for teamID
// (empty for a key without a team). The result is shared and must not be
// modified.
func (c *PIIPolicyCache) Resolve(orgID, teamID string) *piipolicy.Effective {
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

// Enforces reports whether the cache holds exactly the given stored rows: org
// as the policy of orgID and, when teamID is not empty, team as the policy of
// that team. A nil row means none is stored. It is false while this instance
// has not loaded the stored state.
func (c *PIIPolicyCache) Enforces(orgID, teamID string, org, team *PIIStored) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cached, ok := c.orgRows[orgID]
	if ok != (org != nil) || (ok && cached != *org) {
		return false
	}
	if teamID == "" {
		return true
	}
	t, ok := c.team[teamID]
	ok = ok && t.orgID == orgID
	return ok == (team != nil) && (!ok || t.row == *team)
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
	if eff, ok := c.orgs[orgID]; ok && eff.Unreadable {
		out.OrgUnreadable = true
		return out
	}
	if layer, ok := c.orgLayers[orgID]; ok {
		org := applied(*layer, c.orgs[orgID])
		out.Org, out.OrgEffective = &org, org.Effective
	}
	for teamID, t := range c.team {
		switch {
		case t.orgID != orgID:
		case t.row.Unreadable:
			out.UnreadableTeams = append(out.UnreadableTeams, teamID)
		default:
			out.Teams[teamID] = applied(t.layer, t.eff)
		}
	}
	slices.Sort(out.UnreadableTeams)
	return out
}

// Len returns the number of cached org and team policies.
func (c *PIIPolicyCache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.orgs) + len(c.team)
}
