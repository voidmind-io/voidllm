package proxy

import (
	"maps"
	"slices"
	"sort"
	"sync"

	"github.com/voidmind-io/voidllm/internal/modelpattern"
)

// ModelAccessCache is a concurrency-safe in-memory store of org/team/key model
// allowlists. It is the authoritative source for model access decisions on the
// hot path — no database queries are made during a proxy request.
//
// A nil map entry for a given ID means that scope is unconfigured, which is
// semantically equivalent to "all models allowed at this level". A non-nil but
// empty map means the allowlist was explicitly set to empty (same result).
// A non-nil, non-empty map means only the listed models are allowed.
type ModelAccessCache struct {
	mu        sync.RWMutex
	orgAllow  map[string]modelSet // orgID  → set of allowed model names
	teamAllow map[string]modelSet // teamID → set of allowed model names
	keyAllow  map[string]modelSet // keyID  → set of allowed model names
	// isPattern reports whether a name is a registered pattern entry. Only
	// those names in an allowlist grant every id they match; a name that merely
	// ends with "*" is an exact name. Nil means no name is a pattern.
	isPattern func(name string) bool
}

// SetPatternResolver sets the function that tells pattern entry names from
// exact names in allowlists, normally Registry.IsPatternEntry. It must be
// called before the cache serves requests.
func (c *ModelAccessCache) SetPatternResolver(isPattern func(name string) bool) {
	c.mu.Lock()
	c.isPattern = isPattern
	c.mu.Unlock()
}

// NewModelAccessCache returns an empty, ready-to-use ModelAccessCache.
func NewModelAccessCache() *ModelAccessCache {
	return &ModelAccessCache{
		orgAllow:  make(map[string]modelSet),
		teamAllow: make(map[string]modelSet),
		keyAllow:  make(map[string]modelSet),
	}
}

// Load atomically replaces all cached allowlists with the provided data.
// The maps passed in are the raw string-slice form returned by
// DB.LoadAllModelAccess: a nil or empty slice means "unconfigured".
// Load is safe to call from any goroutine but must not be called concurrently
// with itself.
func (c *ModelAccessCache) Load(
	orgAccess map[string][]string,
	teamAccess map[string][]string,
	keyAccess map[string][]string,
) {
	org := toModelSets(orgAccess)
	team := toModelSets(teamAccess)
	key := toModelSets(keyAccess)

	c.mu.Lock()
	c.orgAllow = org
	c.teamAllow = team
	c.keyAllow = key
	c.mu.Unlock()
}

// Check reports whether a model is accessible given the org, team, and key
// identifiers. The most-restrictive-wins rule is applied: org → team → key.
// A scope that has no entry (or an empty allowlist) is treated as unconfigured
// and passes all models through at that level. teamID may be empty for keys
// that are not scoped to a team.
//
// concrete is the model id the request resolved to and entryName is the name
// of the registry entry that serves it (the pattern for a pattern entry; both
// are equal for an exact entry). At each level the model is allowed when the
// allowlist contains the concrete id, the entry name, or a pattern name that
// matches the concrete id.
func (c *ModelAccessCache) Check(orgID, teamID, keyID, concrete, entryName string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if orgSet, ok := c.orgAllow[orgID]; ok && len(orgSet) > 0 {
		if !orgSet.allows(concrete, entryName, c.isPattern) {
			return false
		}
	}

	if teamID != "" {
		if teamSet, ok := c.teamAllow[teamID]; ok && len(teamSet) > 0 {
			if !teamSet.allows(concrete, entryName, c.isPattern) {
				return false
			}
		}
	}

	if keySet, ok := c.keyAllow[keyID]; ok && len(keySet) > 0 {
		if !keySet.allows(concrete, entryName, c.isPattern) {
			return false
		}
	}

	return true
}

// coversPattern reports whether the organization's allowlist grants ids that
// the pattern entry name can serve: it lists the entry itself or a broader
// pattern entry.
func (c *ModelAccessCache) coversPattern(orgID, name string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	set := c.orgAllow[orgID]
	if len(set) == 0 {
		return true
	}
	if c.isPattern == nil {
		return set[name]
	}
	return modelpattern.Covered(slices.Collect(maps.Keys(set)), name, c.isPattern)
}

// Len returns the total number of scoped allowlist entries across org, team,
// and key dimensions. It acquires a read lock so it is safe to call
// concurrently with Load and Check.
func (c *ModelAccessCache) Len() int {
	c.mu.RLock()
	n := len(c.orgAllow) + len(c.teamAllow) + len(c.keyAllow)
	c.mu.RUnlock()
	return n
}

// toModelSets converts a map of string slices into a map of allowlist sets. IDs
// whose slices are nil or empty are stored as nil entries so that Check can
// distinguish between "unconfigured" and "explicitly empty allowlist" — both
// are treated identically (pass-through), but storing nil avoids allocating an
// empty set per unconfigured entity.
func toModelSets(in map[string][]string) map[string]modelSet {
	out := make(map[string]modelSet, len(in))
	for id, names := range in {
		if len(names) == 0 {
			out[id] = nil
			continue
		}
		set := make(modelSet, len(names))
		for _, n := range names {
			set[n] = true
		}
		out[id] = set
	}
	return out
}

// modelSet is an allowlist of model names. Names ending with "*" are pattern
// names that grant every model id they match.
type modelSet map[string]bool

// allows reports whether the set grants the concrete id served through the
// entry named entryName.
func (s modelSet) allows(concrete, entryName string, isPattern func(string) bool) bool {
	if s[concrete] || s[entryName] {
		return true
	}
	if isPattern == nil {
		return false
	}
	for name := range s {
		if modelpattern.IsPattern(name) && isPattern(name) && modelpattern.Grants(name, concrete) {
			return true
		}
	}
	return false
}

// ExplicitNames returns the names listed in the org, team and key allowlists
// of a caller that are not wildcard names, without duplicates. They are the
// candidates for concrete model ids that were granted one by one.
func (c *ModelAccessCache) ExplicitNames(orgID, teamID, keyID string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()

	seen := make(map[string]struct{})
	var out []string
	add := func(set modelSet) {
		for name := range set {
			if _, dup := seen[name]; dup || modelpattern.ContainsWildcard(name) {
				continue
			}
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	add(c.orgAllow[orgID])
	if teamID != "" {
		add(c.teamAllow[teamID])
	}
	add(c.keyAllow[keyID])
	sort.Strings(out)
	return out
}

// toSetMap converts a map of string slices into a map of string sets (bool
// maps). IDs whose slices are nil or empty are stored as nil entries, which
// the MCP access cache treats as unconfigured.
func toSetMap(in map[string][]string) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(in))
	for id, names := range in {
		if len(names) == 0 {
			out[id] = nil
			continue
		}
		set := make(map[string]bool, len(names))
		for _, n := range names {
			set[n] = true
		}
		out[id] = set
	}
	return out
}
