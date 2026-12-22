package proxy

import (
	"slices"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/pricing"
)

// piiCoveragePaths are the upstream paths that carry prompt text to a chat
// model. A model is judged by everything any of them can reach: an endpoint
// that skips providers it cannot serve can walk further down a fallback chain
// than the chat route does.
var piiCoveragePaths = []string{piiPreviewPath, "completions", "messages", "responses"}

// PIIModelCoverage describes which of the targets of one model anonymize a
// request, assuming PII anonymization is enabled for the caller.
type PIIModelCoverage struct {
	// Name is the registry entry name, or the concrete id of a model granted
	// one by one.
	Name string
	// Type is the model type.
	Type string
	// Pattern is true for a wildcard entry.
	Pattern bool
	// Coverage is one of the PIIPreviewCoverage values.
	Coverage string
	// Reason is one of the PIIPreviewReason values.
	Reason string
	// Targets is the number of deployments a request can reach, fallbacks
	// included.
	Targets int
	// UnfilteredTargets is the number of them that receive the text unchanged.
	UnfilteredTargets int
	// UnfilteredReasons are the distinct reasons of those targets, sorted.
	UnfilteredReasons []string
	// FallbackModels are the other models a request can reach, in the order
	// they are tried.
	FallbackModels []string
}

// PIIModelCoverage returns the coverage of every model the organization may
// use, judged by the organization's model allowlist. Team and key allowlists
// can only shorten a fallback chain. It reads memory only and contacts no
// upstream.
func (p *ProxyHandler) PIIModelCoverage(orgID string) []PIIModelCoverage {
	if p.Registry == nil {
		return []PIIModelCoverage{}
	}
	var catalog *pricing.Catalog
	if p.PriceCatalog != nil {
		catalog = p.PriceCatalog.Catalog()
	}
	keyInfo := &auth.KeyInfo{OrgID: orgID}
	available := ListAvailableModels(p.Registry, p.AccessCache, p.AliasCache, catalog, orgID, "", "")
	out := make([]PIIModelCoverage, 0, len(available))
	for _, a := range available {
		model, ok := p.Registry.Entry(a.Name)
		if !ok {
			// A concrete id served by a wildcard entry.
			resolved, err := p.Registry.Resolve(a.Name)
			if err != nil {
				// Removed since the list was read.
				continue
			}
			model = resolved
		}
		cov := p.piiModelCoverage(keyInfo, model)
		cov.Name, cov.Type, cov.Pattern = a.Name, a.Type, a.Pattern
		out = append(out, cov)
	}
	return out
}

// piiModelCoverage judges the targets of model over every path of
// piiCoveragePaths. The chat path reaches every deployment of the model, so
// there is always at least one target.
func (p *ProxyHandler) piiModelCoverage(keyInfo *auth.KeyInfo, model Model) PIIModelCoverage {
	type targetKey struct{ model, deployment string }
	seen := make(map[targetKey]bool)
	var targets []piiTarget
	for _, path := range piiCoveragePaths {
		for _, t := range p.piiTargets(keyInfo, model, formatForPath(path), path, nil) {
			k := targetKey{model: t.model.Name, deployment: t.dep.Name}
			if !seen[k] {
				seen[k] = true
				targets = append(targets, t)
			}
		}
	}

	cov := PIIModelCoverage{Targets: len(targets), UnfilteredReasons: []string{}, FallbackModels: []string{}}
	cov.Coverage, cov.Reason, cov.UnfilteredTargets = piiCoverageOf(targets)
	for _, t := range targets {
		if reason := piiPreviewReason(t.dep, t.model); reason != PIIPreviewReasonOK && !slices.Contains(cov.UnfilteredReasons, reason) {
			cov.UnfilteredReasons = append(cov.UnfilteredReasons, reason)
		}
		if t.model.Name != model.Name && !slices.Contains(cov.FallbackModels, t.model.Name) {
			cov.FallbackModels = append(cov.FallbackModels, t.model.Name)
		}
	}
	slices.Sort(cov.UnfilteredReasons)
	return cov
}
