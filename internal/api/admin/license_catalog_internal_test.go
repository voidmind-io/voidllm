package admin

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/license"
)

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
