package pricing

import (
	"sort"
	"strings"
)

// Listing is one catalog model of a provider.
type Listing struct {
	// ModelID is the provider's model id.
	ModelID string
	// Entry holds the prices and metadata.
	Entry Entry
}

// ValidProvider reports whether provider is a VoidLLM provider the catalog
// has prices for.
func ValidProvider(provider string) bool {
	_, ok := providerSources[provider]
	return ok
}

// Listings returns the catalog models of a VoidLLM provider, newest release
// first, then by model id. Models without a release date come last. It
// returns nil for a provider the catalog does not know. The result is a new
// slice.
func (c *Catalog) Listings(provider string) []Listing {
	if c == nil {
		return nil
	}
	models := c.Providers[provider]
	out := make([]Listing, 0, len(models))
	for id, e := range models {
		out = append(out, Listing{ModelID: id, Entry: e})
	}
	sort.Slice(out, func(i, j int) bool { return NewerFirst(out[i], out[j]) })
	return out
}

// ServedIDs returns the catalog model ids of the given kind that start with
// prefix and that a pattern entry of the VoidLLM provider can serve, newest
// release first, then by id. For vertex the Gemini API ids are included, as
// in Lookup. Self-hosted and unknown providers have none. The result is a new
// slice.
func (c *Catalog) ServedIDs(provider, prefix, kind string) []Listing {
	if c == nil {
		return nil
	}
	sources := []string{provider}
	if provider == ProviderVertex {
		sources = append(sources, ProviderGemini)
	}
	seen := make(map[string]bool)
	var out []Listing
	for _, src := range sources {
		for _, l := range c.Listings(src) {
			if seen[l.ModelID] || !strings.HasPrefix(l.ModelID, prefix) || l.Entry.Kind() != kind {
				continue
			}
			seen[l.ModelID] = true
			out = append(out, l)
		}
	}
	if len(sources) > 1 {
		sort.SliceStable(out, func(i, j int) bool { return NewerFirst(out[i], out[j]) })
	}
	return out
}

// NewerFirst reports whether listing a sorts before b: release date
// descending, undated last, then by model id.
func NewerFirst(a, b Listing) bool {
	if a.Entry.ReleaseDate != b.Entry.ReleaseDate {
		if a.Entry.ReleaseDate == "" || b.Entry.ReleaseDate == "" {
			return a.Entry.ReleaseDate != ""
		}
		return a.Entry.ReleaseDate > b.Entry.ReleaseDate
	}
	return a.ModelID < b.ModelID
}
