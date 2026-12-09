package proxy

import (
	"sort"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/pricing"
)

// modelEntry is the OpenAI-compatible representation of a single model as
// returned by GET /v1/models.
type modelEntry struct {
	ID      string   `json:"id"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	OwnedBy string   `json:"owned_by"`
	Aliases []string `json:"aliases,omitempty"`
}

// modelsResponse is the top-level envelope for the GET /v1/models response,
// matching the OpenAI models list format.
type modelsResponse struct {
	Object string       `json:"object"`
	Data   []modelEntry `json:"data"`
}

// ModelsHandler handles GET /v1/models and returns the models the caller is
// permitted to access in an OpenAI-compatible list format.
// Sensitive fields (APIKey, BaseURL) are never included in the response.
// When AccessCache is set, each model is filtered through the in-memory
// org/team/key access control allowlists. Models that fail the access check
// are excluded (fail-closed).
//
// A pattern entry such as "claude-*" is not listed itself. It is replaced by
// the concrete chat model ids the price catalog knows for its provider and
// prefix (embedding ids for embedding entries), each of which must pass the
// access check. Entries of providers without catalog ids list nothing; concrete
// ids granted one by one are still listed. The result is sorted by id and has
// no duplicates.
func (p *ProxyHandler) ModelsHandler(c fiber.Ctx) error {
	allModels := p.Registry.ListInfo()
	keyInfo := auth.KeyInfoFromCtx(c)

	allowed := func(id, entry string) bool {
		return p.AccessCache == nil || keyInfo == nil ||
			p.AccessCache.Check(keyInfo.OrgID, keyInfo.TeamID, keyInfo.ID, id, entry)
	}

	var catalog *pricing.Catalog
	if p.PriceCatalog != nil {
		catalog = p.PriceCatalog.Catalog()
	}

	expanded := p.Registry.ExpandAll(catalog)
	data := make([]modelEntry, 0, len(allModels))
	seen := make(map[string]bool, len(allModels))
	add := func(e modelEntry) {
		if seen[e.ID] {
			return
		}
		seen[e.ID] = true
		data = append(data, e)
	}
	for _, m := range allModels {
		if m.Pattern {
			for _, x := range expanded[m.Name] {
				if keyInfo != nil && p.AliasCache.Shadows(keyInfo.OrgID, keyInfo.TeamID, x.ID) {
					continue
				}
				if allowed(x.ID, m.Name) {
					add(modelEntry{ID: x.ID, Object: "model", Created: releaseUnix(x.ReleaseDate), OwnedBy: "voidllm"})
				}
			}
			continue
		}
		if allowed(m.Name, m.Name) {
			add(modelEntry{ID: m.Name, Object: "model", OwnedBy: "voidllm", Aliases: m.Aliases})
		}
	}
	// Concrete ids granted one by one that a pattern entry serves are listed
	// as items of their own.
	if keyInfo != nil {
		for _, g := range ConcreteGrants(p.Registry, p.AccessCache, p.AliasCache, keyInfo.OrgID, keyInfo.TeamID, keyInfo.ID) {
			add(modelEntry{ID: g.ConcreteID(), Object: "model", OwnedBy: "voidllm"})
		}
	}
	sort.Slice(data, func(i, j int) bool { return data[i].ID < data[j].ID })

	return c.JSON(modelsResponse{Object: "list", Data: data})
}

// releaseUnix converts a YYYY-MM-DD release date to a Unix timestamp. It
// returns 0 for an empty or malformed date.
func releaseUnix(date string) int64 {
	t, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return 0
	}
	return t.Unix()
}
