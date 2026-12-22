package proxy

import "github.com/voidmind-io/voidllm/internal/pricing"

// ConcreteGrants returns the concrete model ids that the org, team and key
// allowlists of a caller grant explicitly and that a pattern entry serves
// (and no exact entry or alias does), sorted by name. Each is paired with the
// pattern entry that serves it. Ids that fail the access check at any level
// are left out, as are ids that a scoped alias of the caller resolves to
// another model (aliases may be nil). It returns nil when reg or access is nil.
func ConcreteGrants(reg *Registry, access *ModelAccessCache, aliases *AliasCache, orgID, teamID, keyID string) []Model {
	if reg == nil || access == nil {
		return nil
	}
	var out []Model
	for _, name := range access.ExplicitNames(orgID, teamID, keyID) {
		if _, configured := reg.ResolveConfigured(name); configured {
			continue
		}
		if aliases.Shadows(orgID, teamID, name) {
			continue
		}
		m, err := reg.Resolve(name)
		if err != nil || !m.IsPattern() {
			continue
		}
		if access.Check(orgID, teamID, keyID, m.ConcreteID(), m.Name) {
			out = append(out, m)
		}
	}
	return out
}

// AvailableModel is one entry of the model list a caller may use.
type AvailableModel struct {
	// Name is the registry entry name, or the concrete id for a concrete grant.
	Name string `json:"name"`
	// Type is the model type, "chat" when unset.
	Type string `json:"type"`
	// Pattern is true for a wildcard entry such as "claude-*": any model id
	// starting with the text before the "*" is served by it.
	Pattern bool `json:"pattern"`
	// Examples lists concrete model ids that a pattern entry serves, taken
	// from the price catalog and filtered by the caller's access, newest
	// release first. Ids listed as an item of their own are left out. Only set
	// on pattern entries that have any.
	Examples []string `json:"examples,omitempty"`
}

// ListAvailableModels returns the models the org, team and key scope may use:
// every accessible registry entry with its accessible pattern examples,
// followed by the concrete ids granted one by one. An id listed as an item of
// its own does not repeat in a pattern's examples. Ids that a scoped alias of
// the caller resolves to another model are left out, since a request for them
// would not reach the listed model (aliases may be nil). A nil access cache
// allows everything.
func ListAvailableModels(reg *Registry, access *ModelAccessCache, aliases *AliasCache, catalog *pricing.Catalog, orgID, teamID, keyID string) []AvailableModel {
	if reg == nil {
		return []AvailableModel{}
	}
	models := availableEntries(reg, access, aliases, orgID, teamID, keyID)

	// Entries listed by their own name are not repeated as examples.
	listed := make(map[string]struct{}, len(models))
	for _, m := range models {
		listed[m.Name] = struct{}{}
	}
	expanded := reg.ExpandAll(catalog)
	for i := range models {
		if !models[i].Pattern {
			continue
		}
		for _, x := range expanded[models[i].Name] {
			if _, ok := listed[x.ID]; ok {
				continue
			}
			if aliases.Shadows(orgID, teamID, x.ID) {
				continue
			}
			if access == nil || access.Check(orgID, teamID, keyID, x.ID, models[i].Name) {
				models[i].Examples = append(models[i].Examples, x.ID)
			}
		}
	}
	return models
}

// availableEntries is ListAvailableModels without the pattern examples, for
// callers that need the models but not the catalog expansion. reg must not be
// nil.
func availableEntries(reg *Registry, access *ModelAccessCache, aliases *AliasCache, orgID, teamID, keyID string) []AvailableModel {
	grants := ConcreteGrants(reg, access, aliases, orgID, teamID, keyID)
	allModels := reg.ListInfo()
	models := make([]AvailableModel, 0, len(allModels)+len(grants))
	for _, m := range allModels {
		if access != nil && !access.Check(orgID, teamID, keyID, m.Name, m.Name) {
			continue
		}
		models = append(models, AvailableModel{Name: m.Name, Type: typeOrChat(m.Type), Pattern: m.Pattern})
	}
	for _, g := range grants {
		models = append(models, AvailableModel{Name: g.ConcreteID(), Type: typeOrChat(g.Type)})
	}
	return models
}

// typeOrChat returns t, or "chat" when t is empty.
func typeOrChat(t string) string {
	if t == "" {
		return "chat"
	}
	return t
}
