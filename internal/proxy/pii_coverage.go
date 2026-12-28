// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package proxy

import (
	"slices"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// piiCoverageEndpoints are the upstream paths that forward prompt text. A model
// is judged by everything any of them can reach: an endpoint that skips
// providers it cannot serve can walk further down a fallback chain than the
// chat route does.
var piiCoverageEndpoints = []string{
	piiPreviewPath, "completions", "embeddings", "rerank", "score",
	"images/generations", "audio/speech", "messages", messagesCountTokensPath, "responses",
}

// PIICoverageEndpoints returns the upstream paths the coverage of
// PIIModelCoverage is computed over.
func PIICoverageEndpoints() []string { return slices.Clone(piiCoverageEndpoints) }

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
// taken from memory. It holds settings, versions and counts only, never a
// term of a term list.
type PIIEnforcement struct {
	// Global is the global configuration without its never_mask list.
	Global piipolicy.Global
	// Org is the organization policy in force, nil for none.
	Org *PIIAppliedPolicy
	// OrgEffective is what applies to the organization.
	OrgEffective piipolicy.View
	// Teams are the team policies in force by team id.
	Teams map[string]PIIAppliedPolicy
	// OrgUnreadable is set when the stored organization policy cannot be read:
	// the requests of the organization and its teams that need the filter are
	// refused, and Org and Teams are empty.
	OrgUnreadable bool
	// UnreadableTeams are the teams whose own stored policy cannot be read.
	UnreadableTeams []string
	// Detectors describes the detectors outside the rule families.
	Detectors pii.Inventory

	// global is the configuration Matches merges with. It is a pointer so that
	// printing the struct never prints its terms.
	global *piipolicy.Global
}

// Matches reports whether the given stored policies are the ones in force: the
// same scopes, at the same versions, with the same effect. They are not while a
// policy in force is an unreadable one.
func (e PIIEnforcement) Matches(org *piipolicy.Layer, teams map[string]piipolicy.Layer) bool {
	if e.OrgUnreadable || len(e.UnreadableTeams) > 0 {
		return false
	}
	if e.global == nil || (e.Org == nil) != (org == nil) || len(e.Teams) != len(teams) {
		return false
	}
	if e.Org != nil && (e.Org.Version != org.Version || e.Org.fingerprint != piipolicy.Merge(*e.global, org, nil).Fingerprint()) {
		return false
	}
	for teamID, applied := range e.Teams {
		layer, ok := teams[teamID]
		if !ok || applied.Version != layer.Version || applied.fingerprint != piipolicy.Merge(*e.global, org, &layer).Fingerprint() {
			return false
		}
	}
	return true
}

// PIIAppliedPolicy is one stored policy as the proxy enforces it, without its
// term lists.
type PIIAppliedPolicy struct {
	// Settings is the policy document without term lists.
	Settings piipolicy.Policy
	// Version is the policy's write counter.
	Version int
	// Effective is what applies to requests of the policy's scope, with term
	// counts only.
	Effective piipolicy.View

	// fingerprint identifies the effective policy, terms included.
	fingerprint string
}

// applied strips a layer and its effective policy of their terms.
func applied(layer piipolicy.Layer, eff *piipolicy.Effective) PIIAppliedPolicy {
	return PIIAppliedPolicy{
		Settings:    layer.Policy.Settings(),
		Version:     layer.Version,
		Effective:   eff.View(false),
		fingerprint: eff.Fingerprint(),
	}
}

// Enforcement returns the policies in force for orgID, without any term. Its
// Detectors are not set.
func (c *PIIPolicyCache) Enforcement(orgID string) PIIEnforcement {
	c.mu.RLock()
	defer c.mu.RUnlock()

	global := c.global
	stripped := c.global
	stripped.NeverMask = nil
	out := PIIEnforcement{
		Global:       stripped,
		OrgEffective: c.globalEff.View(false),
		Teams:        make(map[string]PIIAppliedPolicy),
		global:       &global,
	}
	if eff, ok := c.orgs[orgID]; ok && eff.Unreadable {
		out.OrgUnreadable = true
		return out
	}
	if layer, ok := c.orgLayers[orgID]; ok {
		org := applied(*layer, c.orgs[orgID])
		out.Org, out.OrgEffective = &org, org.Effective
	}
	for teamID, t := range c.team {
		switch {
		case t.orgID != orgID:
		case t.row.Unreadable:
			out.UnreadableTeams = append(out.UnreadableTeams, teamID)
		default:
			out.Teams[teamID] = applied(t.layer, t.eff)
		}
	}
	slices.Sort(out.UnreadableTeams)
	return out
}

// PIIEnforcement returns what requests of the organization are filtered with.
// ok is false when the proxy has no PII engine or policy cache.
func (p *ProxyHandler) PIIEnforcement(orgID string) (PIIEnforcement, bool) {
	if p.PIIEngine == nil || p.PIIPolicies == nil {
		return PIIEnforcement{}, false
	}
	out := p.PIIPolicies.Enforcement(orgID)
	out.Detectors = p.PIIEngine.Inventory()
	return out, true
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
	available := p.reachableEntries(orgID)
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

// reachableEntries lists what a request of the organization can be routed to:
// the available entries and concrete grants, and every further wildcard entry
// that some allowed model id resolves to. An allowlist that holds only a
// broader wildcard does not name such a narrower entry, yet grants the ids it
// serves. Scoped aliases are ignored: they may add a way to a name, such as a
// team alias pointing to one an organization alias redirects, and never remove
// it from the report.
func (p *ProxyHandler) reachableEntries(orgID string) []AvailableModel {
	available := availableEntries(p.Registry, p.AccessCache, nil, orgID, "", "")
	if p.AccessCache == nil {
		return available
	}
	listed := make(map[string]bool, len(available))
	for _, a := range available {
		listed[a.Name] = true
	}
	for _, m := range p.Registry.ListInfo() {
		if m.Pattern && !listed[m.Name] && p.AccessCache.coversPattern(orgID, m.Name) {
			available = append(available, AvailableModel{Name: m.Name, Type: typeOrChat(m.Type), Pattern: true})
		}
	}
	return available
}

// piiModelCoverage judges the targets of model over every path of
// piiCoverageEndpoints. A wildcard entry that routing does not serve has no
// target.
func (p *ProxyHandler) piiModelCoverage(keyInfo *auth.KeyInfo, model Model) PIIModelCoverage {
	type targetKey struct{ model, deployment string }
	seen := make(map[targetKey]bool)
	var targets []piiTarget
	paths := piiCoverageEndpoints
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
