package pricing

import (
	"regexp"
	"strings"
)

// Match is a list price found for a model.
type Match struct {
	// ModelID is the catalog model id that matched.
	ModelID string
	// CanonicalID is the provider-independent id, possibly empty.
	CanonicalID string
	// Entry holds the list prices.
	Entry Entry
	// Approximate is true when the match is indirect and the price may not
	// apply to the caller's model (Azure).
	Approximate bool
}

// bedrockRegionPrefixes are the geography prefixes of Bedrock inference
// profile ids.
var bedrockRegionPrefixes = []string{
	"us-gov.", "global.", "apac.", "us.", "eu.", "au.", "jp.", "ca.", "in.",
}

// bedrockVersionSuffix matches the "-v1:0" style revision suffix of a Bedrock
// model id.
var bedrockVersionSuffix = regexp.MustCompile(`-v\d+(:\d+)?$`)

// Lookup finds the list price for a model of the given VoidLLM provider.
// name is the model name; bedrockModelID is only used for provider "bedrock"
// and takes precedence over name. Self-hosted providers (vllm, ollama,
// custom) and unknown providers never match.
func (c *Catalog) Lookup(provider, name, bedrockModelID string) (Match, bool) {
	if c == nil {
		return Match{}, false
	}
	name = strings.TrimSpace(name)
	switch provider {
	case ProviderOpenAI, ProviderAnthropic, ProviderGemini, ProviderMistral,
		ProviderDeepSeek, ProviderXAI, ProviderGroq:
		return c.exact(provider, name, false)
	case ProviderVertex:
		if m, ok := c.exact(provider, name, false); ok {
			return m, true
		}
		if name == "" || strings.Contains(name, "@") {
			return Match{}, false
		}
		return c.exact(provider, name+"@default", false)
	case ProviderBedrock:
		return c.bedrock(name, strings.TrimSpace(bedrockModelID))
	case ProviderAzure:
		return c.exact(ProviderOpenAI, name, true)
	default:
		return Match{}, false
	}
}

func (c *Catalog) exact(provider, id string, approximate bool) (Match, bool) {
	if id == "" {
		return Match{}, false
	}
	e, ok := c.Providers[provider][id]
	if !ok {
		return Match{}, false
	}
	return Match{ModelID: id, CanonicalID: e.CanonicalID, Entry: e, Approximate: approximate}, true
}

func (c *Catalog) bedrock(name, bedrockModelID string) (Match, bool) {
	id := bedrockModelID
	if id == "" {
		id = name
	}
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	if id == "" {
		return Match{}, false
	}
	if m, ok := c.exact(ProviderBedrock, id, false); ok {
		return m, true
	}
	stripped := id
	for _, p := range bedrockRegionPrefixes {
		if strings.HasPrefix(stripped, p) {
			stripped = strings.TrimPrefix(stripped, p)
			break
		}
	}
	if stripped != id {
		if m, ok := c.exact(ProviderBedrock, stripped, false); ok {
			return m, true
		}
	}
	canonical := bedrockVersionSuffix.ReplaceAllString(stripped, "")
	if i := strings.Index(canonical, "."); i > 0 {
		canonical = canonical[:i] + "/" + canonical[i+1:]
	}
	if mid, ok := c.byCanonical[ProviderBedrock][canonical]; ok {
		return c.exact(ProviderBedrock, mid, false)
	}
	return Match{}, false
}
