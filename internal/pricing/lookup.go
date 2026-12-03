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
	// apply to the caller's model: another provider's price, another region
	// or another revision.
	Approximate bool
}

// BedrockRegionPrefixes are the geography prefixes of Bedrock inference
// profile ids that the lookup knows. Longer prefixes come first.
var BedrockRegionPrefixes = []string{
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
		return c.vertex(name)
	case ProviderBedrock:
		return c.bedrock(name, strings.TrimSpace(bedrockModelID))
	case ProviderAzure:
		return c.azure(name)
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

// vertex tries the name, then name@default, then the Gemini API entry of the
// same name (approximate: the price can differ between the two services).
func (c *Catalog) vertex(name string) (Match, bool) {
	if m, ok := c.exact(ProviderVertex, name, false); ok {
		return m, true
	}
	if name == "" {
		return Match{}, false
	}
	if !strings.Contains(name, "@") {
		if m, ok := c.exact(ProviderVertex, name+"@default", false); ok {
			return m, true
		}
	}
	return c.exact(ProviderGemini, name, true)
}

// azure tries the Azure entry of the name, then the OpenAI entry by name or
// canonical id (approximate).
func (c *Catalog) azure(name string) (Match, bool) {
	if m, ok := c.exact(ProviderAzure, name, false); ok {
		return m, true
	}
	if name == "" {
		return Match{}, false
	}
	if m, ok := c.exact(ProviderOpenAI, name, true); ok {
		return m, true
	}
	canonical := "openai/" + name
	for _, provider := range []string{ProviderOpenAI, ProviderAzure} {
		if ids := c.byCanonical[provider][canonical]; len(ids) > 0 {
			return c.exact(provider, ids[0], true)
		}
	}
	return Match{}, false
}

// splitBedrockPrefix splits a regional prefix off a Bedrock model id.
func splitBedrockPrefix(id string) (prefix, rest string) {
	for _, p := range BedrockRegionPrefixes {
		if strings.HasPrefix(id, p) {
			return p, id[len(p):]
		}
	}
	return "", id
}

// bedrock matches in this order: the exact id; the same region without the
// revision suffix; the unprefixed id; the unprefixed id without the revision
// suffix; the same canonical model in the same region; the same canonical
// model in any other region. Every match after the exact one changes region
// or revision and is approximate.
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
	prefix, rest := splitBedrockPrefix(id)
	base := bedrockVersionSuffix.ReplaceAllString(rest, "")
	candidates := []string{}
	if base != rest {
		candidates = append(candidates, prefix+base)
	}
	if prefix != "" {
		candidates = append(candidates, rest)
		if base != rest {
			candidates = append(candidates, base)
		}
	}
	for _, cand := range candidates {
		if m, ok := c.exact(ProviderBedrock, cand, true); ok {
			return m, true
		}
	}
	canonical := base
	if i := strings.Index(canonical, "."); i > 0 {
		canonical = canonical[:i] + "/" + canonical[i+1:]
	}
	ids := c.byCanonical[ProviderBedrock][canonical]
	for _, cand := range ids {
		if p, _ := splitBedrockPrefix(cand); p == prefix {
			return c.exact(ProviderBedrock, cand, true)
		}
	}
	if len(ids) > 0 {
		return c.exact(ProviderBedrock, ids[0], true)
	}
	return Match{}, false
}
