package proxy

import (
	"slices"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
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
	// PrivateTargets is the number of them at a private destination.
	PrivateTargets int
	// UnfilteredTargets is the number of targets that receive the text
	// unchanged.
	UnfilteredTargets int
	// UnfilteredPrivate is the number of those at a private destination; the
	// rest are external.
	UnfilteredPrivate int
	// UnfilteredReasons are the distinct reasons of those targets, sorted.
	UnfilteredReasons []string
	// FallbackModels are the other models a request can reach, in the order
	// they are tried.
	FallbackModels []string
}

// PIIEnforcement is what this instance's proxy enforces for one organization,
// taken from memory: the global configuration, the cached policies and the
// detectors the engine was built with.
type PIIEnforcement struct {
	// Global is the global configuration.
	Global piipolicy.Global
	// Org is the organization policy in force, nil for none.
	Org *piipolicy.Layer
	// Teams are the team policies in force by team id. They must not be
	// modified.
	Teams map[string]piipolicy.Layer
	// Detectors describes the detectors outside the rule families.
	Detectors pii.Inventory
}

// PIIEnforcement returns what requests of the organization are filtered with.
// ok is false when the proxy has no PII engine or policy cache.
func (p *ProxyHandler) PIIEnforcement(orgID string) (PIIEnforcement, bool) {
	if p.PIIEngine == nil || p.PIIPolicies == nil {
		return PIIEnforcement{}, false
	}
	org, teams := p.PIIPolicies.Layers(orgID)
	return PIIEnforcement{
		Global:    p.PIIPolicies.Global(),
		Org:       org,
		Teams:     teams,
		Detectors: p.PIIEngine.Inventory(),
	}, true
}

// PIIModelCoverage returns the coverage of every model the organization may
// use, judged by the organization's model allowlist. Team and key allowlists
// can only shorten a fallback chain. It reads memory only, contacts no
// upstream and does not expand wildcard entries.
func (p *ProxyHandler) PIIModelCoverage(orgID string) []PIIModelCoverage {
	if p.Registry == nil {
		return []PIIModelCoverage{}
	}
	keyInfo := &auth.KeyInfo{OrgID: orgID}
	available := availableEntries(p.Registry, p.AccessCache, p.AliasCache, orgID, "", "")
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
// piiCoveragePaths. A wildcard entry that routing does not serve has no
// target.
func (p *ProxyHandler) piiModelCoverage(keyInfo *auth.KeyInfo, model Model) PIIModelCoverage {
	type targetKey struct{ model, deployment string }
	seen := make(map[targetKey]bool)
	var targets []piiTarget
	paths := piiCoveragePaths
	if model.IsPattern() && !p.Registry.IsPatternEntry(model.Name) {
		paths = nil
	}
	for _, path := range paths {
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
		if t.dep.destPrivate {
			cov.PrivateTargets++
		}
		if reason := piiPreviewReason(t.dep, t.model); reason != PIIPreviewReasonOK {
			if t.dep.destPrivate {
				cov.UnfilteredPrivate++
			}
			if !slices.Contains(cov.UnfilteredReasons, reason) {
				cov.UnfilteredReasons = append(cov.UnfilteredReasons, reason)
			}
		}
		if t.model.Name != model.Name && !slices.Contains(cov.FallbackModels, t.model.Name) {
			cov.FallbackModels = append(cov.FallbackModels, t.model.Name)
		}
	}
	slices.Sort(cov.UnfilteredReasons)
	return cov
}
