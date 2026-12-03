package config_test

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestSettingsPricingCatalogRefresh(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want bool
	}{
		{name: "defaults to off", line: "", want: false},
		{name: "enabled", line: "  pricing:\n    catalog_refresh: true\n", want: true},
		{name: "disabled", line: "  pricing:\n    catalog_refresh: false\n", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeTemp(t, "voidllm.yaml", minimalValidYAML()+tc.line)
			cfg, _, err := config.Load(path)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if got := cfg.Settings.Pricing.CatalogRefresh; got != tc.want {
				t.Errorf("CatalogRefresh = %v, want %v", got, tc.want)
			}
		})
	}
}
