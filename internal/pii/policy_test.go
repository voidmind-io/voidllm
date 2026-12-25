package pii

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

var policyTestSecret = []byte("policy-test-secret-32-bytes-long")

func policyBool(b bool) *bool { return &b }

func policyFloat(f float64) *float64 { return &f }

// policyTestBuilder builds the detector list for a family selection like the
// application does, without custom patterns or gazetteer.
func policyTestBuilder(t *testing.T) DetectorBuilder {
	t.Helper()
	return func(f Families) ([]Detector, error) {
		rules, err := NewRulesDetector(RulesOptions{Checksums: f.Checksums, GermanIDs: f.GermanIDs, IPAddresses: f.IPAddresses})
		if err != nil {
			return nil, err
		}
		out := []Detector{rules}
		if f.Names {
			names, err := NewNameDetector(nil)
			if err != nil {
				return nil, err
			}
			out = append(out, names)
		}
		return out, nil
	}
}

func policyTestGlobal() piipolicy.Global {
	return piipolicy.Global{
		Enabled: true,
		Rules:   piipolicy.Rules{Checksums: true, GermanIDs: true, Names: true},
		NER:     piipolicy.NER{MinScore: 0.5, CommonWordMinScore: 0.9, ContextRule: true},
	}
}

func policyTestEngine(t *testing.T) *Engine {
	t.Helper()
	g := Families{Checksums: true, GermanIDs: true, Names: true}
	build := policyTestBuilder(t)
	dets, err := build(g)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	return NewEngine(policyTestSecret, dets).WithFamilies(g, build)
}

func anonymizeText(t *testing.T, f *Filter, text string) string {
	t.Helper()
	body := `{"model":"m","messages":[{"role":"user","content":` + quoteJSON(text) + `}]}`
	out, err := f.AnonymizeJSON([]byte(body))
	if err != nil {
		t.Fatalf("AnonymizeJSON: %v", err)
	}
	return string(out)
}

func quoteJSON(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func TestNewFilterWithPolicy_RuleFamilies(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	g := policyTestGlobal()
	text := "Server 10.20.30.40 und Mail hans@example.com"

	global, err := e.NewFilterWithPolicy("org", piipolicy.GlobalEffective(g))
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	out := anonymizeText(t, global, text)
	if !strings.Contains(out, "10.20.30.40") || strings.Contains(out, "hans@example.com") {
		t.Errorf("global policy output = %s", out)
	}

	org := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{Rules: &piipolicy.RulesPolicy{IPAddresses: policyBool(true)}}, Version: 1}, nil)
	f, err := e.NewFilterWithPolicy("org", org)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	out = anonymizeText(t, f, text)
	if strings.Contains(out, "10.20.30.40") || strings.Contains(out, "hans@example.com") {
		t.Errorf("org policy with IP rule must mask both: %s", out)
	}

	// The global filter is unaffected by the policy filter that was built.
	if again := anonymizeText(t, e.NewFilter("org"), text); !strings.Contains(again, "10.20.30.40") {
		t.Errorf("NewFilter changed after a policy filter was built: %s", again)
	}
}

func TestNewFilterWithPolicy_NamesRuleOff(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	g := policyTestGlobal()
	g.Enabled = false // org may choose families freely while PII is off globally
	text := "Sehr geehrter Herr Dr. Thomas Berger, bitte melden Sie sich."

	on := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{Enabled: policyBool(true)}}, nil)
	off := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{Enabled: policyBool(true), Rules: &piipolicy.RulesPolicy{Names: policyBool(false)}}}, nil)

	fOn, err := e.NewFilterWithPolicy("o", on)
	if err != nil {
		t.Fatalf("on: %v", err)
	}
	if out := anonymizeText(t, fOn, text); strings.Contains(out, "Berger") {
		t.Errorf("names rule on must mask the name: %s", out)
	}
	fOff, err := e.NewFilterWithPolicy("o", off)
	if err != nil {
		t.Fatalf("off: %v", err)
	}
	if out := anonymizeText(t, fOff, text); !strings.Contains(out, "Berger") {
		t.Errorf("names rule off must leave the name: %s", out)
	}
}

func TestNewFilterWithPolicy_AlwaysMask(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	g := policyTestGlobal()
	pol := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: []piipolicy.Term{
		{Term: "Projekt Falke", Type: piipolicy.TypeCustom},
		{Term: "Bad Zwischenahn", Type: piipolicy.TypeLocation},
	}}, Version: 1}, nil)
	text := "Wir planen projekt falke in Bad Zwischenahn. Projekt Falkensee ist etwas anderes."

	f, err := e.NewFilterWithPolicy("o", pol)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	out := anonymizeText(t, f, text)
	if strings.Contains(out, "projekt falke ") || strings.Contains(out, "Zwischenahn") {
		t.Errorf("always_mask terms leaked: %s", out)
	}
	if !strings.Contains(out, "Projekt Falkensee") {
		t.Errorf("a longer word must not match as a whole word: %s", out)
	}
	restored := string(f.Restore([]byte(out)))
	if !strings.Contains(restored, "projekt falke in Bad Zwischenahn") {
		t.Errorf("restore = %s", restored)
	}
	if plain := anonymizeText(t, e.NewFilter("o"), text); !strings.Contains(plain, "Zwischenahn") {
		t.Errorf("the global filter must not know the policy terms: %s", plain)
	}
}

func TestNewFilterWithPolicy_NilPolicyIsGlobal(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	f, err := e.NewFilterWithPolicy("o", nil)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	if out := anonymizeText(t, f, "mail a@b.de"); strings.Contains(out, "a@b.de") {
		t.Errorf("nil policy must behave like NewFilter: %s", out)
	}
}

func TestCompiledPolicyIsCached(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	g := policyTestGlobal()
	terms := []piipolicy.Term{{Term: "Falke", Type: piipolicy.TypeCustom}}
	a := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: terms}, Version: 1}, nil)
	b := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: terms}, Version: 7}, nil)
	c := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: "Adler", Type: piipolicy.TypeCustom}}}}, nil)

	ca, err := e.compiledFor(a)
	if err != nil {
		t.Fatalf("compiledFor a: %v", err)
	}
	cb, err := e.compiledFor(b)
	if err != nil {
		t.Fatalf("compiledFor b: %v", err)
	}
	cc, err := e.compiledFor(c)
	if err != nil {
		t.Fatalf("compiledFor c: %v", err)
	}
	if ca != cb {
		t.Error("equal policy content must reuse the compiled gazetteer")
	}
	if ca == cc {
		t.Error("different terms must not share a compiled policy")
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := e.compiledFor(a); err != nil || got != ca {
				t.Errorf("concurrent compiledFor = %p, %v", got, err)
			}
		}()
	}
	wg.Wait()
}

// scopedFake is a ModelDetector that implements ScopedModelDetector and
// records the options of each call.
type scopedFake struct {
	mu    sync.Mutex
	spans func(text string) []ner.Span
	opts  []ner.DetectOptions
	plain int
}

func (s *scopedFake) Detect(_ context.Context, _ string, texts []string) ([][]ner.Span, error) {
	s.mu.Lock()
	s.plain++
	s.mu.Unlock()
	return s.run(texts), nil
}

func (s *scopedFake) DetectWith(_ context.Context, _ string, opts ner.DetectOptions, texts []string) ([][]ner.Span, error) {
	s.mu.Lock()
	s.opts = append(s.opts, opts)
	s.mu.Unlock()
	return s.run(texts), nil
}

func (s *scopedFake) run(texts []string) [][]ner.Span {
	out := make([][]ner.Span, len(texts))
	for i, t := range texts {
		out[i] = s.spans(t)
	}
	return out
}

// plainFake is a ModelDetector without per-call options.
type plainFake struct{ spans func(text string) []ner.Span }

func (p plainFake) Detect(_ context.Context, _ string, texts []string) ([][]ner.Span, error) {
	out := make([][]ner.Span, len(texts))
	for i, t := range texts {
		out[i] = p.spans(t)
	}
	return out, nil
}

func orgSpanner(word string, score float64) func(string) []ner.Span {
	return func(text string) []ner.Span {
		at := strings.Index(text, word)
		if at < 0 {
			return nil
		}
		return []ner.Span{{Start: at, End: at + len(word), Type: "ORG", Score: score}}
	}
}

func TestNewFilterWithPolicy_ModelThresholdAndScope(t *testing.T) {
	t.Parallel()
	g := policyTestGlobal()
	text := "Das Gespraech mit Zeppelin war lang."

	fake := &scopedFake{spans: orgSpanner("Zeppelin", 0.6)}
	e := policyTestEngine(t).WithModel(fake, ModelOptions{})

	low := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{NER: &piipolicy.NERPolicy{MinScore: policyFloat(0.4)}}}, nil)
	high := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{NER: &piipolicy.NERPolicy{MinScore: policyFloat(0.8)}}}, nil)

	fLow, err := e.NewFilterWithPolicy("o", low)
	if err != nil {
		t.Fatalf("low: %v", err)
	}
	if out := anonymizeText(t, fLow, text); strings.Contains(out, "Zeppelin") {
		t.Errorf("span with score 0.6 must be kept at min_score 0.4: %s", out)
	}
	fHigh, err := e.NewFilterWithPolicy("o", high)
	if err != nil {
		t.Fatalf("high: %v", err)
	}
	if out := anonymizeText(t, fHigh, text); !strings.Contains(out, "Zeppelin") {
		t.Errorf("span with score 0.6 must be dropped at min_score 0.8: %s", out)
	}

	if len(fake.opts) != 2 {
		t.Fatalf("scoped calls = %d, want 2", len(fake.opts))
	}
	if fake.opts[0].MinScore != 0.4 || fake.opts[1].MinScore != 0.8 {
		t.Errorf("min scores passed = %v, %v", fake.opts[0].MinScore, fake.opts[1].MinScore)
	}
	if fake.opts[0].Scope == "" || fake.opts[0].Scope == fake.opts[1].Scope {
		t.Errorf("cache scopes must differ per policy: %q vs %q", fake.opts[0].Scope, fake.opts[1].Scope)
	}
	if fake.opts[0].Scope != low.Fingerprint() {
		t.Error("the cache scope must be the policy fingerprint")
	}
	if fake.plain != 0 {
		t.Errorf("policy filters must use the scoped call, plain calls = %d", fake.plain)
	}
}

func TestNewFilterWithPolicy_ThresholdWithPlainDetector(t *testing.T) {
	t.Parallel()
	g := policyTestGlobal()
	text := "Das Gespraech mit Zeppelin war lang."
	e := policyTestEngine(t).WithModel(plainFake{spans: orgSpanner("Zeppelin", 0.6)}, ModelOptions{})
	high := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{NER: &piipolicy.NERPolicy{MinScore: policyFloat(0.8)}}}, nil)
	f, err := e.NewFilterWithPolicy("o", high)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	if out := anonymizeText(t, f, text); !strings.Contains(out, "Zeppelin") {
		t.Errorf("a detector without options must still honor the threshold: %s", out)
	}
	if out := anonymizeText(t, e.NewFilter("o"), text); strings.Contains(out, "Zeppelin") {
		t.Errorf("the global filter keeps its own behavior: %s", out)
	}
}

func TestNewFilterWithPolicy_NeverMask(t *testing.T) {
	t.Parallel()
	g := policyTestGlobal()
	text := "Das Gespraech mit Zeppelin und Rheinmetall war lang."
	spans := func(t string) []ner.Span {
		var out []ner.Span
		for _, w := range []string{"Zeppelin", "Rheinmetall"} {
			if at := strings.Index(t, w); at >= 0 {
				out = append(out, ner.Span{Start: at, End: at + len(w), Type: "ORG", Score: 0.9})
			}
		}
		return out
	}
	e := policyTestEngine(t).WithModel(plainFake{spans: spans}, ModelOptions{})
	pol := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{NeverMask: []string{"zeppelin"}}}, nil)
	f, err := e.NewFilterWithPolicy("o", pol)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	out := anonymizeText(t, f, text)
	if !strings.Contains(out, "Zeppelin") || strings.Contains(out, "Rheinmetall") {
		t.Errorf("never_mask must only exempt its term: %s", out)
	}
}

func TestNewFilterWithPolicy_NeverMaskDoesNotExemptChecksumHits(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	pol := piipolicy.Merge(policyTestGlobal(), &piipolicy.Layer{Policy: piipolicy.Policy{NeverMask: []string{"hans@example.com"}}}, nil)
	f, err := e.NewFilterWithPolicy("o", pol)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	if out := anonymizeText(t, f, "Mail hans@example.com"); strings.Contains(out, "hans@example.com") {
		t.Errorf("structured hits are never exempt: %s", out)
	}
}

func TestNewFilterWithPolicy_ContextRuleAndCommonWordScore(t *testing.T) {
	t.Parallel()
	g := policyTestGlobal()
	lex, err := NewCommonWordLexicon()
	if err != nil {
		t.Fatalf("lexicon: %v", err)
	}
	// "Koch" is a family name that is also an ordinary word.
	text := "Der Koch kam heute spaet."
	spans := func(t string) []ner.Span {
		at := strings.Index(t, "Koch")
		if at < 0 {
			return nil
		}
		return []ner.Span{{Start: at, End: at + 4, Type: "NAME", Score: 0.7}}
	}
	e := policyTestEngine(t).WithModel(plainFake{spans: spans}, ModelOptions{Lexicon: lex, CommonWordMinScore: 0.9})

	withRule := piipolicy.Merge(g, nil, nil)
	f, err := e.NewFilterWithPolicy("o", withRule)
	if err != nil {
		t.Fatalf("with rule: %v", err)
	}
	if out := anonymizeText(t, f, text); !strings.Contains(out, "Koch") {
		t.Errorf("with the context rule on, a common noun after a determiner is kept clear: %s", out)
	}

	lowScore := piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{NER: &piipolicy.NERPolicy{ContextRule: policyBool(false), CommonWordMinScore: policyFloat(0.6)}}}, nil)
	f, err = e.NewFilterWithPolicy("o", lowScore)
	if err != nil {
		t.Fatalf("low score: %v", err)
	}
	if out := anonymizeText(t, f, text); strings.Contains(out, "Koch") {
		t.Errorf("with the context rule off and a lower common word score the name is masked: %s", out)
	}
}

// TestNewFilterWithPolicy_BuilderFailure checks that a policy whose detectors
// cannot be built is refused instead of served with the wrong detectors.
func TestNewFilterWithPolicy_BuilderFailure(t *testing.T) {
	t.Parallel()
	g := Families{Checksums: true}
	rules, err := NewRulesDetector(RulesOptions{Checksums: true})
	if err != nil {
		t.Fatalf("rules: %v", err)
	}
	e := NewEngine(policyTestSecret, []Detector{rules}).WithFamilies(g, func(Families) ([]Detector, error) {
		return nil, context.DeadlineExceeded
	})
	pol := piipolicy.Merge(policyTestGlobal(), &piipolicy.Layer{Policy: piipolicy.Policy{Rules: &piipolicy.RulesPolicy{Names: policyBool(true)}}}, nil)
	if _, err := e.NewFilterWithPolicy("o", pol); err == nil {
		t.Error("a policy whose detectors cannot be built must be refused")
	}
}

func TestGazetteer_OverlappingTermsMergeToUnion(t *testing.T) {
	t.Parallel()
	g := []Gazetteer{
		{Name: "a", Type: "ORG", Terms: []string{"Project Cedar", "Gamma Delta"}},
		{Name: "b", Type: "NAME", Terms: []string{"Secret Project", "Alpha Beta", "Beta Gamma"}},
	}
	d, err := NewGazetteerDetector(g, GazetteerOptions{CaseInsensitive: true})
	if err != nil {
		t.Fatalf("NewGazetteerDetector: %v", err)
	}
	tests := []struct {
		name, text, want string
	}{
		{"two overlapping terms", "see Secret Project Cedar now", "Secret Project Cedar"},
		{"three-way chain", "x Alpha Beta Gamma Delta y", "Alpha Beta Gamma Delta"},
		{"contained term adds nothing", "a Secret Project b", "Secret Project"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spans, err := d.Find(tt.text)
			if err != nil {
				t.Fatalf("Find: %v", err)
			}
			if len(spans) != 1 || tt.text[spans[0].Start:spans[0].End] != tt.want {
				t.Fatalf("spans = %+v on %q, want one span over %q", spans, tt.text, tt.want)
			}
		})
	}
}

// TestNewFilterWithPolicy_OverlappingOrgAndTeamTerms is the leak the union
// fixes: an org term and a team term that overlap must mask every character.
func TestNewFilterWithPolicy_OverlappingOrgAndTeamTerms(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	org := &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: "Project Cedar", Type: piipolicy.TypeCustom}}}, Version: 1}
	team := &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: "Secret Project", Type: piipolicy.TypeCustom}}}, Version: 1}
	f, err := e.NewFilterWithPolicy("o", piipolicy.Merge(policyTestGlobal(), org, team))
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	text := "Status of Secret Project Cedar please"
	out := anonymizeText(t, f, text)
	for _, leak := range []string{"Cedar", "Secret", "Project"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked: %s", leak, out)
		}
	}
	if got := string(f.Restore([]byte(out))); !strings.Contains(got, text) {
		t.Errorf("restore = %s", got)
	}
}

func TestNewFilterWithPolicy_TermsAreFullyCaseInsensitive(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	g := policyTestGlobal()
	mk := func(term string) *piipolicy.Effective {
		return piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: term, Type: piipolicy.TypeOrg}}}, Version: 1}, nil)
	}
	for _, term := range []string{"AG", "ag", "Ag"} {
		f, err := e.NewFilterWithPolicy("o"+term, mk(term))
		if err != nil {
			t.Fatalf("NewFilterWithPolicy(%q): %v", term, err)
		}
		out := anonymizeText(t, f, "Die ag und die AG und die Ag")
		if strings.Contains(out, " ag ") || strings.Contains(out, " AG ") || strings.HasSuffix(strings.TrimSpace(out), "Ag\"}]}") {
			t.Errorf("term %q: a casing was missed: %s", term, out)
		}
		if n := strings.Count(out, "PII_"); n != 3 {
			t.Errorf("term %q: %d replacements, want 3: %s", term, n, out)
		}
	}
	// The compiled-policy key carries the matching semantics.
	if _, err := e.compiledFor(mk("AG")); err != nil {
		t.Fatalf("compiledFor: %v", err)
	}
	for key := range e.families.compiled {
		if !strings.HasPrefix(key, policyMatchSemantics+":") {
			t.Errorf("cache key %q lacks the matching semantics", key)
		}
	}
}

func TestCompiledPolicyCacheEvictsLeastRecentlyUsed(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	e.families.limit = 4
	g := policyTestGlobal()
	mk := func(i int) *piipolicy.Effective {
		term := fmt.Sprintf("Kunde%03d", i)
		return piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: term, Type: piipolicy.TypeCustom}}}, Version: 1}, nil)
	}
	for i := 0; i < 40; i++ {
		f, err := e.NewFilterWithPolicy("o", mk(i))
		if err != nil {
			t.Fatalf("policy %d: %v", i, err)
		}
		text := fmt.Sprintf("hello Kunde%03d and Kunde%03d", i, (i+39)%40)
		out := anonymizeText(t, f, text)
		if strings.Contains(out, fmt.Sprintf("Kunde%03d", i)) || !strings.Contains(out, fmt.Sprintf("Kunde%03d", (i+39)%40)) {
			t.Fatalf("policy %d masks the wrong terms: %s", i, out)
		}
		// Keep policy 0 hot: it must survive the eviction of colder ones.
		if _, err := e.compiledFor(mk(0)); err != nil {
			t.Fatalf("compiledFor 0: %v", err)
		}
	}
	if n := len(e.families.compiled); n != 4 || e.families.lru.Len() != 4 {
		t.Errorf("cache holds %d entries (list %d), want exactly the limit 4", n, e.families.lru.Len())
	}
	if _, ok := e.families.compiled[policyMatchSemantics+":"+mk(0).Fingerprint()]; !ok {
		t.Error("the recently used policy was evicted")
	}
}

// TestNameDetectorUnchanged pins the output of the built-in name detection for
// adjacent and overlapping names, as it was before the policy work.
func TestNameDetectorUnchanged(t *testing.T) {
	t.Parallel()
	d, err := NewNameDetector(nil)
	if err != nil {
		t.Fatalf("NewNameDetector: %v", err)
	}
	tests := []struct {
		text string
		want []string
	}{
		{"Herr Thomas Berger und Anna Maria Schmidt sowie Frau Dr. Eva Berger-Klein",
			[]string{"Thomas Berger", "Anna Maria Schmidt", "Eva Berger-Klein"}},
		{"Thomas Berger Anna Schmidt", []string{"Thomas Berger", "Anna Schmidt"}},
		{"Sehr geehrter Herr Okonkwo, Frau Anna Schmidt-Meier", []string{"Okonkwo", "Anna Schmidt-Meier"}},
	}
	for _, tt := range tests {
		spans, err := d.Find(tt.text)
		if err != nil {
			t.Fatalf("Find: %v", err)
		}
		var got []string
		for _, s := range spans {
			if s.Type != "NAME" {
				t.Errorf("type = %s, want NAME", s.Type)
			}
			got = append(got, tt.text[s.Start:s.End])
		}
		if strings.Join(got, "|") != strings.Join(tt.want, "|") {
			t.Errorf("%q: spans = %q, want %q", tt.text, got, tt.want)
		}
	}
}

// TestMergeSpansKeepsLeftmostWins pins the join of term matches and lexicon
// spans: only term matches among themselves are merged to a union.
func TestMergeSpansKeepsLeftmostWins(t *testing.T) {
	t.Parallel()
	got := mergeSpans(
		[]Span{{Start: 0, End: 10, Type: "ORG"}},
		[]Span{{Start: 6, End: 16, Type: "NAME"}, {Start: 20, End: 24, Type: "NAME"}},
	)
	want := []Span{{Start: 0, End: 10, Type: "ORG"}, {Start: 20, End: 24, Type: "NAME"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("mergeSpans = %v, want %v", got, want)
	}
}

// TestPolicyTermOverlappingStructuredSpan: a policy term that overlaps a
// checksum-validated span leaks no character, and the structured type wins as
// it does for any two detectors.
func TestPolicyTermOverlappingStructuredSpan(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	pol := piipolicy.Merge(policyTestGlobal(), &piipolicy.Layer{Policy: piipolicy.Policy{
		AlwaysMask: []piipolicy.Term{{Term: "Kunde 4111", Type: piipolicy.TypeCustom}},
	}, Version: 1}, nil)
	f, err := e.NewFilterWithPolicy("o", pol)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	text := "Zahlung von Kunde 4111 1111 1111 1111 erfolgt"
	out := anonymizeText(t, f, text)
	for _, leak := range []string{"Kunde", "4111", "1111"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked: %s", leak, out)
		}
	}
	reps := f.Replacements()
	if len(reps) != 1 || reps[0].Type != "CREDIT_CARD" || reps[0].Original != "Kunde 4111 1111 1111 1111" {
		t.Errorf("replacements = %+v, want one CREDIT_CARD over the union", reps)
	}
}

func TestPolicyTermsFoldUnicodeCase(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	pol := piipolicy.Merge(policyTestGlobal(), &piipolicy.Layer{Policy: piipolicy.Policy{
		AlwaysMask: []piipolicy.Term{{Term: "ΟΔΥΣΣΕΑΣ", Type: piipolicy.TypeName}, {Term: "Straße Ünal", Type: piipolicy.TypeLocation}},
	}, Version: 1}, nil)
	f, err := e.NewFilterWithPolicy("o", pol)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	out := anonymizeText(t, f, "οδυσσεας, οδυσσεασ, ΟΔΥΣΣΕΑΣ und Ὀδυσσέας sowie straße ünal")
	for _, leak := range []string{"οδυσσεας", "οδυσσεασ", "ΟΔΥΣΣΕΑΣ", "ünal"} {
		if strings.Contains(out, leak) {
			t.Errorf("%q leaked: %s", leak, out)
		}
	}
	if n := strings.Count(out, "PII_"); n != 4 {
		t.Errorf("%d replacements, want 4 (three sigma forms and the place): %s", n, out)
	}
}

// TestFoldEquivalentPoliciesShareCompiledEntry: two policies whose terms differ
// only by fold-equivalent case share one compiled entry and cover the same
// text; terms that do not fold together stay apart, in identity and matching.
func TestFoldEquivalentPoliciesShareCompiledEntry(t *testing.T) {
	t.Parallel()
	e := policyTestEngine(t)
	g := policyTestGlobal()
	mk := func(term string) *piipolicy.Effective {
		return piipolicy.Merge(g, &piipolicy.Layer{Policy: piipolicy.Policy{AlwaysMask: []piipolicy.Term{{Term: term, Type: piipolicy.TypeName}}}, Version: 1}, nil)
	}
	ca, err := e.compiledFor(mk("ΟΔΥΣΣΕΑΣ"))
	if err != nil {
		t.Fatalf("compiledFor: %v", err)
	}
	cb, err := e.compiledFor(mk("οδυσσεας"))
	if err != nil {
		t.Fatalf("compiledFor: %v", err)
	}
	if ca != cb {
		t.Error("fold-equivalent terms must share a compiled entry")
	}
	if policyMatchSemantics != "ci-whole-word-v3" {
		t.Errorf("cache tag = %q", policyMatchSemantics)
	}
	text := "οδυσσεας, οδυσσεασ und ΟΔΥΣΣΕΑΣ"
	for _, term := range []string{"ΟΔΥΣΣΕΑΣ", "οδυσσεας"} {
		f, err := e.NewFilterWithPolicy("o", mk(term))
		if err != nil {
			t.Fatalf("NewFilterWithPolicy: %v", err)
		}
		if n := strings.Count(anonymizeText(t, f, text), "PII_"); n != 3 {
			t.Errorf("term %q covers %d of 3 spellings", term, n)
		}
	}

	// İ and i do not fold together: identity and matching agree.
	dotted, plain := mk("İzmir"), mk("izmir")
	if dotted.Fingerprint() == plain.Fingerprint() {
		t.Fatal("İzmir and izmir must have different identities")
	}
	f, err := e.NewFilterWithPolicy("o", dotted)
	if err != nil {
		t.Fatalf("NewFilterWithPolicy: %v", err)
	}
	if out := anonymizeText(t, f, "in izmir und İzmir"); strings.Count(out, "PII_") != 1 || !strings.Contains(out, "izmir") {
		t.Errorf("only İzmir is covered by the dotted term: %s", out)
	}
}
