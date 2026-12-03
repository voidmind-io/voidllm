package proxy

import (
	"sync"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pricing"
)

// PriceCatalogSource supplies the list-price catalog used to price requests
// served by pattern entries without an explicit price. It is satisfied by
// *pricing.Manager.
type PriceCatalogSource interface {
	// Catalog returns the current catalog. It may return nil.
	Catalog() *pricing.Catalog
}

// maxPriceMemoEntries bounds the number of memoized catalog lookups. Concrete
// ids come from clients, so the memo is cleared when it fills up instead of
// growing without limit.
const maxPriceMemoEntries = 512

// priceMemoKey identifies one catalog lookup.
type priceMemoKey struct {
	provider string
	id       string
}

// priceMemoValue is the memoized result of one catalog lookup.
type priceMemoValue struct {
	price config.PricingConfig
	ok    bool
}

// priceMemo caches catalog lookups per catalog snapshot. It is safe for
// concurrent use.
type priceMemo struct {
	mu      sync.Mutex
	catalog *pricing.Catalog
	entries map[priceMemoKey]priceMemoValue
}

// lookup returns the list price of id for the provider from catalog, using the
// memo. The memo is reset when the catalog snapshot changes.
func (m *priceMemo) lookup(catalog *pricing.Catalog, provider, id string) (config.PricingConfig, bool) {
	if catalog == nil {
		return config.PricingConfig{}, false
	}
	key := priceMemoKey{provider: provider, id: id}
	m.mu.Lock()
	if m.catalog != catalog || m.entries == nil {
		m.catalog = catalog
		m.entries = make(map[priceMemoKey]priceMemoValue)
	}
	if v, hit := m.entries[key]; hit {
		m.mu.Unlock()
		return v.price, v.ok
	}
	m.mu.Unlock()

	var v priceMemoValue
	if match, found := catalog.Lookup(provider, id, ""); found {
		v = priceMemoValue{
			price: config.PricingConfig{
				InputPer1M:       match.Entry.Input,
				OutputPer1M:      match.Entry.OutputOrZero(),
				CachedInputPer1M: match.Entry.CachedInputOrZero(),
				CacheWritePer1M:  match.Entry.CacheWriteOrZero(),
			},
			ok: true,
		}
	}

	m.mu.Lock()
	if m.catalog == catalog {
		if len(m.entries) >= maxPriceMemoEntries {
			m.entries = make(map[priceMemoKey]priceMemoValue)
		}
		m.entries[key] = v
	}
	m.mu.Unlock()
	return v.price, v.ok
}

// hasExplicitPrice reports whether the model carries a price of its own.
func hasExplicitPrice(m Model) bool {
	pr := m.Pricing
	return pr.InputPer1M > 0 || pr.OutputPer1M > 0 || pr.CachedInputPer1M > 0 || pr.CacheWritePer1M > 0
}

// effectivePricing returns the price used to cost a request served by model.
// An explicit price on the entry wins; a pattern entry without one is priced
// from the list-price catalog by the concrete model id. The bool reports
// whether a price was found.
func (p *ProxyHandler) effectivePricing(model Model) (config.PricingConfig, bool) {
	if hasExplicitPrice(model) {
		return model.Pricing, true
	}
	if !model.IsPattern() || p.PriceCatalog == nil {
		return model.Pricing, false
	}
	return p.priceMemo.lookup(p.PriceCatalog.Catalog(), model.Provider, model.ConcreteID())
}

// patternPriced reports whether every provider that can serve the pattern
// entry has a price for the concrete id.
func (p *ProxyHandler) patternPriced(model Model) bool {
	if hasExplicitPrice(model) {
		return true
	}
	if p.PriceCatalog == nil {
		return false
	}
	catalog := p.PriceCatalog.Catalog()
	id := model.ConcreteID()
	if len(model.Deployments) == 0 {
		_, ok := p.priceMemo.lookup(catalog, model.Provider, id)
		return ok
	}
	for _, d := range model.Deployments {
		if _, ok := p.priceMemo.lookup(catalog, d.Provider, id); !ok {
			return false
		}
	}
	return true
}

// requireModelPrice rejects a request with 400 model_unpriced when it would be
// served by a pattern entry whose concrete model has no price while a cost
// budget applies to the caller. Counting such a request as free would let it
// bypass the budget, so it fails closed. It is a no-op for exact entries, for
// requests without cost limits, and while cost budgets are not enforced.
func (p *ProxyHandler) requireModelPrice(c fiber.Ctx, keyInfo *auth.KeyInfo, model Model) error {
	if keyInfo == nil || !model.IsPattern() || p.BudgetCounter == nil {
		return nil
	}
	if !scopeLimitsFromKeyInfo(keyInfo).HasCostLimits() || !p.costBudgetsEnforced() {
		return nil
	}
	if p.patternPriced(model) {
		return nil
	}
	if err := apierror.SendProxy(c, fiber.StatusBadRequest, "model_unpriced",
		"this model has no price; ask an admin to set one"); err != nil {
		return err
	}
	return errResponseSent
}
