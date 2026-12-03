// Package pricing provides suggested list prices for models. The data comes
// from the community-maintained models.dev database (MIT license) and is
// reduced to the text token prices VoidLLM stores per model. Prices are
// suggestions only: nothing in this package changes a stored model price or
// the cost computation of the proxy.
package pricing

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"
)

// SourceName is the attribution of the price data.
const SourceName = "models.dev"

// LicenseName is the license of the price data.
const LicenseName = "MIT"

// MaxPricePer1M is the largest accepted price in USD per one million tokens.
// Larger values are treated as corrupt data.
const MaxPricePer1M = 10000.0

// maxCatalogBytes bounds the size of a serialized catalog accepted from
// the embedded file or the settings cache.
const maxCatalogBytes = 8 << 20

// Provider ids used by VoidLLM models.
const (
	ProviderOpenAI    = "openai"
	ProviderAnthropic = "anthropic"
	ProviderGemini    = "gemini"
	ProviderVertex    = "vertex"
	ProviderBedrock   = "bedrock"
	ProviderAzure     = "azure"
	ProviderMistral   = "mistral"
	ProviderDeepSeek  = "deepseek"
	ProviderXAI       = "xai"
	ProviderGroq      = "groq"
)

// ErrInvalidCatalog is returned when catalog data fails validation.
var ErrInvalidCatalog = errors.New("invalid pricing catalog")

// providerSources maps a VoidLLM provider to its models.dev provider id.
var providerSources = map[string]string{
	ProviderOpenAI:    "openai",
	ProviderAnthropic: "anthropic",
	ProviderGemini:    "google",
	ProviderVertex:    "google-vertex",
	ProviderBedrock:   "amazon-bedrock",
	ProviderAzure:     "azure",
	ProviderMistral:   "mistral",
	ProviderDeepSeek:  "deepseek",
	ProviderXAI:       "xai",
	ProviderGroq:      "groq",
}

// SourceProviders returns the VoidLLM provider ids that are part of the
// catalog together with their models.dev provider ids. The returned map is a
// copy.
func SourceProviders() map[string]string {
	out := make(map[string]string, len(providerSources))
	for k, v := range providerSources {
		out[k] = v
	}
	return out
}

// Entry is the list price of one catalog model in USD per one million tokens.
type Entry struct {
	// Input is the price of regular prompt tokens.
	Input float64 `json:"input"`
	// Output is the price of completion tokens.
	Output float64 `json:"output"`
	// CachedInput is the price of cached-read prompt tokens. Zero means the
	// source lists none.
	CachedInput float64 `json:"cached_input,omitempty"`
	// CacheWrite is the price of cache-write prompt tokens (5 minute tier).
	// Zero means the source lists none.
	CacheWrite float64 `json:"cache_write,omitempty"`
	// CanonicalID is the provider-independent model id, for example
	// "anthropic/claude-opus-4-7". It may be empty.
	CanonicalID string `json:"canonical_id,omitempty"`
}

// Catalog is an immutable set of list prices. It is safe for concurrent use
// once built by Parse; callers must not modify its fields.
type Catalog struct {
	// Source names the origin of the data.
	Source string `json:"source"`
	// License is the license of the data.
	License string `json:"license"`
	// SnapshotDate is the UTC date (YYYY-MM-DD) the data was taken.
	SnapshotDate string `json:"snapshot_date"`
	// Hashes holds the models.dev content hash per models.dev provider id
	// that the entries were built from. It lets a refresh skip unchanged
	// providers.
	Hashes map[string]string `json:"hashes,omitempty"`
	// Providers maps a VoidLLM provider to its entries by model id.
	Providers map[string]map[string]Entry `json:"providers"`

	byCanonical map[string]map[string]string
}

//go:embed catalog.json
var embeddedJSON []byte

// Embedded returns the catalog compiled into the binary. A corrupt embedded
// file is reported as an error.
func Embedded() (*Catalog, error) {
	c, err := Parse(embeddedJSON)
	if err != nil {
		return nil, fmt.Errorf("embedded catalog: %w", err)
	}
	return c, nil
}

// Parse decodes and validates a serialized catalog and builds its lookup
// indexes.
func Parse(data []byte) (*Catalog, error) {
	if len(data) > maxCatalogBytes {
		return nil, fmt.Errorf("%w: too large", ErrInvalidCatalog)
	}
	var c Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidCatalog, err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	c.buildIndex()
	return &c, nil
}

// New builds a validated catalog from entries.
func New(snapshotDate string, hashes map[string]string, providers map[string]map[string]Entry) (*Catalog, error) {
	c := &Catalog{
		Source:       SourceName,
		License:      LicenseName,
		SnapshotDate: snapshotDate,
		Hashes:       hashes,
		Providers:    providers,
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	c.buildIndex()
	return c, nil
}

// Validate reports whether the catalog is well formed: a known source, a
// parsable snapshot date, known providers, and finite, non-negative prices
// not above MaxPricePer1M.
func (c *Catalog) Validate() error {
	if c.Source != SourceName {
		return fmt.Errorf("%w: unexpected source", ErrInvalidCatalog)
	}
	if _, err := time.Parse(time.DateOnly, c.SnapshotDate); err != nil {
		return fmt.Errorf("%w: snapshot date", ErrInvalidCatalog)
	}
	if len(c.Providers) == 0 {
		return fmt.Errorf("%w: no providers", ErrInvalidCatalog)
	}
	for provider, models := range c.Providers {
		if _, ok := providerSources[provider]; !ok {
			return fmt.Errorf("%w: unknown provider %q", ErrInvalidCatalog, provider)
		}
		for id, e := range models {
			if id == "" {
				return fmt.Errorf("%w: empty model id in %s", ErrInvalidCatalog, provider)
			}
			if err := e.validate(); err != nil {
				return fmt.Errorf("%w: %s/%s: %v", ErrInvalidCatalog, provider, id, err)
			}
		}
	}
	return nil
}

func (e Entry) validate() error {
	for _, p := range []float64{e.Input, e.Output, e.CachedInput, e.CacheWrite} {
		if math.IsNaN(p) || math.IsInf(p, 0) || p < 0 || p > MaxPricePer1M {
			return errors.New("price out of range")
		}
	}
	return nil
}

// Entries returns the total number of model entries across all providers.
func (c *Catalog) Entries() int {
	n := 0
	for _, m := range c.Providers {
		n += len(m)
	}
	return n
}

// ProviderCounts returns the number of entries per VoidLLM provider.
func (c *Catalog) ProviderCounts() map[string]int {
	out := make(map[string]int, len(c.Providers))
	for p, m := range c.Providers {
		out[p] = len(m)
	}
	return out
}

// Marshal serializes the catalog deterministically (encoding/json sorts map
// keys) with indentation off to keep the file small.
func (c *Catalog) Marshal() ([]byte, error) {
	data, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("marshal catalog: %w", err)
	}
	return data, nil
}

// buildIndex builds the canonical id index. For equal canonical ids the
// shortest model id wins (the variant without a regional prefix), ties are
// broken lexicographically, which keeps lookups deterministic.
func (c *Catalog) buildIndex() {
	c.byCanonical = make(map[string]map[string]string, len(c.Providers))
	for provider, models := range c.Providers {
		ids := make([]string, 0, len(models))
		for id := range models {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		idx := make(map[string]string)
		for _, id := range ids {
			cid := models[id].CanonicalID
			if cid == "" {
				continue
			}
			if cur, exists := idx[cid]; !exists || len(id) < len(cur) {
				idx[cid] = id
			}
		}
		c.byCanonical[provider] = idx
	}
}
