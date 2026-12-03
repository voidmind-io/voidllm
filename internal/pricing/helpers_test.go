package pricing

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var fixtureTime = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

func fp(v float64) *float64 { return &v }

// fixtureShards maps a models.dev provider id to its trimmed fixture shard.
func fixtureShards(t *testing.T) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte)
	for _, src := range providerSources {
		data, err := os.ReadFile(filepath.Join("testdata", src+".json"))
		if err != nil {
			t.Fatalf("read fixture %s: %v", src, err)
		}
		out[src] = data
	}
	return out
}

// fixtureCatalog reduces the fixture shards into a catalog.
func fixtureCatalog(t *testing.T) *Catalog {
	t.Helper()
	providers := make(map[string]map[string]Entry)
	hashes := make(map[string]string)
	shards := fixtureShards(t)
	for vl, src := range providerSources {
		entries, err := ReduceShard(shards[src])
		if err != nil {
			t.Fatalf("reduce %s: %v", src, err)
		}
		providers[vl] = entries
		hashes[src] = "h-" + src
	}
	c, err := New(fixtureTime, hashes, providers)
	if err != nil {
		t.Fatalf("new catalog: %v", err)
	}
	return c
}
