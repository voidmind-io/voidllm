package pii

import (
	"container/list"
	"fmt"
	"sync"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// Families selects the rule families of a detector set.
type Families struct {
	// Checksums enables the validated identifiers.
	Checksums bool
	// GermanIDs enables the German, Swiss and Austrian identifiers.
	GermanIDs bool
	// Names enables the name rules.
	Names bool
	// IPAddresses enables IP address detection.
	IPAddresses bool
	// Inherited holds the selections of the policy levels above, whose matches
	// are reported too.
	Inherited piipolicy.RuleSets
}

// DetectorBuilder builds the complete detector list for a family selection:
// the rule detectors for those families together with the detectors that do
// not depend on them (custom patterns, gazetteer). It is called once per
// distinct family selection; the Engine caches the result.
type DetectorBuilder func(Families) ([]Detector, error)

// maxCompiledPolicies bounds the per-policy cache. The least recently used
// entry is evicted at the bound and rebuilt on demand.
const maxCompiledPolicies = 1024

// policyMatchSemantics tags the matching rules of policy terms (whole word,
// fully case-insensitive). It is part of the compiled-policy cache key, so a
// change of those rules can never reuse a detector compiled under the old
// ones.
const policyMatchSemantics = "ci-whole-word-v2"

// policyFamilies holds the state that builds detectors for a family selection
// and caches what is compiled per policy.
type policyFamilies struct {
	global Families
	build  DetectorBuilder

	mu       sync.Mutex
	byFamily map[Families][]Detector
	compiled map[string]*list.Element
	lru      *list.List
	limit    int
}

// compiledEntry is one element of the compiled-policy LRU list.
type compiledEntry struct {
	key string
	cp  *compiledPolicy
}

// compiledPolicy is everything a policy filter needs that is expensive to
// build: its detector list (with the extra gazetteer of the always_mask terms)
// and its never_mask matcher. It is read-only and shared between requests.
type compiledPolicy struct {
	detectors []Detector
	never     *NeverMask
}

// WithFamilies lets the engine serve policy filters whose rule families
// differ from the global ones. global is the family selection e.detectors was
// built with; build produces the detector list for any other selection. Call
// it once, before the engine serves requests.
func (e *Engine) WithFamilies(global Families, build DetectorBuilder) *Engine {
	e.families.global = global
	e.families.build = build
	return e
}

// NewFilterWithPolicy creates a Filter that applies the effective policy p:
// its rule families, an extra gazetteer from its always_mask terms, its
// never_mask list and its model thresholds. The compiled parts are cached per
// policy content, so a request pays only for the lookup. A nil p gives the
// global filter, like NewFilter.
//
// The returned Filter has the same contract as one from NewFilter. The error
// reports a policy that cannot be compiled; the caller must not forward the
// request then.
func (e *Engine) NewFilterWithPolicy(orgID string, p *piipolicy.Effective) (*Filter, error) {
	if p == nil {
		return e.NewFilter(orgID), nil
	}
	cp, err := e.compiledFor(p)
	if err != nil {
		return nil, err
	}
	f := e.NewFilter(orgID)
	f.detectors = cp.detectors
	if cp.never != nil {
		f.modelOpts.NeverMask = cp.never
	}
	if p.NER.CommonWordMinScore > 0 {
		f.modelOpts.CommonWordMinScore = p.NER.CommonWordMinScore
	}
	f.modelOpts.DisableContextRule = !p.NER.ContextRule
	if p.NER.MinScore > 0 {
		f.minScore = p.NER.MinScore
		f.detectOpts = &ner.DetectOptions{MinScore: p.NER.MinScore, Scope: p.Fingerprint()}
	}
	return f, nil
}

// compiledFor returns the compiled form of p, building and caching it on the
// first use of its content. The cache key encodes the matching semantics next
// to the policy fingerprint.
func (e *Engine) compiledFor(p *piipolicy.Effective) (*compiledPolicy, error) {
	pf := &e.families
	key := policyMatchSemantics + ":" + p.Fingerprint()
	pf.mu.Lock()
	defer pf.mu.Unlock()
	if el, ok := pf.compiled[key]; ok {
		pf.lru.MoveToFront(el)
		return el.Value.(*compiledEntry).cp, nil
	}
	base, err := e.detectorsForFamilies(Families{
		Checksums:   p.Rules.Checksums,
		GermanIDs:   p.Rules.GermanIDs,
		Names:       p.Rules.Names,
		IPAddresses: p.Rules.IPAddresses,
		Inherited:   p.Inherited,
	})
	if err != nil {
		return nil, err
	}
	detectors := base
	if len(p.AlwaysMask) > 0 {
		extra, err := newPolicyGazetteer(p.AlwaysMask)
		if err != nil {
			return nil, err
		}
		detectors = make([]Detector, 0, len(base)+1)
		detectors = append(detectors, base...)
		detectors = append(detectors, extra)
	}
	// never_mask only applies to model spans, so without a model detector it
	// is neither compiled nor applied.
	var never *NeverMask
	if e.model != nil {
		never, err = NewNeverMask(p.NeverMask)
		if err != nil {
			return nil, fmt.Errorf("pii: policy never_mask: %w", err)
		}
	}
	cp := &compiledPolicy{detectors: detectors, never: never}
	if pf.compiled == nil {
		pf.compiled = make(map[string]*list.Element)
		pf.lru = list.New()
	}
	limit := pf.limit
	if limit <= 0 {
		limit = maxCompiledPolicies
	}
	pf.compiled[key] = pf.lru.PushFront(&compiledEntry{key: key, cp: cp})
	for pf.lru.Len() > limit {
		oldest := pf.lru.Back()
		pf.lru.Remove(oldest)
		delete(pf.compiled, oldest.Value.(*compiledEntry).key)
	}
	return cp, nil
}

// detectorsForFamilies returns the detector list for a family selection. The
// caller holds e.families.mu.
func (e *Engine) detectorsForFamilies(fam Families) ([]Detector, error) {
	pf := &e.families
	if pf.build == nil || fam == pf.global {
		return e.detectors, nil
	}
	if d, ok := pf.byFamily[fam]; ok {
		return d, nil
	}
	d, err := pf.build(fam)
	if err != nil {
		return nil, fmt.Errorf("pii: build detectors for policy: %w", err)
	}
	if pf.byFamily == nil {
		pf.byFamily = make(map[Families][]Detector)
	}
	pf.byFamily[fam] = d
	return d, nil
}

// newPolicyGazetteer compiles the always_mask terms of a policy into a
// gazetteer detector, one term group per type.
func newPolicyGazetteer(terms []piipolicy.Term) (*GazetteerDetector, error) {
	byType := make(map[string][]string)
	var order []string
	for _, t := range terms {
		if _, ok := byType[t.Type]; !ok {
			order = append(order, t.Type)
		}
		byType[t.Type] = append(byType[t.Type], t.Term)
	}
	gazes := make([]Gazetteer, 0, len(order))
	for _, typ := range order {
		gazes = append(gazes, Gazetteer{Name: "policy-" + typ, Type: typ, Terms: byType[typ]})
	}
	d, err := NewGazetteerDetector(gazes, GazetteerOptions{CaseInsensitive: true, FullyCaseInsensitive: true})
	if err != nil {
		return nil, fmt.Errorf("pii: compile policy terms: %w", err)
	}
	return d, nil
}
