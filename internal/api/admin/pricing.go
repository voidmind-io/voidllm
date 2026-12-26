package admin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/money"
	"github.com/voidmind-io/voidllm/internal/pricing"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// priceEpsilon is the tolerance below which two prices are the same.
const priceEpsilon = 1e-9

// suggestionPageSize is the page size used to read all models.
const suggestionPageSize = 500

// pricingMatchResponse is a list price found for a model.
type pricingMatchResponse struct {
	// ModelID is the catalog model id that matched.
	ModelID string `json:"model_id"`
	// CanonicalID is the provider-independent model id; empty when unknown.
	CanonicalID string `json:"canonical_id"`
	// InputPricePer1M is the list price per million input tokens.
	InputPricePer1M float64 `json:"input_price_per_1m"`
	// OutputPricePer1M is the list price per million output tokens; null when not listed (embedding models).
	OutputPricePer1M *float64 `json:"output_price_per_1m"`
	// CachedInputPricePer1M is the list price per million cached-read tokens; null when not listed.
	CachedInputPricePer1M *float64 `json:"cached_input_price_per_1m"`
	// CacheWritePricePer1M is the list price per million cache-write tokens; null when not listed.
	CacheWritePricePer1M *float64 `json:"cache_write_price_per_1m"`
	// Approximate is true when the match is indirect and may not apply.
	Approximate bool `json:"approximate"`
}

// pricingLookupResponse is the body of GET /pricing/catalog/lookup.
type pricingLookupResponse struct {
	Match        pricingMatchResponse `json:"match"`
	Source       string               `json:"source"`
	SnapshotDate string               `json:"snapshot_date"`
}

// pricingInfoResponse is the body of GET /pricing/catalog/info.
type pricingInfoResponse struct {
	// Source is the origin of the price data.
	Source string `json:"source"`
	// License is the license of the price data.
	License string `json:"license"`
	// SnapshotDate is the date (YYYY-MM-DD) of the active catalog.
	SnapshotDate string `json:"snapshot_date"`
	// RefreshEnabled reports settings.pricing.catalog_refresh.
	RefreshEnabled bool `json:"refresh_enabled"`
	// LastRefreshAt is the RFC 3339 time of the last refresh attempt; null when none happened.
	LastRefreshAt *string `json:"last_refresh_at"`
	// LastRefreshErrorCode is empty when the last attempt succeeded, otherwise one of
	// network, http_status, too_large, invalid_data.
	LastRefreshErrorCode string `json:"last_refresh_error_code"`
	// Entries is the number of models in the catalog.
	Entries int `json:"entries"`
}

// suggestionCurrent holds the prices stored on a model.
type suggestionCurrent struct {
	InputPricePer1M       float64 `json:"input_price_per_1m"`
	OutputPricePer1M      float64 `json:"output_price_per_1m"`
	CachedInputPricePer1M float64 `json:"cached_input_price_per_1m"`
	CacheWritePricePer1M  float64 `json:"cache_write_price_per_1m"`
}

// suggestionList holds the suggested list prices of a model.
type suggestionList struct {
	// ModelID is the catalog model id that matched.
	ModelID         string  `json:"model_id"`
	CanonicalID     string  `json:"canonical_id"`
	InputPricePer1M float64 `json:"input_price_per_1m"`
	// The optional prices are null when the catalog does not list them.
	OutputPricePer1M      *float64 `json:"output_price_per_1m"`
	CachedInputPricePer1M *float64 `json:"cached_input_price_per_1m"`
	CacheWritePricePer1M  *float64 `json:"cache_write_price_per_1m"`
	// Approximate is true when the match is indirect and may not apply.
	Approximate bool `json:"approximate"`
}

// priceSuggestion is one model with a suggested list price.
type priceSuggestion struct {
	ModelID   string `json:"model_id"`
	ModelName string `json:"model_name"`
	Provider  string `json:"provider"`
	// Reason is "unpriced" (all four stored prices are 0) or "differs"
	// (a stored price differs from the list price).
	Reason string `json:"reason"`
	// ReadOnly is true for models defined in the YAML config, which cannot be
	// edited through the API.
	ReadOnly bool              `json:"read_only"`
	Current  suggestionCurrent `json:"current"`
	List     suggestionList    `json:"list"`
	// Pattern is true for a wildcard entry (name ending with "*") without a
	// price. It has no single list price: requests are priced from the catalog
	// by their concrete model id, and rejected while a cost limit applies when
	// the model is not in the catalog. Its List holds no prices; set a price on
	// the entry to cover models the catalog does not list.
	Pattern bool `json:"pattern"`
}

// priceSuggestionsResponse is the body of GET /pricing/suggestions.
type priceSuggestionsResponse struct {
	Data []priceSuggestion `json:"data"`
	// UnpricedCount is the number of suggestions with reason "unpriced".
	UnpricedCount int `json:"unpriced_count"`
	// DiffersCount is the number of suggestions with reason "differs".
	DiffersCount int `json:"differs_count"`
	// Currency is the currency of the stored and the list prices, always "USD".
	Currency     string `json:"currency"`
	Source       string `json:"source"`
	SnapshotDate string `json:"snapshot_date"`
}

// catalog returns the active price catalog, falling back to the embedded one
// when no manager is configured.
func (h *Handler) catalog() *pricing.Catalog {
	if h.Pricing != nil {
		return h.Pricing.Catalog()
	}
	return embeddedCatalog()
}

var (
	embeddedOnce sync.Once
	embeddedCat  *pricing.Catalog
)

// embeddedCatalog parses the embedded catalog once. It returns nil when the
// embedded file is corrupt.
func embeddedCatalog() *pricing.Catalog {
	embeddedOnce.Do(func() {
		c, err := pricing.Embedded()
		if err != nil {
			slog.Default().LogAttrs(context.Background(), slog.LevelError,
				"embedded pricing catalog could not be parsed",
				slog.String("error", err.Error()),
			)
			return
		}
		embeddedCat = c
	})
	return embeddedCat
}

var errNoCatalog = errors.New("pricing catalog unavailable")

// LookupPricing handles GET /api/v1/pricing/catalog/lookup.
//
// @Summary      Look up a suggested list price
// @Description  Returns the list price from the models.dev catalog for a provider and model name. The price is a suggestion only. Self-hosted providers never match. Requires org admin.
// @Tags         pricing
// @Produce      json
// @Param        provider          query     string  true   "Provider (openai, anthropic, gemini, vertex, bedrock, azure, mistral, deepseek, xai, groq)"
// @Param        name              query     string  false  "Model name"
// @Param        bedrock_model_id  query     string  false  "Bedrock model id (provider bedrock)"
// @Success      200               {object}  pricingLookupResponse
// @Failure      400               {object}  swaggerErrorResponse
// @Failure      401               {object}  swaggerErrorResponse
// @Failure      403               {object}  swaggerErrorResponse
// @Failure      404               {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /pricing/catalog/lookup [get]
func (h *Handler) LookupPricing(c fiber.Ctx) error {
	provider := c.Query("provider")
	name := c.Query("name")
	bedrockID := c.Query("bedrock_model_id")
	if provider == "" {
		return apierror.BadRequest(c, "provider is required")
	}
	if name == "" && bedrockID == "" {
		return apierror.BadRequest(c, "name or bedrock_model_id is required")
	}
	cat := h.catalog()
	if cat == nil {
		return apierror.InternalError(c, errNoCatalog.Error())
	}
	m, ok := cat.Lookup(provider, name, bedrockID)
	if !ok {
		return apierror.NotFound(c, "no list price available")
	}
	return c.Status(http.StatusOK).JSON(pricingLookupResponse{
		Match:        toMatchResponse(m),
		Source:       cat.Source,
		SnapshotDate: cat.SnapshotDate,
	})
}

// Limits of GET /pricing/catalog/models.
const (
	// catalogSearchDefaultLimit is the page size when limit is not given.
	catalogSearchDefaultLimit = 50
	// catalogSearchMaxLimit is the largest accepted limit.
	catalogSearchMaxLimit = 500
	// catalogSearchMaxQueryLen is the longest accepted q or type value.
	catalogSearchMaxQueryLen = 128
)

// catalogModelResponse is one model of the price catalog.
type catalogModelResponse struct {
	// ModelID is the provider's model id.
	ModelID string `json:"model_id"`
	// CanonicalID is the provider-independent model id; empty when unknown.
	CanonicalID string `json:"canonical_id"`
	// Type is the model type: chat, embedding, image, and so on.
	Type string `json:"type"`
	// ReleaseDate is the release date (YYYY-MM-DD); empty when unknown.
	ReleaseDate string `json:"release_date"`
	// InputPricePer1M is the list price per million input tokens.
	InputPricePer1M float64 `json:"input_price_per_1m"`
	// OutputPricePer1M is the list price per million output tokens; null when not listed.
	OutputPricePer1M *float64 `json:"output_price_per_1m"`
	// CachedInputPricePer1M is the list price per million cached-read tokens; null when not listed.
	CachedInputPricePer1M *float64 `json:"cached_input_price_per_1m"`
	// CacheWritePricePer1M is the list price per million cache-write tokens; null when not listed.
	CacheWritePricePer1M *float64 `json:"cache_write_price_per_1m"`
}

// catalogSearchResponse is the body of GET /pricing/catalog/models.
type catalogSearchResponse struct {
	// Data lists the matching models, newest release first.
	Data         []catalogModelResponse `json:"data"`
	Source       string                 `json:"source"`
	SnapshotDate string                 `json:"snapshot_date"`
}

// catalogSearchParams are the validated query parameters of SearchPricingCatalog.
type catalogSearchParams struct {
	provider string
	query    string
	kind     string
	limit    int
}

// parseCatalogSearch validates the query of GET /pricing/catalog/models. On
// invalid input it writes a 400 response and returns errResponseWritten.
func parseCatalogSearch(c fiber.Ctx) (catalogSearchParams, error) {
	p := catalogSearchParams{
		provider: c.Query("provider"),
		query:    strings.ToLower(strings.TrimSpace(c.Query("q"))),
		kind:     c.Query("type"),
		limit:    catalogSearchDefaultLimit,
	}
	if p.provider == "" {
		return p, responseWritten(apierror.Send(c, http.StatusBadRequest, "provider_required", "provider is required"))
	}
	if !pricing.ValidProvider(p.provider) {
		return p, responseWritten(apierror.Send(c, http.StatusBadRequest, "invalid_provider",
			"provider must be one of openai, anthropic, gemini, vertex, bedrock, azure, mistral, deepseek, xai, groq"))
	}
	if len(p.query) > catalogSearchMaxQueryLen {
		return p, responseWritten(apierror.Send(c, http.StatusBadRequest, "invalid_query", "q is too long"))
	}
	if p.kind != "" && !validCatalogType(p.kind) {
		return p, responseWritten(apierror.Send(c, http.StatusBadRequest, "invalid_type",
			"type must be a lowercase word such as chat or embedding"))
	}
	if raw := c.Query("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > catalogSearchMaxLimit {
			return p, responseWritten(apierror.Send(c, http.StatusBadRequest, "invalid_limit",
				"limit must be a number between 1 and "+strconv.Itoa(catalogSearchMaxLimit)))
		}
		p.limit = n
	}
	return p, nil
}

// validCatalogType reports whether t is a plausible model type: 1 to 32
// lowercase letters, digits, "_" or "-".
func validCatalogType(t string) bool {
	if t == "" || len(t) > 32 {
		return false
	}
	for i := 0; i < len(t); i++ {
		b := t[i]
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '_' && b != '-' {
			return false
		}
	}
	return true
}

// SearchPricingCatalog handles GET /api/v1/pricing/catalog/models.
//
// @Summary      Search the price catalog
// @Description  Lists the models of the models.dev price catalog for one provider, newest release first, to find the exact model id for a model entry. q is a case-insensitive substring of the model id, type filters by model type (chat, embedding, and so on). Prices are USD per million tokens; null means the source lists none. Requires org admin.
// @Tags         pricing
// @Produce      json
// @Param        provider  query     string  true   "Provider (openai, anthropic, gemini, vertex, bedrock, azure, mistral, deepseek, xai, groq)"
// @Param        q         query     string  false  "Case-insensitive substring of the model id"
// @Param        type      query     string  false  "Model type, for example chat or embedding"
// @Param        limit     query     int     false  "Maximum number of results (default 50, max 500)"
// @Success      200       {object}  catalogSearchResponse
// @Failure      400       {object}  swaggerErrorResponse
// @Failure      401       {object}  swaggerErrorResponse
// @Failure      403       {object}  swaggerErrorResponse
// @Failure      500       {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /pricing/catalog/models [get]
func (h *Handler) SearchPricingCatalog(c fiber.Ctx) error {
	p, err := parseCatalogSearch(c)
	if err != nil {
		return handled(err)
	}
	cat := h.catalog()
	if cat == nil {
		return apierror.InternalError(c, errNoCatalog.Error())
	}
	resp := catalogSearchResponse{
		Data:         []catalogModelResponse{},
		Source:       cat.Source,
		SnapshotDate: cat.SnapshotDate,
	}
	for _, l := range cat.Listings(p.provider) {
		if len(resp.Data) >= p.limit {
			break
		}
		if p.query != "" && !strings.Contains(strings.ToLower(l.ModelID), p.query) {
			continue
		}
		if p.kind != "" && l.Entry.Kind() != p.kind {
			continue
		}
		e := l.Entry
		resp.Data = append(resp.Data, catalogModelResponse{
			ModelID:               l.ModelID,
			CanonicalID:           e.CanonicalID,
			Type:                  e.Kind(),
			ReleaseDate:           e.ReleaseDate,
			InputPricePer1M:       e.Input,
			OutputPricePer1M:      e.Output,
			CachedInputPricePer1M: e.CachedInput,
			CacheWritePricePer1M:  e.CacheWrite,
		})
	}
	return c.Status(http.StatusOK).JSON(resp)
}

// PricingCatalogInfo handles GET /api/v1/pricing/catalog/info.
//
// @Summary      Price catalog information
// @Description  Returns the source, snapshot date and refresh state of the list price catalog. Requires org admin.
// @Tags         pricing
// @Produce      json
// @Success      200  {object}  pricingInfoResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      403  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /pricing/catalog/info [get]
func (h *Handler) PricingCatalogInfo(c fiber.Ctx) error {
	cat := h.catalog()
	if cat == nil {
		return apierror.InternalError(c, errNoCatalog.Error())
	}
	resp := pricingInfoResponse{
		Source:       cat.Source,
		License:      cat.License,
		SnapshotDate: cat.SnapshotDate,
		Entries:      cat.Entries(),
	}
	if h.Pricing != nil {
		st := h.Pricing.Status()
		resp.RefreshEnabled = st.Enabled
		resp.LastRefreshErrorCode = st.LastErrorCode
		if !st.LastRefreshAt.IsZero() {
			ts := st.LastRefreshAt.UTC().Format(time.RFC3339)
			resp.LastRefreshAt = &ts
		}
	}
	return c.Status(http.StatusOK).JSON(resp)
}

// PricingSuggestions handles GET /api/v1/pricing/suggestions.
//
// @Summary      Suggested model prices
// @Description  Lists models that have no price or whose stored price differs from the list price in the catalog. Nothing is applied automatically. YAML-sourced models are flagged read_only. Requires system admin.
// @Tags         pricing
// @Produce      json
// @Success      200  {object}  priceSuggestionsResponse
// @Failure      401  {object}  swaggerErrorResponse
// @Failure      403  {object}  swaggerErrorResponse
// @Failure      500  {object}  swaggerErrorResponse
// @Security     BearerAuth
// @Router       /pricing/suggestions [get]
func (h *Handler) PricingSuggestions(c fiber.Ctx) error {
	cat := h.catalog()
	if cat == nil {
		return apierror.InternalError(c, errNoCatalog.Error())
	}
	resp := priceSuggestionsResponse{
		Data:         []priceSuggestion{},
		Currency:     money.Currency,
		Source:       cat.Source,
		SnapshotDate: cat.SnapshotDate,
	}

	cursor := ""
	for {
		models, err := h.DB.ListModels(c.Context(), cursor, suggestionPageSize, true)
		if err != nil {
			h.Log.ErrorContext(c.Context(), "pricing suggestions: list models", slog.String("error", err.Error()))
			return apierror.InternalError(c, "failed to list models")
		}
		for i := range models {
			serving, err := h.servingEntry(c.Context(), &models[i])
			if err != nil {
				h.Log.ErrorContext(c.Context(), "pricing suggestions: list deployments", slog.String("error", err.Error()))
				return apierror.InternalError(c, "failed to list deployments")
			}
			if s, ok := suggestionFor(cat, &models[i], serving); ok {
				resp.Data = append(resp.Data, s)
				if s.Reason == "unpriced" {
					resp.UnpricedCount++
				} else {
					resp.DiffersCount++
				}
			}
		}
		if len(models) < suggestionPageSize {
			break
		}
		cursor = models[len(models)-1].ID
	}

	sort.SliceStable(resp.Data, func(i, j int) bool {
		if resp.Data[i].ModelName != resp.Data[j].ModelName {
			return resp.Data[i].ModelName < resp.Data[j].ModelName
		}
		return resp.Data[i].ModelID < resp.Data[j].ModelID
	})
	return c.Status(http.StatusOK).JSON(resp)
}

// servingEntry returns the providers that serve m, in the shape the routing
// registry holds them: the providers of its active deployments, or its own when
// it has none. Deployments are read for pattern entries only, because the
// suggestion of any other entry does not depend on them.
func (h *Handler) servingEntry(ctx context.Context, m *db.Model) (proxy.Model, error) {
	entry := proxy.Model{Name: m.Name, Provider: m.Provider, MatchPrefix: m.MatchPrefix}
	if !entry.IsPattern() {
		return entry, nil
	}
	deps, err := h.DB.ListActiveDeployments(ctx, m.ID)
	if err != nil {
		return proxy.Model{}, fmt.Errorf("list active deployments of model %s: %w", m.ID, err)
	}
	for i := range deps {
		entry.Deployments = append(entry.Deployments, proxy.Deployment{Provider: deps[i].Provider})
	}
	return entry, nil
}

// suggestionFor builds the suggestion for a stored model, if any. serving is
// the result of servingEntry for m.
func suggestionFor(cat *pricing.Catalog, m *db.Model, serving proxy.Model) (priceSuggestion, bool) {
	if serving.IsPattern() {
		if catalogServes(serving) {
			// Priced per request from the catalog, nothing to suggest.
			return priceSuggestion{}, false
		}
		return patternSuggestion(m)
	}
	match, ok := cat.Lookup(m.Provider, m.Name, m.BedrockModelID)
	if !ok {
		return priceSuggestion{}, false
	}
	cur := suggestionCurrent{
		InputPricePer1M:       m.InputPricePer1M,
		OutputPricePer1M:      m.OutputPricePer1M,
		CachedInputPricePer1M: db.Float64Value(m.CachedInputPricePer1M),
		CacheWritePricePer1M:  db.Float64Value(m.CacheWritePricePer1M),
	}
	e := match.Entry
	var reason string
	switch {
	case cur.InputPricePer1M == 0 && cur.OutputPricePer1M == 0 &&
		cur.CachedInputPricePer1M == 0 && cur.CacheWritePricePer1M == 0:
		reason = "unpriced"
	case priceDiffers(cur.InputPricePer1M, e.Input),
		presentAndDiffers(cur.OutputPricePer1M, e.Output),
		presentAndDiffers(cur.CachedInputPricePer1M, e.CachedInput),
		presentAndDiffers(cur.CacheWritePricePer1M, e.CacheWrite):
		reason = "differs"
	default:
		return priceSuggestion{}, false
	}
	return priceSuggestion{
		ModelID:   m.ID,
		ModelName: m.Name,
		Provider:  m.Provider,
		Reason:    reason,
		ReadOnly:  m.Source == "yaml",
		Current:   cur,
		List: suggestionList{
			ModelID:               match.ModelID,
			CanonicalID:           match.CanonicalID,
			InputPricePer1M:       e.Input,
			OutputPricePer1M:      e.Output,
			CachedInputPricePer1M: e.CachedInput,
			CacheWritePricePer1M:  e.CacheWrite,
			Approximate:           match.Approximate,
		},
	}, true
}

// patternSuggestion reports a pattern entry without any stored price as
// "unpriced". Pattern entries have no single list price to suggest.
func patternSuggestion(m *db.Model) (priceSuggestion, bool) {
	cur := suggestionCurrent{
		InputPricePer1M:       m.InputPricePer1M,
		OutputPricePer1M:      m.OutputPricePer1M,
		CachedInputPricePer1M: db.Float64Value(m.CachedInputPricePer1M),
		CacheWritePricePer1M:  db.Float64Value(m.CacheWritePricePer1M),
	}
	if cur.InputPricePer1M != 0 || cur.OutputPricePer1M != 0 ||
		cur.CachedInputPricePer1M != 0 || cur.CacheWritePricePer1M != 0 {
		return priceSuggestion{}, false
	}
	return priceSuggestion{
		ModelID:   m.ID,
		ModelName: m.Name,
		Provider:  m.Provider,
		Reason:    "unpriced",
		ReadOnly:  m.Source == "yaml",
		Current:   cur,
		Pattern:   true,
	}, true
}

func priceDiffers(a, b float64) bool { return math.Abs(a-b) > priceEpsilon }

// presentAndDiffers compares a stored price with a list price that may be absent.
func presentAndDiffers(current float64, list *float64) bool {
	return list != nil && priceDiffers(current, *list)
}

func toMatchResponse(m pricing.Match) pricingMatchResponse {
	return pricingMatchResponse{
		ModelID:               m.ModelID,
		CanonicalID:           m.CanonicalID,
		InputPricePer1M:       m.Entry.Input,
		OutputPricePer1M:      m.Entry.Output,
		CachedInputPricePer1M: m.Entry.CachedInput,
		CacheWritePricePer1M:  m.Entry.CacheWrite,
		Approximate:           m.Approximate,
	}
}
