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
	// IDs returns the ids last reported for the pattern entry m, as fetched
	// with m's current provider, base URL and credentials. ok is false when
	// no such list has been fetched successfully (or the provider has no
	// model list), in which case the catalog is used instead.
	IDs(m *Model) (ids []string, ok bool)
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

// expansionSnapshot is a copy of the registry state an expansion is built
// from, so building does not hold the registry lock.
type expansionSnapshot struct {
	version  uint64
	upstream UpstreamModelSource
	patterns []string
	// entries are the pattern entries by name.
	entries map[string]Model
	// exact are the names of all entries, pattern or not.
	exact   map[string]struct{}
	aliases map[string]struct{}
}

// snapshotForExpansion copies the state expansion needs under the read lock.
func (r *Registry) snapshotForExpansion() expansionSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()
	snap := expansionSnapshot{
		version:  r.version,
		upstream: r.upstream,
		patterns: append([]string(nil), r.patterns...),
		entries:  make(map[string]Model, len(r.patterns)),
		exact:    make(map[string]struct{}, len(r.models)),
		aliases:  make(map[string]struct{}, len(r.aliases)),
	}
	for _, name := range r.patterns {
		snap.entries[name] = *r.models[name]
	}
	for name := range r.models {
		snap.exact[name] = struct{}{}
	}
	for alias := range r.aliases {
		snap.aliases[alias] = struct{}{}
	}
	return snap
}

// ExpandPattern returns the concrete ids the pattern entry name serves. See
// ExpandAll. The result must not be modified.
func (r *Registry) ExpandPattern(cat *pricing.Catalog, name string) []ExpandedModel {
	return r.ExpandAll(cat)[name]
}

// ExpandAll returns the concrete ids every servable pattern entry serves, by
// entry name. The source of truth is the model list the entry's provider
// reports for the configured credentials (see SetUpstreamModels), filtered by
// the entry's prefix; ids the catalog knows with another type than the
// entry's are left out. Only while no upstream list exists yet for the entry's
// current configuration, the catalog models of the entry's provider with that
// prefix and type are used. The ids are sorted newest catalog release first,
// then by id. Ids that an exact entry or alias answers, and ids that a longer
// pattern entry serves instead, are left out, as are ids a client could not
// request. Exact entries, and providers that report no model list and have no
// catalog ids (vllm, ollama, custom before their first successful list), have
// no ids. The result and its slices must not be modified.
//
// Expansions are cached per catalog snapshot, registry version and upstream
// list version, so a request does not scan the catalog. Readers share a read
// lock; a rebuild runs on a copy of the registry state without holding the
// registry lock.
func (r *Registry) ExpandAll(cat *pricing.Catalog) map[string][]ExpandedModel {
	r.mu.RLock()
	version, src := r.version, r.upstream
	r.mu.RUnlock()
	var upstreamVersion uint64
	if src != nil {
		upstreamVersion = src.Version()
	}

	r.expMu.RLock()
	if c := r.exp; c != nil && c.catalog == cat && c.version == version && c.upstream == upstreamVersion {
		byName := c.byName
		r.expMu.RUnlock()
		return byName
	}
	r.expMu.RUnlock()

	r.expMu.Lock()
	defer r.expMu.Unlock()
	if c := r.exp; c != nil && c.catalog == cat && c.version == version && c.upstream == upstreamVersion {
		return c.byName
	}
	snap := r.snapshotForExpansion()
	if snap.version != version {
		// The registry changed after the key was read; key the cache by the
		// state that is actually expanded.
		version = snap.version
	}
	r.exp = &expansionCache{
		catalog:  cat,
		version:  version,
		upstream: upstreamVersion,
		byName:   expandSnapshot(cat, snap),
	}
	return r.exp.byName
}

// expandSnapshot expands every servable pattern entry of snap.
func expandSnapshot(cat *pricing.Catalog, snap expansionSnapshot) map[string][]ExpandedModel {
	out := make(map[string][]ExpandedModel, len(snap.patterns))
	for _, name := range snap.patterns {
		m := snap.entries[name]
		kind, ok := catalogKind(m.Type)
		if !ok {
			continue
		}
		prefix := strings.TrimSuffix(name, modelpattern.Wildcard)
		provider := servingProvider(&m)
		var candidates []pricing.Listing
		if ids, listed := upstreamIDs(snap.upstream, &m); listed {
			candidates = upstreamCandidates(cat, provider, prefix, kind, ids)
		} else {
			candidates = cat.ServedIDs(provider, prefix, kind)
		}
		var ids []ExpandedModel
		for _, l := range candidates {
			if !modelpattern.ValidID(l.ModelID) {
				continue
			}
			if _, exact := snap.exact[l.ModelID]; exact {
				continue
			}
			if _, alias := snap.aliases[l.ModelID]; alias {
				continue
			}
			if longest, found := modelpattern.Longest(snap.patterns, l.ModelID); !found || longest != name {
				continue
			}
			ids = append(ids, ExpandedModel{ID: l.ModelID, ReleaseDate: l.Entry.ReleaseDate})
		}
		out[name] = ids
	}
	return out
}

// upstreamIDs returns the upstream list of a pattern entry, if there is one.
func upstreamIDs(src UpstreamModelSource, m *Model) ([]string, bool) {
	if src == nil {
		return nil, false
	}
	return src.IDs(m)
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
		_, untyped := untypedListProviders[provider]
		match, found := cat.Lookup(provider, id, "")
		if found {
			entry = match.Entry
		}
		switch {
		case found && entry.Type != "":
			if entry.Kind() != kind {
				continue
			}
		case untyped:
			// The catalog stores a type only for non-chat models, so an entry
			// without one says nothing; classify by name.
			if !nameMatchesKind(id, kind) {
				continue
			}
		case found && entry.Kind() != kind:
			continue
		}
		out = append(out, pricing.Listing{ModelID: id, Entry: entry})
	}
	sort.Slice(out, func(i, j int) bool { return pricing.NewerFirst(out[i], out[j]) })
	return out
}

// untypedListProviders are the providers whose model lists carry no type
// information, so ids the catalog does not know are classified by name.
var untypedListProviders = map[string]struct{}{
	"openai": {}, "anthropic": {}, "vllm": {}, "ollama": {}, "custom": {},
}

// nonChatTokens is a heuristic for providers whose model lists carry no type
// (see untypedListProviders). An id is treated as non-chat when one of its
// dash, dot or underscore separated tokens equals one of these words, or when
// it contains "dall-e". Ids with a codex or search token stay chat. The
// explicit catalog type always wins over this list; a catalog entry without a
// type (chat is the default) does not.
var nonChatTokens = map[string]struct{}{
	"tts": {}, "transcribe": {}, "audio": {}, "realtime": {}, "image": {},
	"whisper": {}, "embedding": {}, "embeddings": {}, "embed": {},
	"moderation": {}, "translate": {},
}

// embeddingTokens are the tokens of nonChatTokens that mark an embedding model.
var embeddingTokens = map[string]struct{}{"embedding": {}, "embeddings": {}, "embed": {}}

// nameMatchesKind reports whether id, which the catalog does not know, fits
// the catalog kind by the name heuristic of nonChatTokens. Kinds other than
// chat and embedding are not filtered.
func nameMatchesKind(id, kind string) bool {
	lower := strings.ToLower(id)
	tokens := strings.FieldsFunc(lower, func(r rune) bool { return r == '-' || r == '.' || r == '_' })
	nonChat, embedding, keep := strings.Contains(lower, "dall-e"), false, false
	for _, t := range tokens {
		if _, ok := nonChatTokens[t]; ok {
			nonChat = true
		}
		if _, ok := embeddingTokens[t]; ok {
			embedding = true
		}
		if t == "codex" || t == "search" {
			keep = true
		}
	}
	switch kind {
	case pricing.KindChat:
		return keep || !nonChat
	case pricing.KindEmbedding:
		return embedding
	default:
		return true
	}
}
