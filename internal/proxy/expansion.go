package proxy

import (
	"sort"
	"strings"

	"github.com/voidmind-io/voidllm/internal/modelpattern"
	"github.com/voidmind-io/voidllm/internal/pricing"
)

// ExpandedModel is a concrete model id that a pattern entry serves, taken
// from the price catalog.
type ExpandedModel struct {
	// ID is the concrete model id, for example "claude-opus-5-5".
	ID string
	// ReleaseDate is the catalog release date (YYYY-MM-DD); empty when unknown.
	ReleaseDate string
}

// UpstreamModelSource supplies the model ids that the upstream provider of a
// pattern entry reports for the entry's configured credentials. It is fed in
// the background and never contacts a provider itself when asked.
type UpstreamModelSource interface {
	// IDs returns the ids last reported for the pattern entry. ok is false
	// when no list has been fetched successfully yet (or the provider has no
	// model list), in which case the catalog is used instead.
	IDs(entry string) (ids []string, ok bool)
	// Version changes whenever any list changes.
	Version() uint64
}

// expansionCache holds the expanded ids of every pattern entry for one
// catalog snapshot, one registry version and one upstream list version.
type expansionCache struct {
	catalog  *pricing.Catalog
	version  uint64
	upstream uint64
	byName   map[string][]ExpandedModel
}

// SetUpstreamModels sets the source of upstream model lists that
// ExpandPattern prefers over the catalog. Call it before the registry serves
// requests.
func (r *Registry) SetUpstreamModels(src UpstreamModelSource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.upstream = src
	r.version++
}

// Version returns the change counter of the model set. It increases with
// every added, replaced or removed entry.
func (r *Registry) Version() uint64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.version
}

// catalogKind maps a registry model type to the catalog kind its pattern
// entries expand to. ok is false for types the catalog has no ids for.
func catalogKind(modelType string) (kind string, ok bool) {
	switch modelType {
	case "", "chat", "completion":
		return pricing.KindChat, true
	case "embedding":
		return pricing.KindEmbedding, true
	default:
		return "", false
	}
}

// servingProvider returns the provider that serves a pattern entry. A pattern
// entry with deployments is only served when all use the same provider.
func servingProvider(m *Model) string {
	if len(m.Deployments) > 0 {
		return m.Deployments[0].Provider
	}
	return m.Provider
}

// ExpandPattern returns the concrete ids the pattern entry name serves. The
// source of truth is the model list the entry's provider reports for the
// configured credentials (see SetUpstreamModels), filtered by the entry's
// prefix; ids the catalog knows with another type than the entry's are left
// out. Only while no upstream list exists yet, the catalog models of the
// entry's provider with that prefix and type are used. The ids are sorted
// newest catalog release first, then by id. Ids that an exact entry or
// alias answers, and ids that a longer pattern entry serves instead, are left
// out, as are ids a client could not request. The result is empty for exact
// entries, for providers that report no model list and have no catalog ids
// (vllm, ollama, custom before their first successful list). The result must
// not be modified.
//
// Expansions are cached per catalog snapshot and registry version, so a
// request does not scan the catalog.
func (r *Registry) ExpandPattern(cat *pricing.Catalog, name string) []ExpandedModel {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var upstreamVersion uint64
	if r.upstream != nil {
		upstreamVersion = r.upstream.Version()
	}
	r.expMu.Lock()
	defer r.expMu.Unlock()
	if r.exp == nil || r.exp.catalog != cat || r.exp.version != r.version || r.exp.upstream != upstreamVersion {
		r.exp = &expansionCache{
			catalog:  cat,
			version:  r.version,
			upstream: upstreamVersion,
			byName:   r.expandAllLocked(cat),
		}
	}
	return r.exp.byName[name]
}

// expandAllLocked expands every servable pattern entry. It must be called
// with r.mu held for reading.
func (r *Registry) expandAllLocked(cat *pricing.Catalog) map[string][]ExpandedModel {
	out := make(map[string][]ExpandedModel, len(r.patterns))
	for _, name := range r.patterns {
		m := r.models[name]
		kind, ok := catalogKind(m.Type)
		if !ok {
			continue
		}
		prefix := strings.TrimSuffix(name, modelpattern.Wildcard)
		provider := servingProvider(m)
		var candidates []pricing.Listing
		if ids, listed := r.upstreamIDs(name); listed {
			candidates = upstreamCandidates(cat, provider, prefix, kind, ids)
		} else {
			candidates = cat.ServedIDs(provider, prefix, kind)
		}
		var ids []ExpandedModel
		for _, l := range candidates {
			if !modelpattern.ValidID(l.ModelID) {
				continue
			}
			if _, exact := r.models[l.ModelID]; exact {
				continue
			}
			if _, alias := r.aliases[l.ModelID]; alias {
				continue
			}
			if longest, found := modelpattern.Longest(r.patterns, l.ModelID); !found || longest != name {
				continue
			}
			ids = append(ids, ExpandedModel{ID: l.ModelID, ReleaseDate: l.Entry.ReleaseDate})
		}
		out[name] = ids
	}
	return out
}

// upstreamIDs returns the upstream list of a pattern entry, if there is one.
func (r *Registry) upstreamIDs(name string) ([]string, bool) {
	if r.upstream == nil {
		return nil, false
	}
	return r.upstream.IDs(name)
}

// upstreamCandidates turns an upstream id list into sorted listings: only ids
// with the prefix, without the ones the catalog knows with a different type,
// newest catalog release first, then by id.
func upstreamCandidates(cat *pricing.Catalog, provider, prefix, kind string, ids []string) []pricing.Listing {
	out := make([]pricing.Listing, 0, len(ids))
	for _, id := range ids {
		if !strings.HasPrefix(id, prefix) {
			continue
		}
		var entry pricing.Entry
		if match, found := cat.Lookup(provider, id, ""); found {
			entry = match.Entry
			if entry.Kind() != kind {
				continue
			}
		}
		out = append(out, pricing.Listing{ModelID: id, Entry: entry})
	}
	sort.Slice(out, func(i, j int) bool { return pricing.NewerFirst(out[i], out[j]) })
	return out
}
