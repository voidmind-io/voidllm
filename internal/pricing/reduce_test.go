package pricing

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestReduceShard_Fixtures(t *testing.T) {
	t.Parallel()
	shards := fixtureShards(t)

	tests := []struct {
		src     string
		id      string
		want    Entry
		present bool
	}{
		{"anthropic", "claude-opus-4-7", Entry{Input: 5, Output: fp(25), CachedInput: fp(0.5), CacheWrite: fp(6.25)}, true},
		{"openai", "gpt-5.5", Entry{Input: 5, Output: fp(30), CachedInput: fp(0.5)}, true},
		{"openai", "tts-1", Entry{}, false},
		{"google-vertex", "text-embedding-005", Entry{}, false},
		{"amazon-bedrock", "amazon.nova-2-multimodal-embeddings-v1:0", Entry{Input: 0.135, CanonicalID: "amazon/nova-2-multimodal-embeddings", Type: "embedding"}, true},
		{"amazon-bedrock", "anthropic.claude-opus-4-7", Entry{Input: 5.5, Output: fp(27.5), CachedInput: fp(0.55), CacheWrite: fp(6.875), CanonicalID: "anthropic/claude-opus-4-7"}, true},
		{"openai", "gpt-5.6-sol", Entry{Input: 5, Output: fp(30), CachedInput: fp(0.5), CanonicalID: "openai/gpt-5.6-sol"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.src+"/"+tt.id, func(t *testing.T) {
			t.Parallel()
			got, err := ReduceShard(shards[tt.src])
			if err != nil {
				t.Fatalf("ReduceShard: %v", err)
			}
			e, ok := got[tt.id]
			if ok != tt.present {
				t.Fatalf("present = %v, want %v", ok, tt.present)
			}
			if ok && !reflect.DeepEqual(e, tt.want) {
				t.Fatalf("entry = %+v, want %+v", e, tt.want)
			}
		})
	}
}

func TestReduceShard_Rules(t *testing.T) {
	t.Parallel()
	const doc = `{"models":{
	 "tier-only-30m":{"cost":{"text":{"input":{"price":1,"cache":{"read":0.1,"write":{"30m":2}}},"output":{"price":2}}}},
	 "write-number":{"cost":{"text":{"input":{"price":1,"cache":{"read":0.1,"write":1.25}},"output":{"price":2}}}},
	 "write-tiers":{"cost":{"text":{"input":{"price":1,"cache":{"write":{"5m":1.5,"1h":2}}},"output":{"price":2}}}},
	 "write-1h-only":{"cost":{"text":{"input":{"price":1,"cache":{"write":{"1h":2}}},"output":{"price":2}}}},
	 "write-bad-5m":{"cost":{"text":{"input":{"price":1,"cache":{"write":{"5m":"x","1h":2}}},"output":{"price":2}}}},
	 "write-zero-5m":{"cost":{"text":{"input":{"price":1,"cache":{"write":{"5m":0,"1h":2}}},"output":{"price":2}}}},
	 "write-null-5m":{"cost":{"text":{"input":{"price":1,"cache":{"write":{"5m":null,"1h":3}}},"output":{"price":2}}}},
	 "zero-cache":{"cost":{"text":{"input":{"price":1,"cache":{"read":0,"write":0}},"output":{"price":2}}}},
	 "negative":{"cost":{"text":{"input":{"price":-1},"output":{"price":2}}}},
	 "huge":{"cost":{"text":{"input":{"price":1},"output":{"price":1000000}}}},
	 "free":{"cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
	 "no-text":{"cost":{"image":{"price":1}}},
	 "per-unit-out":{"cost":{"text":{"input":{"price":1},"output":{"price":1,"unit":"second"}}}},
	 "no-output-chat":{"type":"chat","cost":{"text":{"input":{"price":1}}}},
	 "no-output-image":{"type":"image","cost":{"text":{"input":{"price":1}}}},
	 "embedding":{"type":"embedding","cost":{"text":{"input":{"price":0.1}}}},
	 "tiered":{"cost":{"text":{"input":{"price":1,"overrides":[{"when":{}}]},"output":{"price":3,"overrides":[]}}}}
	}}`
	got, err := ReduceShard([]byte(doc))
	if err != nil {
		t.Fatalf("ReduceShard: %v", err)
	}
	want := map[string]Entry{
		"tier-only-30m": {Input: 1, Output: fp(2), CachedInput: fp(0.1)},
		"write-number":  {Input: 1, Output: fp(2), CachedInput: fp(0.1), CacheWrite: fp(1.25)},
		"write-tiers":   {Input: 1, Output: fp(2), CacheWrite: fp(1.5)},
		"write-1h-only": {Input: 1, Output: fp(2), CacheWrite: fp(2)},
		"write-bad-5m":  {Input: 1, Output: fp(2), CacheWrite: fp(2)},
		"write-zero-5m": {Input: 1, Output: fp(2), CacheWrite: fp(2)},
		"write-null-5m": {Input: 1, Output: fp(2), CacheWrite: fp(3)},
		"zero-cache":    {Input: 1, Output: fp(2)},
		"embedding":     {Input: 0.1, Type: "embedding"},
		"tiered":        {Input: 1, Output: fp(3)},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries %v, want %d", len(got), got, len(want))
	}
	for id, w := range want {
		if !reflect.DeepEqual(got[id], w) {
			t.Errorf("%s = %+v, want %+v", id, got[id], w)
		}
	}
}

func TestReduceShard_InvalidJSON(t *testing.T) {
	t.Parallel()
	if _, err := ReduceShard([]byte("{nope")); err == nil {
		t.Fatal("expected error")
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	full := func(mut func(map[string]map[string]Entry)) map[string]map[string]Entry {
		p := make(map[string]map[string]Entry)
		for vl := range providerSources {
			p[vl] = map[string]Entry{"m": {Input: 1, Output: fp(2)}}
		}
		if mut != nil {
			mut(p)
		}
		return p
	}
	tests := []struct {
		name string
		prov map[string]map[string]Entry
		ok   bool
	}{
		{"valid", full(nil), true},
		{"missing provider", full(func(p map[string]map[string]Entry) { delete(p, ProviderGroq) }), false},
		{"empty provider", full(func(p map[string]map[string]Entry) { p[ProviderGroq] = nil }), false},
		{"unknown provider", full(func(p map[string]map[string]Entry) { p["vllm"] = map[string]Entry{"m": {Input: 1}} }), false},
		{"negative", full(func(p map[string]map[string]Entry) { p[ProviderOpenAI]["m"] = Entry{Input: -1} }), false},
		{"negative cache", full(func(p map[string]map[string]Entry) { p[ProviderOpenAI]["m"] = Entry{Input: 1, CachedInput: fp(-1)} }), false},
		{"over cap", full(func(p map[string]map[string]Entry) { p[ProviderOpenAI]["m"] = Entry{Output: fp(MaxPricePer1M + 1)} }), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := New(fixtureTime, nil, tt.prov)
			if (err == nil) != tt.ok {
				t.Fatalf("err = %v, want ok=%v", err, tt.ok)
			}
		})
	}
	if c, err := New(fixtureTime.Add(36*time.Hour), nil, full(nil)); err != nil || c.SnapshotDate != "2026-12-02" || c.FetchedAt != "2026-12-02T21:30:00Z" {
		t.Errorf("dates = %v %v", c, err)
	}
	if _, err := Parse([]byte(`{"source":"models.dev","snapshot_date":"2026-12-01","providers":{"openai":{"m":{"input":1e999}}}}`)); err == nil {
		t.Fatal("expected error for out-of-range number")
	}
	if _, err := Parse([]byte(strings.Repeat(" ", maxCatalogBytes+1))); err == nil {
		t.Fatal("expected error for oversized catalog")
	}
}
