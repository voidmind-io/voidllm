package pii

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// evalSample is one line of testdata/eval/corpus.jsonl, produced by
// scripts/genpiieval. Spans are expected detections in byte offsets.
type evalSample struct {
	Text  string `json:"text"`
	Spans []Span `json:"-"`
	Raw   []struct {
		Start int    `json:"start"`
		End   int    `json:"end"`
		Type  string `json:"type"`
	} `json:"spans"`
	Lang string `json:"lang"`
	Kind string `json:"kind"`
}

func loadEvalCorpus(t *testing.T) []evalSample {
	t.Helper()
	return loadEvalFile(t, "testdata/eval/corpus.jsonl")
}

// loadEvalFile reads one evaluation file.
func loadEvalFile(t *testing.T, path string) []evalSample {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open corpus: %v", err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Logf("close corpus: %v", err)
		}
	})
	var out []evalSample
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var s evalSample
		if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
			t.Fatalf("decode corpus line: %v", err)
		}
		for _, r := range s.Raw {
			s.Spans = append(s.Spans, Span{Start: r.Start, End: r.End, Type: r.Type})
		}
		out = append(out, s)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read corpus: %v", err)
	}
	return out
}

// nameCoverage counts the gold names of corpus that are replaced completely:
// every byte of the name except the blanks lies in a span. The type of the span
// does not count, a name tagged as an organization does not leave in clear text
// either.
func nameCoverage(t *testing.T, corpus []evalSample, detectors []Detector) (full, gold int) {
	t.Helper()
	for _, s := range corpus {
		covered := replacedBytes(t, detectors, s.Text)
		for _, w := range s.Spans {
			if w.Type != "NAME" {
				continue
			}
			gold++
			all := true
			for i := w.Start; i < w.End; i++ {
				all = all && (covered[i] || s.Text[i] == ' ')
			}
			if all {
				full++
			}
		}
	}
	return full, gold
}

// replacedBytes marks the bytes of text that lie in a span.
func replacedBytes(t *testing.T, detectors []Detector, text string) []bool {
	t.Helper()
	covered := make([]bool, len(text))
	for _, sp := range pipelineSpans(t, detectors, text) {
		for i := sp.Start; i < sp.End; i++ {
			covered[i] = true
		}
	}
	return covered
}

// wordsMaskedOutsideGold counts the words of corpus that are no part of a gold
// span and are nevertheless masked, and all such words.
func wordsMaskedOutsideGold(t *testing.T, corpus []evalSample, detectors []Detector) (masked, words int) {
	t.Helper()
	for _, s := range corpus {
		covered := replacedBytes(t, detectors, s.Text)
		from := 0
		for _, word := range strings.Fields(s.Text) {
			start := from + strings.Index(s.Text[from:], word)
			from = start + len(word)
			inGold, hit := false, false
			for _, w := range s.Spans {
				inGold = inGold || (w.Start < from && start < w.End)
			}
			if inGold {
				continue
			}
			words++
			for i := start; i < from; i++ {
				hit = hit || covered[i]
			}
			if hit {
				masked++
			}
		}
	}
	return masked, words
}

// pipelineSpans runs the detectors the way the request walker does: union of
// all spans, sorted, overlaps merged.
func pipelineSpans(t *testing.T, detectors []Detector, text string) []Span {
	t.Helper()
	var spans []Span
	for _, d := range detectors {
		found, err := d.Find(text)
		if err != nil {
			t.Fatalf("Find: %v", err)
		}
		spans = append(spans, found...)
	}
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].Start != spans[j].Start {
			return spans[i].Start < spans[j].Start
		}
		if spans[i].End != spans[j].End {
			return spans[i].End > spans[j].End
		}
		return spans[i].Type < spans[j].Type
	})
	return deOverlap(spans)
}

// typeScore counts exact span matches for one type.
type typeScore struct{ tp, fp, fn int }

func (s typeScore) precision() float64 {
	if s.tp+s.fp == 0 {
		return 1
	}
	return float64(s.tp) / float64(s.tp+s.fp)
}

func (s typeScore) recall() float64 {
	if s.tp+s.fn == 0 {
		return 1
	}
	return float64(s.tp) / float64(s.tp+s.fn)
}

// evalResult is the outcome of one detector configuration over the corpus.
type evalResult struct {
	byType map[string]*typeScore
	// byKind holds the recall of NAME spans per corpus kind.
	nameKnown, nameUnknown typeScore
	// hand aggregates all spans of the hand written samples.
	hand typeScore
	// official aggregates the samples built on independent vectors and the
	// formatting edge cases.
	official typeScore
	// namePartial counts expected NAME spans that any detected NAME span
	// overlaps, a lenient recall that credits half-masked names.
	namePartial typeScore
	negFP       int
	negWords    int
}

func runEval(t *testing.T, corpus []evalSample, detectors []Detector) evalResult {
	t.Helper()
	res := evalResult{byType: make(map[string]*typeScore)}
	score := func(typ string) *typeScore {
		if res.byType[typ] == nil {
			res.byType[typ] = &typeScore{}
		}
		return res.byType[typ]
	}
	for _, s := range corpus {
		got := pipelineSpans(t, detectors, s.Text)
		want := make(map[Span]bool, len(s.Spans))
		for _, w := range s.Spans {
			want[w] = true
		}
		matched := make(map[Span]bool)
		for _, g := range got {
			if want[g] {
				matched[g] = true
				score(g.Type).tp++
				continue
			}
			score(g.Type).fp++
			if isNegative(s.Kind) {
				res.negFP++
			}
			if strings.HasPrefix(s.Kind, "hand") {
				res.hand.fp++
			}
			if isIndependent(s.Kind) {
				res.official.fp++
			}
		}
		for _, w := range s.Spans {
			if matched[w] {
				if strings.HasPrefix(s.Kind, "hand") {
					res.hand.tp++
				}
				if isIndependent(s.Kind) {
					res.official.tp++
				}
				continue
			}
			score(w.Type).fn++
			if strings.HasPrefix(s.Kind, "hand") {
				res.hand.fn++
			}
			if isIndependent(s.Kind) {
				res.official.fn++
			}
		}
		if isNegative(s.Kind) {
			res.negWords += len(strings.Fields(s.Text))
		}
		for _, w := range s.Spans {
			if w.Type != "NAME" {
				continue
			}
			overlap := false
			for _, g := range got {
				if g.Type == "NAME" && g.Start < w.End && w.Start < g.End {
					overlap = true
				}
			}
			if overlap {
				res.namePartial.tp++
			} else {
				res.namePartial.fn++
			}
			ts := &res.nameKnown
			if s.Kind == "name-unknown" {
				ts = &res.nameUnknown
			}
			if matched[w] {
				ts.tp++
			} else {
				ts.fn++
			}
		}
	}
	return res
}

// isNegative reports whether the corpus kind has no expected spans.
func isNegative(kind string) bool {
	return kind == "negative" || kind == "hand-neg" || kind == "dev-neg"
}

// isIndependent reports whether the corpus kind holds samples built on
// published vectors or typed formatting variants rather than generator output.
func isIndependent(kind string) bool {
	return kind == "official" || kind == "format"
}

func (r evalResult) fpPer1k() float64 {
	if r.negWords == 0 {
		return 0
	}
	return float64(r.negFP) * 1000 / float64(r.negWords)
}

func (r evalResult) report(name string) string {
	var types []string
	for typ := range r.byType {
		types = append(types, typ)
	}
	sort.Strings(types)
	var b strings.Builder
	fmt.Fprintf(&b, "config %-14s negatives: %d false positives, %.1f per 1k words; NAME recall known %.3f unknown %.3f; NAME partial recall %.3f; hand written P %.3f R %.3f; independent vectors P %.3f R %.3f\n",
		name, r.negFP, r.fpPer1k(), r.nameKnown.recall(), r.nameUnknown.recall(), r.namePartial.recall(), r.hand.precision(), r.hand.recall(), r.official.precision(), r.official.recall())
	for _, typ := range types {
		s := r.byType[typ]
		fmt.Fprintf(&b, "  %-20s P %.3f R %.3f (tp %d fp %d fn %d)\n", typ, s.precision(), s.recall(), s.tp, s.fp, s.fn)
	}
	return b.String()
}

func evalDetectors(t *testing.T, name string) []Detector {
	t.Helper()
	switch name {
	case "legacy":
		d, err := NewRegexDetector(DefaultPatterns())
		if err != nil {
			t.Fatalf("NewRegexDetector: %v", err)
		}
		return []Detector{d}
	case "legacy+curated":
		d, err := NewRegexDetector(DefaultPatterns())
		if err != nil {
			t.Fatalf("NewRegexDetector: %v", err)
		}
		g, err := LoadGazetteerDetector(config.PIIGazetteerConfig{Packs: []string{"de-firstnames", "de-cities", "company-forms"}})
		if err != nil {
			t.Fatalf("LoadGazetteerDetector: %v", err)
		}
		return []Detector{d, g}
	case "rules":
		r, err := NewRulesDetector(RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
		if err != nil {
			t.Fatalf("NewRulesDetector: %v", err)
		}
		n, err := NewNameDetector(nil)
		if err != nil {
			t.Fatalf("NewNameDetector: %v", err)
		}
		return []Detector{r, n}
	case "rules+packs":
		r, err := NewRulesDetector(RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
		if err != nil {
			t.Fatalf("NewRulesDetector: %v", err)
		}
		g, err := LoadGazetteerDetector(config.PIIGazetteerConfig{Packs: largePacks})
		if err != nil {
			t.Fatalf("LoadGazetteerDetector: %v", err)
		}
		n, err := NewNameDetector(g.Lexicon())
		if err != nil {
			t.Fatalf("NewNameDetector: %v", err)
		}
		return []Detector{r, g, n}
	}
	t.Fatalf("unknown eval config %q", name)
	return nil
}

// evalThresholds are the minimum quality figures of a configuration. They sit
// a few points below the measured values so that an unrelated corpus
// regeneration does not flake, while a real regression still fails.
type evalThresholds struct {
	maxFPPer1k           float64
	structuredPrecision  float64
	structuredRecall     float64
	namePrecision        float64
	nameRecall           float64
	nameUnknownRecall    float64
	handPrecision        float64
	handRecall           float64
	nameKnownRecallFloor float64
}

// TestEval measures detection quality on the synthetic corpus and fails when a
// configuration drops below the thresholds. The corpus is generated by
// scripts/genpiieval; the measured numbers are documented in
// docs/security/pii.md. Run with -v to see the full tables.
func TestEval(t *testing.T) {
	corpus := loadEvalCorpus(t)
	results := map[string]evalResult{}
	for _, name := range []string{"legacy", "legacy+curated", "rules", "rules+packs"} {
		results[name] = runEval(t, corpus, evalDetectors(t, name))
		t.Log("\n" + results[name].report(name))
	}

	checks := map[string]evalThresholds{
		"rules": {
			maxFPPer1k: 2, structuredPrecision: 0.97, structuredRecall: 0.95,
			namePrecision: 0.95, nameRecall: 0.70, nameUnknownRecall: 0.80,
			handPrecision: 0.95, handRecall: 0.65, nameKnownRecallFloor: 0.60,
		},
		"rules+packs": {
			maxFPPer1k: 2, structuredPrecision: 0.97, structuredRecall: 0.95,
			namePrecision: 0.95, nameRecall: 0.90, nameUnknownRecall: 0.80,
			handPrecision: 0.90, handRecall: 0.85, nameKnownRecallFloor: 0.97,
		},
	}
	for name, th := range checks {
		res := results[name]
		if got := res.fpPer1k(); got > th.maxFPPer1k {
			t.Errorf("%s: %.1f false positives per 1k words on negatives, want <= %.1f", name, got, th.maxFPPer1k)
		}
		for typ, s := range res.byType {
			if typ == "NAME" {
				if s.precision() < th.namePrecision || s.recall() < th.nameRecall {
					t.Errorf("%s: NAME precision %.3f recall %.3f, want >= %.2f / %.2f", name, s.precision(), s.recall(), th.namePrecision, th.nameRecall)
				}
				continue
			}
			if s.precision() < th.structuredPrecision || s.recall() < th.structuredRecall {
				t.Errorf("%s: %s precision %.3f recall %.3f, want >= %.2f / %.2f", name, typ, s.precision(), s.recall(), th.structuredPrecision, th.structuredRecall)
			}
		}
		if got := res.nameUnknown.recall(); got < th.nameUnknownRecall {
			t.Errorf("%s: NAME recall for names no list knows %.3f, want >= %.2f", name, got, th.nameUnknownRecall)
		}
		if got := res.nameKnown.recall(); got < th.nameKnownRecallFloor {
			t.Errorf("%s: NAME recall for list names %.3f, want >= %.2f", name, got, th.nameKnownRecallFloor)
		}
		if res.hand.precision() < th.handPrecision || res.hand.recall() < th.handRecall {
			t.Errorf("%s: hand written precision %.3f recall %.3f, want >= %.2f / %.2f", name, res.hand.precision(), res.hand.recall(), th.handPrecision, th.handRecall)
		}
	}

	for name, res := range results {
		if name == "legacy" || name == "legacy+curated" {
			continue
		}
		if res.official.precision() < 0.95 || res.official.recall() < 0.95 {
			t.Errorf("%s: independent vectors precision %.3f recall %.3f, want >= 0.95", name, res.official.precision(), res.official.recall())
		}
		// Check digit types must be found on their own floor, so a loss in
		// one of them cannot hide behind the others.
		for _, typ := range []string{"IBAN", "CREDIT_CARD", "TAX_ID", "DE_SOCIAL_SECURITY", "DE_ID_CARD", "DE_PASSPORT", "DE_LANR", "DE_HEALTH_INSURANCE", "DE_VAT_ID", "DE_TAX_NUMBER"} {
			s := res.byType[typ]
			if s == nil || s.tp+s.fn == 0 {
				t.Errorf("%s: no corpus samples for %s", name, typ)
				continue
			}
			if s.recall() < 0.95 {
				t.Errorf("%s: %s recall %.3f, want >= 0.95", name, typ, s.recall())
			}
		}
	}

	legacy := results["legacy"]
	if results["rules"].hand.recall() <= legacy.hand.recall() {
		t.Errorf("rules must beat the legacy patterns on the hand written samples")
	}
}
