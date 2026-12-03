package pricing

import (
	"strings"
	"testing"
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
		{"anthropic", "claude-opus-4-7", Entry{Input: 5, Output: 25, CachedInput: 0.5, CacheWrite: 6.25}, true},
		{"openai", "gpt-5.5", Entry{Input: 5, Output: 30, CachedInput: 0.5}, true},
		{"openai", "tts-1", Entry{}, false},
		{"google-vertex", "text-embedding-005", Entry{}, false},
		{"amazon-bedrock", "amazon.nova-2-multimodal-embeddings-v1:0", Entry{Input: 0.135, CanonicalID: "amazon/nova-2-multimodal-embeddings"}, true},
		{"amazon-bedrock", "anthropic.claude-opus-4-7", Entry{Input: 5.5, Output: 27.5, CachedInput: 0.55, CacheWrite: 6.875, CanonicalID: "anthropic/claude-opus-4-7"}, true},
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
			if ok && e != tt.want {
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
	 "negative":{"cost":{"text":{"input":{"price":-1},"output":{"price":2}}}},
	 "huge":{"cost":{"text":{"input":{"price":1},"output":{"price":1000000}}}},
	 "free":{"cost":{"text":{"input":{"price":0},"output":{"price":0}}}},
	 "no-text":{"cost":{"image":{"price":1}}},
	 "per-unit-out":{"cost":{"text":{"input":{"price":1},"output":{"price":1,"unit":"second"}}}},
	 "tiered":{"cost":{"text":{"input":{"price":1,"overrides":[{"when":{}}]},"output":{"price":3,"overrides":[]}}}}
	}}`
	got, err := ReduceShard([]byte(doc))
	if err != nil {
		t.Fatalf("ReduceShard: %v", err)
	}
	want := map[string]Entry{
		"tier-only-30m": {Input: 1, Output: 2, CachedInput: 0.1},
		"write-number":  {Input: 1, Output: 2, CachedInput: 0.1, CacheWrite: 1.25},
		"write-tiers":   {Input: 1, Output: 2, CacheWrite: 1.5},
		"tiered":        {Input: 1, Output: 3},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d entries %v, want %d", len(got), got, len(want))
	}
	for id, w := range want {
		if got[id] != w {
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
	good := map[string]map[string]Entry{ProviderOpenAI: {"m": {Input: 1, Output: 2}}}
	tests := []struct {
		name string
		date string
		prov map[string]map[string]Entry
		ok   bool
	}{
		{"valid", "2026-12-01", good, true},
		{"bad date", "yesterday", good, false},
		{"empty", "2026-12-01", map[string]map[string]Entry{}, false},
		{"unknown provider", "2026-12-01", map[string]map[string]Entry{"vllm": {"m": {Input: 1}}}, false},
		{"negative", "2026-12-01", map[string]map[string]Entry{ProviderOpenAI: {"m": {Input: -1}}}, false},
		{"over cap", "2026-12-01", map[string]map[string]Entry{ProviderOpenAI: {"m": {Output: MaxPricePer1M + 1}}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := New(tt.date, nil, tt.prov)
			if (err == nil) != tt.ok {
				t.Fatalf("err = %v, want ok=%v", err, tt.ok)
			}
		})
	}
	if _, err := Parse([]byte(`{"source":"models.dev","snapshot_date":"2026-12-01","providers":{"openai":{"m":{"input":1e999}}}}`)); err == nil {
		t.Fatal("expected error for out-of-range number")
	}
	if _, err := Parse([]byte(strings.Repeat(" ", maxCatalogBytes+1))); err == nil {
		t.Fatal("expected error for oversized catalog")
	}
}
