package pricing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
)

// shard is the subset of a models.dev v2 provider file that the reduction
// reads. Unknown fields are ignored.
type shard struct {
	Models map[string]shardModel `json:"models"`
}

type shardModel struct {
	CanonicalID string `json:"canonical_id"`
	Type        string `json:"type"`
	ReleaseDate string `json:"release_date"`
	Cost        struct {
		Text *shardText `json:"text"`
	} `json:"cost"`
}

type shardText struct {
	Input  *shardInput  `json:"input"`
	Output *shardOutput `json:"output"`
}

type shardInput struct {
	Price *float64 `json:"price"`
	Unit  string   `json:"unit"`
	Cache *struct {
		Read  *float64        `json:"read"`
		Write json.RawMessage `json:"write"`
	} `json:"cache"`
}

type shardOutput struct {
	Price *float64 `json:"price"`
	Unit  string   `json:"unit"`
}

// ReduceShard reduces a models.dev v2 provider file to catalog entries keyed
// by the provider's model id. Only text token prices are kept: entries
// without them, with a non-token unit, with invalid prices, or free of charge
// are dropped, as are non-embedding entries without an output price. Prices
// the source does not list stay absent. Tiers, overrides and multipliers are
// ignored. The cache write price is the 5 minute tier, else the 1 hour tier.
func ReduceShard(data []byte) (map[string]Entry, error) {
	var s shard
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&s); err != nil {
		return nil, fmt.Errorf("decode shard: %w", err)
	}
	out := make(map[string]Entry, len(s.Models))
	for id, m := range s.Models {
		t := m.Cost.Text
		if id == "" || t == nil || t.Input == nil || t.Input.Price == nil || t.Input.Unit != "" {
			continue
		}
		e := Entry{
			Input:       *t.Input.Price,
			CanonicalID: m.CanonicalID,
			Type:        storedType(m.Type),
			ReleaseDate: storedReleaseDate(m.ReleaseDate),
		}
		if t.Output != nil && t.Output.Unit != "" {
			continue
		}
		if t.Output != nil && t.Output.Price != nil {
			v := *t.Output.Price
			e.Output = &v
		} else if m.Type != "embedding" {
			continue
		}
		if c := t.Input.Cache; c != nil {
			e.CachedInput = positive(c.Read)
			e.CacheWrite = positive(cacheWritePrice(c.Write))
		}
		if e.validate() != nil || (e.Input == 0 && e.OutputOrZero() == 0) {
			continue
		}
		out[id] = e
	}
	return out, nil
}

// storedType returns the model type to store: empty for chat models and for
// types that are not a plain lowercase word, so remote data cannot inject
// arbitrary text into the catalog.
func storedType(t string) string {
	if t == "" || t == KindChat || len(t) > 32 {
		return ""
	}
	for i := 0; i < len(t); i++ {
		if (t[i] < 'a' || t[i] > 'z') && t[i] != '_' && t[i] != '-' {
			return ""
		}
	}
	return t
}

// storedReleaseDate returns d when it is a YYYY-MM-DD date, else empty.
func storedReleaseDate(d string) string {
	if _, err := time.Parse(time.DateOnly, d); err != nil {
		return ""
	}
	return d
}

func positive(p *float64) *float64 {
	if p == nil || *p <= 0 {
		return nil
	}
	return p
}

// cacheWritePrice reads a cache write price that is either a plain number or
// an object of per-duration prices. Each tier is decoded on its own so a
// malformed tier does not hide the others; 5m is preferred over 1h.
func cacheWritePrice(raw json.RawMessage) *float64 {
	if len(raw) == 0 {
		return nil
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		return &n
	}
	var tiers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tiers); err != nil {
		return nil
	}
	for _, name := range []string{"5m", "1h"} {
		var v float64
		if r, ok := tiers[name]; ok && json.Unmarshal(r, &v) == nil && v > 0 {
			return &v
		}
	}
	return nil
}
