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

// currencyUSD is the currency of the list price catalog.
const currencyUSD = "USD"

// listPrice returns the catalog price of a concrete model id for a provider.
// Catalog prices are USD, so they are only used when the instance currency is
// USD (or unset); in any other currency only explicit prices count.
func (p *ProxyHandler) listPrice(provider, id string) (config.PricingConfig, bool) {
	if p.PriceCatalog == nil || (p.Currency != "" && p.Currency != currencyUSD) {
		return config.PricingConfig{}, false
	}
	return p.priceMemo.lookup(p.PriceCatalog.Catalog(), provider, id)
}

// servingProviders returns the providers of the deployments that can serve
// model, or its own provider when it has none.
func servingProviders(model Model) []string {
	if len(model.Deployments) == 0 {
		return []string{model.Provider}
	}
	out := make([]string, 0, len(model.Deployments))
	for _, d := range model.Deployments {
		out = append(out, d.Provider)
	}
	return out
}

// admitModelPrice determines the price of a request served by a pattern entry
// once, at admission: the explicit price of the entry, else the list price of
// the concrete id, else none. The price is stored on the returned model, and
// billing uses that captured price, so a catalog refresh while the request
// runs cannot change what it costs. model must already be narrowed to the
// deployments that can serve the endpoint. It is a no-op for exact entries.
//
// When no price is found and a cost limit applies to the caller (cost budgets
// enforced), the request is rejected with 400 model_unpriced instead of being
// counted as free. Without a cost limit it is served and records no cost.
func (p *ProxyHandler) admitModelPrice(c fiber.Ctx, keyInfo *auth.KeyInfo, model Model) (Model, error) {
	if !model.IsPattern() || hasExplicitPrice(model) {
		return model, nil
	}
	id := model.ConcreteID()
	var captured config.PricingConfig
	priced := true
	for i, provider := range servingProviders(model) {
		price, ok := p.listPrice(provider, id)
		if !ok {
			priced = false
			break
		}
		if i == 0 {
			captured = price
		}
	}
	if priced {
		model.Pricing = captured
		return model, nil
	}
	if keyInfo == nil || p.BudgetCounter == nil {
		return model, nil
	}
	if !scopeLimitsFromKeyInfo(keyInfo).HasCostLimits() || !p.costBudgetsEnforced() {
		return model, nil
	}
	if err := apierror.SendProxy(c, fiber.StatusBadRequest, "model_unpriced",
		"this model has no price; ask an admin to set one"); err != nil {
		return Model{}, err
	}
	return Model{}, errResponseSent
}
