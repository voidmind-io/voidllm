package pii

// The faster forms of the name cue search, the cutting of model spans and the
// repeated rule search are compared with the plain ones.

import (
	"context"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// applyCuesPlain compares every cue with every word.
func applyCuesPlain(st *nameState) {
	for i := 0; i < len(st.toks); i++ {
		for _, cue := range cuePhrases {
			if st.low[i] != cue.words[0] {
				continue
			}
			last, ok := st.matchCue(i, cue)
			if !ok {
				continue
			}
			if st.cueName(last, cue) {
				break
			}
		}
	}
}

func TestApplyCues_SameAsComparingEveryCue(t *testing.T) {
	t.Parallel()
	d := newTestNames(t)
	atoms := []string{"Anna", "Quastmeier", "und", "Berlin", " ", " ", " ", " ", ".", ": ", ", ", "\n", "-", "MÜLLER", "Dr."}
	for _, cue := range cuePhrases {
		for _, w := range cue.words {
			atoms = append(atoms, w, strings.ToUpper(w[:1])+w[1:])
		}
		atoms = append(atoms, strings.Join(cue.words, " "), strings.Join(cue.words, ". ")+".")
	}
	rng := rand.New(rand.NewSource(3))
	spans := 0
	for range 30000 {
		var b strings.Builder
		for range rng.Intn(20) {
			b.WriteString(atoms[rng.Intn(len(atoms))])
			if rng.Intn(2) == 0 {
				b.WriteByte(' ')
			}
		}
		text := b.String()
		fast, plain := d.newNameState(text), d.newNameState(text)
		if fast == nil {
			continue
		}
		fast.applyCues()
		applyCuesPlain(plain)
		if !slices.Equal(fast.spans, plain.spans) || !slices.Equal(fast.used, plain.used) {
			t.Fatalf("%q: %v, plain %v", text, fast.spans, plain.spans)
		}
		spans += len(plain.spans)
	}
	if spans < 1000 {
		t.Fatalf("only %d spans, the texts do not test much", spans)
	}
}

// subtractSpansPlain rebuilds the pieces for every cut.
func subtractSpansPlain(s Span, cut []Span) []Span {
	pieces := []Span{s}
	for _, c := range cut {
		var next []Span
		for _, p := range pieces {
			if c.End <= p.Start || p.End <= c.Start {
				next = append(next, p)
				continue
			}
			if p.Start < c.Start {
				next = append(next, Span{Start: p.Start, End: c.Start, Type: p.Type})
			}
			if c.End < p.End {
				next = append(next, Span{Start: c.End, End: p.End, Type: p.Type})
			}
		}
		pieces = next
	}
	return pieces
}

func TestSubtractSpans_SameAsRebuildingForEveryCut(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewSource(4))
	span := func() Span {
		start := rng.Intn(60)
		return Span{Start: start, End: start + rng.Intn(15), Type: "NAME"}
	}
	for range 100000 {
		s := span()
		cut := make([]Span, rng.Intn(8))
		for i := range cut {
			cut[i] = span()
		}
		if got, want := subtractSpans(s, cut), subtractSpansPlain(s, cut); !slices.Equal(got, want) {
			t.Fatalf("subtractSpans(%v, %v) = %v, want %v", s, cut, got, want)
		}
	}
}

// TestReuseRules_SameFindings asks the reusing detector twice for every text,
// and changes what it got in between, as a caller may.
func TestReuseRules_SameFindings(t *testing.T) {
	t.Parallel()
	rules := newTestRules(t, RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
	reused := reuseRules([]Detector{rules})[0]
	if IsNameBased(reused) {
		t.Fatal("the reusing detector is name based")
	}
	if _, ok := reused.(allFinder); !ok {
		t.Fatal("the reusing detector lost FindAll")
	}
	atoms := []string{"anna@example.com ", "DE89370400440532013000 ", "PLZ 10115 ", "+49 170 1234567 ", "10.1.2.3 ", "und ", "4111 1111 1111 1111 ", `\n`}
	rng := rand.New(rand.NewSource(6))
	for range 2000 {
		var b strings.Builder
		for range rng.Intn(6) {
			b.WriteString(atoms[rng.Intn(len(atoms))])
		}
		text := b.String()
		want, err := rules.Find(text)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			got, err := reused.Find(text)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("%q: %v, want %v", text, got, want)
			}
			for i := range got {
				got[i] = Span{}
			}
		}
	}
}

// TestReuseRules_SearchesEveryTextOnce counts the searches of a request with
// the model on. The precedence step and the second pass both ask the rules.
func TestReuseRules_SearchesEveryTextOnce(t *testing.T) {
	t.Parallel()
	searches := 0
	// The guard of this recognizer runs once for every search of a text that
	// holds the marker.
	rules, err := newRulesDetectorFromSpecs([]recSpec{{typ: "CUSTOM", patterns: []specPattern{{
		expr: `MARK`, score: 1, scan: scanWhole,
		guard: func(string, int, int) bool { searches++; return true },
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(testSecret, []Detector{rules}).WithModel(&fakeModel{}, ModelOptions{})
	body := []byte(`{"model":"m","messages":[{"role":"user","content":"MARK one"},{"role":"user","content":"MARK two"}]}`)
	if _, err := engine.NewFilter("org").AnonymizeJSONContext(context.Background(), body); err != nil {
		t.Fatal(err)
	}
	if searches != 2 {
		t.Fatalf("%d searches for 2 texts", searches)
	}

	searches = 0
	reusing := reuseRules([]Detector{rules})[0]
	for range 3 {
		if _, err := reusing.(allFinder).FindAll("MARK"); err != nil {
			t.Fatal(err)
		}
		if _, err := reusing.Find("MARK"); err != nil {
			t.Fatal(err)
		}
	}
	// One for FindAll and one for Find, which in this detector calls the
	// FindAll of the rules and not the reusing one.
	if searches != 2 {
		t.Fatalf("%d searches, want one for Find and one for FindAll", searches)
	}
}

// TestReuseRules_LivesWithOneRequest checks that a filter does not keep what
// the rules found, and that its own detectors stay as they are.
func TestReuseRules_LivesWithOneRequest(t *testing.T) {
	t.Parallel()
	f := modelEngine(t, &fakeModel{}, ModelOptions{}).NewFilter("org")
	before := slices.Clone(f.detectors)
	if _, err := f.AnonymizeJSONContext(context.Background(), []byte(`{"model":"m","messages":[{"role":"user","content":"anna@example.com"}]}`)); err != nil {
		t.Fatal(err)
	}
	for i, d := range f.detectors {
		if d != before[i] {
			t.Fatalf("detector %d of the filter changed", i)
		}
		if _, ok := d.(reusedRules); ok {
			t.Fatal("the filter keeps the findings of a request")
		}
	}
}
