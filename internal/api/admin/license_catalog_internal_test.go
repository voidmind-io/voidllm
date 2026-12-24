package admin

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// TestFeatureState_FallbackLookupOnlyForSystemAdmins detects the registry
// lookup by its allocations. AllocsPerRun forbids running in parallel.
func TestFeatureState_FallbackLookupOnlyForSystemAdmins(t *testing.T) {
	registry, err := proxy.NewRegistry([]config.ModelConfig{
		{Name: "a", Provider: "openai", BaseURL: "http://127.0.0.1:1", Fallback: "b"},
		{Name: "b", Provider: "openai", BaseURL: "http://127.0.0.1:1"},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	h := &Handler{Registry: registry, FallbackMaxDepth: 3}
	allocs := func(systemAdmin bool) float64 {
		return testing.AllocsPerRun(10, func() {
			h.featureState(license.FeatureFallbackChains, nil, nil, systemAdmin)
		})
	}
	if got := allocs(true); got == 0 {
		t.Error("system admin: no lookup")
	}
	if got := allocs(false); got != 0 {
		t.Errorf("other callers: %v allocations, want no lookup", got)
	}
}

// TestFeatureState_DecidesEveryCatalogEntry fails for a new catalog entry that
// has no case in featureState.
func TestFeatureState_DecidesEveryCatalogEntry(t *testing.T) {
	t.Parallel()

	h := &Handler{}
	for _, e := range license.Catalog() {
		if _, decided := h.featureState(e.ID, nil, nil, true); !decided {
			t.Errorf("%s has no case in featureState", e.ID)
		}
	}
	if _, decided := h.featureState("unknown", nil, nil, true); decided {
		t.Error("an unknown id is reported as decided")
	}
}
