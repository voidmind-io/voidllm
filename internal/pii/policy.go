package pii

import (
	"container/list"
	"errors"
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
const policyMatchSemantics = "ci-whole-word-v3"

// errPolicyUnreadable refuses a filter for a policy that could not be read.
var errPolicyUnreadable = errors.New("pii: a stored policy cannot be read")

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

// compiledEntry is one element of the compiled-policy LRU list. once builds
// cp or err on the first use, without the lock that lookups take.
type compiledEntry struct {
	key  string
	once sync.Once
	cp   *compiledPolicy
	err  error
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
// reports a policy that cannot be compiled or read; the caller must not forward
// the request then.
func (e *Engine) NewFilterWithPolicy(orgID string, p *piipolicy.Effective) (*Filter, error) {
	if p == nil {
		return e.NewFilter(orgID), nil
	}
	if p.Unreadable {
		return nil, errPolicyUnreadable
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
// first use of its content. A failure is cached too: the same content fails the
// same way. The cache key encodes the matching semantics next to the policy
// fingerprint. Only the requests of one policy wait for its build.
func (e *Engine) compiledFor(p *piipolicy.Effective) (*compiledPolicy, error) {
	entry := e.compiledEntryFor(policyMatchSemantics + ":" + p.Fingerprint())
	entry.once.Do(func() { entry.cp, entry.err = e.compile(p) })
	return entry.cp, entry.err
}

// compiledEntryFor returns the cache entry of key, adding an unbuilt one when
// there is none.
func (e *Engine) compiledEntryFor(key string) *compiledEntry {
	pf := &e.families
	pf.mu.Lock()
	defer pf.mu.Unlock()
	if el, ok := pf.compiled[key]; ok {
		pf.lru.MoveToFront(el)
		return el.Value.(*compiledEntry)
	}
	if pf.compiled == nil {
		pf.compiled = make(map[string]*list.Element)
		pf.lru = list.New()
	}
	limit := pf.limit
	if limit <= 0 {
		limit = maxCompiledPolicies
	}
	entry := &compiledEntry{key: key}
	pf.compiled[key] = pf.lru.PushFront(entry)
	for pf.lru.Len() > limit {
		oldest := pf.lru.Back()
		pf.lru.Remove(oldest)
		delete(pf.compiled, oldest.Value.(*compiledEntry).key)
	}
	return entry
}

// compile builds the compiled form of p.
func (e *Engine) compile(p *piipolicy.Effective) (*compiledPolicy, error) {
	base, err := e.lockedDetectorsForFamilies(Families{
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
		never, err = newPolicyNeverMask(p.NeverMask)
		if err != nil {
			return nil, err
		}
	}
	return &compiledPolicy{detectors: detectors, never: never}, nil
}

// CheckPolicy builds what the engine builds from the term lists of p and
// reports why it cannot be built. A policy that passes can be compiled by every
// engine with the same code. The error never holds a term.
func CheckPolicy(p *piipolicy.Effective) error {
	if len(p.AlwaysMask) > 0 {
		if _, err := newPolicyGazetteer(p.AlwaysMask); err != nil {
			return err
		}
	}
	_, err := newPolicyNeverMask(p.NeverMask)
	return err
}

// newPolicyNeverMask compiles the never_mask list of a policy.
func newPolicyNeverMask(words []string) (*NeverMask, error) {
	never, err := NewNeverMask(words)
	if err != nil {
		return nil, fmt.Errorf("pii: policy never_mask: %w", err)
	}
	return never, nil
}

// lockedDetectorsForFamilies is detectorsForFamilies under its lock.
func (e *Engine) lockedDetectorsForFamilies(fam Families) ([]Detector, error) {
	e.families.mu.Lock()
	defer e.families.mu.Unlock()
	return e.detectorsForFamilies(fam)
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
	for _, t := range piipolicy.InKeyOrder(terms) {
		if _, ok := byType[t.Type]; !ok {
			order = append(order, t.Type)
		}
		byType[t.Type] = append(byType[t.Type], t.Term)
	}
	gazes := make([]Gazetteer, 0, len(order))
	for _, typ := range order {
		gazes = append(gazes, Gazetteer{Name: "policy-" + typ, Type: typ, Terms: byType[typ]})
	}
	d, err := NewGazetteerDetector(gazes, GazetteerOptions{CaseInsensitive: true, FullyCaseInsensitive: true, AnySpelling: true})
	if err != nil {
		return nil, fmt.Errorf("pii: compile policy terms: %w", err)
	}
	return d, nil
}
