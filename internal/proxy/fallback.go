// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package proxy

import "github.com/voidmind-io/voidllm/internal/auth"

// fallbackServes reports whether the fallback chain behind m reaches a model
// that can serve the endpoint, using the same skip, access and depth rules as
// the request loop: incompatible hops are skipped without consuming depth, a
// target denied to keyInfo ends the chain, and no hop is possible when
// maxDepth is zero.
func (p *ProxyHandler) fallbackServes(m Model, f apiFormat, upstreamPath string, keyInfo *auth.KeyInfo, maxDepth int) bool {
	if maxDepth <= 0 {
		return false
	}
	visited := map[string]bool{m.Name: true}
	next, ok := p.nextFallback(m.Name, visited, f, upstreamPath, keyInfo)
	if !ok {
		return false
	}
	if p.AccessCache != nil && keyInfo != nil && !p.AccessCache.Check(keyInfo.OrgID, keyInfo.TeamID, keyInfo.ID, next.ConcreteID(), next.Name) {
		return false
	}
	return true
}

// nextFallback returns the next fallback model for currentName. Fallback
// targets without a deployment that can serve the endpoint are skipped (and
// marked visited) rather than ending the chain, and the returned model is
// narrowed to its usable deployments. Access is checked before skipping: a
// target denied to keyInfo is returned as-is so the chain stops there.
func (p *ProxyHandler) nextFallback(currentName string, visited map[string]bool, f apiFormat, upstreamPath string, keyInfo *auth.KeyInfo) (Model, bool) {
	for {
		next, ok := p.Registry.FallbackFor(currentName, visited)
		if !ok {
			return Model{}, false
		}
		// A target the key may not use ends the chain exactly like in the chat
		// loop: it is returned unchanged so the caller's access check stops
		// there. Only provider-incompatible targets the key may use are skipped.
		if p.AccessCache != nil && keyInfo != nil && !p.AccessCache.Check(keyInfo.OrgID, keyInfo.TeamID, keyInfo.ID, next.ConcreteID(), next.Name) {
			return next, true
		}
		usable, block := p.endpointUsableModel(next, f, upstreamPath)
		if block == nativeUsable {
			return usable, true
		}
		visited[next.Name] = true
		currentName = next.Name
	}
}

// SetFallbackGate makes FallbackFor report no fallback while allowed returns
// false. It is asked at every lookup, so a change of the license applies at
// once and the configured fallbacks stay in the registry. allowed must be safe
// for concurrent use and cheap, and must not call back into the Registry.
func (r *Registry) SetFallbackGate(allowed func() bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fallbackAllowed = allowed
}

// FallbackFor returns the resolved fallback Model for the given current
// model name (or alias). Returns false if the fallback gate is closed (see
// SetFallbackGate), no fallback is configured, the target does not exist, or
// the target has been visited already in this chain (cycle protection at
// runtime). Every fallback decision goes through it.
func (r *Registry) FallbackFor(currentName string, visited map[string]bool) (Model, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if r.fallbackAllowed != nil && !r.fallbackAllowed() {
		return Model{}, false
	}

	// Resolve current to its canonical entry (handles aliases).
	canonical := currentName
	if alias, ok := r.aliases[currentName]; ok {
		canonical = alias
	}
	m, ok := r.models[canonical]
	if !ok || m.FallbackModelName == "" {
		return Model{}, false
	}

	// Resolve the fallback target.
	targetCanonical := m.FallbackModelName
	if alias, ok := r.aliases[targetCanonical]; ok {
		targetCanonical = alias
	}
	target, ok := r.models[targetCanonical]
	if !ok || target.IsPattern() {
		return Model{}, false
	}
	if visited[target.Name] {
		return Model{}, false // cycle
	}
	return copyModel(target), true
}
