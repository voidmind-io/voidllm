package admin

import (
	"context"
	"testing"

	"github.com/voidmind-io/voidllm/internal/db"
)

// A pattern entry with a price of its own gets no suggestion, so its
// deployments are not read. The handler has no database: a read would panic.
func TestServingEntry_PricedPatternReadsNoDeployments(t *testing.T) {
	t.Parallel()
	price := 1.0
	for name, m := range map[string]db.Model{
		"input":       {Name: "a-*", MatchPrefix: true, InputPricePer1M: price},
		"output":      {Name: "a-*", MatchPrefix: true, OutputPricePer1M: price},
		"cached":      {Name: "a-*", MatchPrefix: true, CachedInputPricePer1M: &price},
		"cache write": {Name: "a-*", MatchPrefix: true, CacheWritePricePer1M: &price},
		"exact":       {Name: "a"},
	} {
		if _, err := (&Handler{}).servingEntry(context.Background(), &m); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
