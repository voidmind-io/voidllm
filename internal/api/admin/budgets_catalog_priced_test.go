package admin_test

import (
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func TestBudgetStatus_CatalogPricedModels(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	models := []config.ModelConfig{
		{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: "http://localhost:1", Pricing: config.PricingConfig{InputPer1M: 1, OutputPer1M: 2}},
		{Name: "mistral-*", Match: "prefix", Provider: "mistral", BaseURL: "http://localhost:1", Pricing: config.PricingConfig{CachedInputPer1M: 0.5}},
		{Name: "local-*", Match: "prefix", Provider: "vllm", BaseURL: "http://localhost:1"},
		{Name: "mixed-*", Match: "prefix", Provider: "openai", Deployments: []config.DeploymentConfig{
			{Name: "cloud", Provider: "openai", BaseURL: "http://localhost:1"},
			{Name: "self", Provider: "vllm", BaseURL: "http://localhost:2"},
		}},
		{Name: "cloud-*", Match: "prefix", Provider: "openai", Deployments: []config.DeploymentConfig{
			{Name: "a", Provider: "openai", BaseURL: "http://localhost:1"},
			{Name: "b", Provider: "openai", BaseURL: "http://localhost:2"},
		}},
		{Name: "exact-unpriced", Provider: "anthropic", BaseURL: "http://localhost:1"},
	}
	tests := []struct {
		name         string
		currency     string
		wantUnpriced []string
		wantCatalog  []string
	}{
		{"usd", "USD", []string{"exact-unpriced", "local-*", "mixed-*"}, []string{"claude-*", "cloud-*"}},
		{"unset currency counts as usd", "", []string{"exact-unpriced", "local-*", "mixed-*"}, []string{"claude-*", "cloud-*"}},
		{"eur lists every unpriced pattern as unpriced", "EUR", []string{"claude-*", "cloud-*", "exact-unpriced", "local-*", "mixed-*"}, []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newBudgetFixture(t, "BudgetCatalogPriced"+tc.name, true, now, models)
			f.handler.Currency = tc.currency
			got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "cp", UserID: f.userB.ID}))
			if !equalStrings(got.UnpricedModels, tc.wantUnpriced) {
				t.Errorf("unpriced_models = %v, want %v", got.UnpricedModels, tc.wantUnpriced)
			}
			if got.CatalogPricedModels == nil || !equalStrings(got.CatalogPricedModels, tc.wantCatalog) {
				t.Errorf("catalog_priced_models = %v, want %v", got.CatalogPricedModels, tc.wantCatalog)
			}
			for _, name := range append(append([]string{}, got.UnpricedModels...), got.CatalogPricedModels...) {
				if name == "gpt-*" || name == "mistral-*" {
					t.Errorf("explicitly priced entry %q is listed", name)
				}
			}
		})
	}
}

func TestBudgetStatus_CatalogPricedModelsRespectAccess(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	models := []config.ModelConfig{
		{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: "http://localhost:1"},
	}
	f := newBudgetFixture(t, "BudgetCatalogPricedAccess", true, now, models)
	ac := proxy.NewModelAccessCache()
	ac.SetPatternResolver(f.handler.Registry.IsPatternEntry)
	ac.Load(map[string][]string{f.org.ID: {"claude-*"}}, nil, nil)
	f.handler.AccessCache = ac

	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "cpa", UserID: f.userB.ID}))
	if !equalStrings(got.CatalogPricedModels, []string{"claude-*"}) {
		t.Errorf("catalog_priced_models = %v, want [claude-*]", got.CatalogPricedModels)
	}
	if len(got.UnpricedModels) != 0 {
		t.Errorf("unpriced_models = %v, want none", got.UnpricedModels)
	}
}

func TestBudgetStatus_ConcreteGrantsAreCheckedAgainstServingDeployments(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	models := []config.ModelConfig{
		// The entry names openai but its deployments are self-hosted: the
		// catalog cannot price a request that lands there.
		{Name: "gpt-*", Match: "prefix", Provider: "openai", Deployments: []config.DeploymentConfig{
			{Name: "a", Provider: "vllm", BaseURL: "http://localhost:1"},
			{Name: "b", Provider: "vllm", BaseURL: "http://localhost:2"},
		}},
		{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
	}
	f := newBudgetFixture(t, "BudgetConcreteGrantDeployments", true, now, models)
	ac := proxy.NewModelAccessCache()
	ac.SetPatternResolver(f.handler.Registry.IsPatternEntry)
	ac.Load(nil, nil, map[string][]string{"cg": {"gpt-5", "claude-opus-4-5"}})
	f.handler.AccessCache = ac

	got := f.status(t, f.caller(t, auth.KeyInfo{KeyType: keygen.KeyTypeUser, Role: auth.RoleMember, ID: "cg", UserID: f.userB.ID}))
	if !equalStrings(got.UnpricedModels, []string{"gpt-5"}) {
		t.Errorf("unpriced_models = %v, want [gpt-5] (a deployment the catalog cannot price serves it)", got.UnpricedModels)
	}
}
