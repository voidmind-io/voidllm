package db

import (
	"context"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestSyncYAMLModels_Fallback checks that a fallback declared in the YAML file
// reaches the database, which the registry is loaded from, and that a model
// without one keeps what is stored.
func TestSyncYAMLModels_Fallback(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	d := openMigratedDB(t)
	key := make([]byte, 32)

	// "a" names a target declared after it, "c" names one by alias.
	models := []config.ModelConfig{
		{Name: "a", Provider: "openai", Fallback: "b"},
		{Name: "b", Provider: "openai", Aliases: []string{"bee"}},
		{Name: "c", Provider: "openai", Fallback: "bee"},
	}
	check := func(step string) {
		t.Helper()
		if err := d.SyncYAMLModels(ctx, models, key); err != nil {
			t.Fatalf("%s: SyncYAMLModels: %v", step, err)
		}
		target, err := d.GetModelByName(ctx, "b")
		if err != nil {
			t.Fatalf("%s: get b: %v", step, err)
		}
		for _, name := range []string{"a", "c"} {
			m, err := d.GetModelByName(ctx, name)
			if err != nil {
				t.Fatalf("%s: get %s: %v", step, name, err)
			}
			if m.FallbackModelID == nil || *m.FallbackModelID != target.ID {
				t.Errorf("%s: fallback of %s = %v, want the id of b", step, name, m.FallbackModelID)
			}
		}
	}

	check("first start")
	check("second start")
	models[0].Fallback, models[2].Fallback = "", ""
	check("removed from yaml")
}
