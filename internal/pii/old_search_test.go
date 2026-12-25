package pii

// The address search and the overlap rule of the rules detector are compared
// with the ones before them, which are written out here: nothing that was
// masked may be left in the text.
//
// One exception is known and not part of the comparison: the windows of the old
// search cut a domain that is longer than the 255 bytes a domain can have, and
// could then find an address in the cut off start of it that the whole text
// does not hold (for example one of 271 bytes that ends in a digit).

import (
	"context"
	"encoding/json"
	"math/rand"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// oldRules is the rules detector with the search for addresses on windows of 80
// bytes before and 270 bytes after every '@', and without joining overlaps.
type oldRules struct{ d *RulesDetector }

func (o oldRules) candidates(text string) []candidate {
	var cands []candidate
	sc := newScanState(text)
	for _, g := range o.d.groups {
		emit := func(start, end int) int {
			reported, accepted := end, false
			for _, u := range g.users {
				if u.guard != nil && !u.guard(text, start, end) {
					continue
				}
				if c, ok := o.d.recs[u.rec].score(text, start, end, u.score, u.rec); ok {
					cands = append(cands, c)
					if !accepted || c.end > reported {
						reported = c.end
					}
					accepted = true
				}
			}
			if !accepted && g.retryInside {
				return start + 1
			}
			return reported
		}
		if g.kind != scanEmail {
			g.scan(text, sc, emit)
			continue
		}
		var windows []window
		for off := 0; off < len(text); {
			i := strings.IndexByte(text[off:], '@')
			if i < 0 {
				break
			}
			at := off + i
			windows = mergeWindow(windows, window{start: snapLeft(text, at-80), end: snapRight(text, at+270)})
			off = at + 1
		}
		for _, w := range windows {
			for pos := w.start; pos < w.end; {
				loc := oldEmailRe.FindStringIndex(text[pos:w.end])
				if loc == nil {
					break
				}
				emit(pos+loc[0], pos+loc[1])
				pos += loc[1]
			}
		}
	}
	if o.d.ipLayers != 0 {
		cands = appendIPCandidates(cands, text, len(o.d.recs), sc)
	}
	return cands
}

// Find returns what the rules detector returned.
func (o oldRules) Find(text string) ([]Span, error) {
	cands := o.candidates(text)
	if o.d.layers == 1 {
		return resolveCandidates(absorbOverlaps(cands), len(text)), nil
	}
	var spans []Span
	for layer := range o.d.layers {
		var own []candidate
		for _, c := range cands {
			layers := o.d.ipLayers
			if c.order < len(o.d.recs) {
				layers = o.d.recs[c.order].layers
			}
			if layers&(1<<layer) != 0 {
				own = append(own, c)
			}
		}
		spans = append(spans, resolveCandidates(absorbOverlaps(own), len(text))...)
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
	return deOverlap(spans), nil
}

// oldNames is the name detector with one search of the old expression over the
// whole text for both the skipped ranges and the words of local parts.
type oldNames struct{ d *NameDetector }

func (o oldNames) scanEmails(st *nameState) {
	for _, loc := range oldEmailRe.FindAllStringIndex(st.text, -1) {
		st.emails = append(st.emails, window{loc[0], loc[1]})
		local, _, _ := strings.Cut(st.text[loc[0]:loc[1]], "@")
		st.seedEmailLocal(local)
	}
}

// Find returns the name spans of text.
func (o oldNames) Find(text string) ([]Span, error) { return o.findLearning(text, nil), nil }

func (o oldNames) findLearning(text string, learned map[string]bool) []Span {
	st := o.d.newNameState(text)
	if len(text) < 4 || st == nil {
		return nil
	}
	o.scanEmails(st)
	st.applyTitles()
	st.applyCues()
	st.applyFirstNames()
	for w, v := range st.seeds {
		if learned != nil {
			learned[w] = v
		}
	}
	st.propagate()
	if len(st.spans) == 0 {
		return nil
	}
	return mergeSpans(nil, st.spans)
}

func (o oldNames) findLearned(text string, learned map[string]bool) []Span {
	st := o.d.newNameState(text)
	if st == nil {
		return nil
	}
	st.seeds = learned
	o.scanEmails(st)
	st.propagate()
	return st.spans
}

// NameBased marks the detector as name-based.
func (o oldNames) NameBased() bool { return true }

// maskedSpans returns what a request walker masks in content with detectors.
func maskedSpans(t *testing.T, detectors []Detector, content string) []Span {
	t.Helper()
	views, err := textViews(content)
	if err != nil {
		t.Fatal(err)
	}
	var spans []Span
	if len(views) > 1 {
		found, err := findEscaped(views, detectors)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range found {
			spans = append(spans, s.Span)
		}
		return spans
	}
	for _, d := range detectors {
		found, err := d.Find(content)
		if err != nil {
			t.Fatal(err)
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

var sentPseudonymRe = regexp.MustCompile(`PII_[A-Z0-9]{2}_[0-9a-f]{24}`)

// writtenRe matches a character written as \uXXXX.
var writtenRe = regexp.MustCompile(`\\u[0-9a-fA-F]{4}`)

// comparedForm returns s as it is compared with the restored form of content. An
// address is restored in the case it was first seen in. Where content holds a
// written escape, a value that is masked whole, such as an address with an
// escaped letter, is restored as the characters it stands for, so escapes are
// written out and backslashes left aside there.
func comparedForm(s, content string) string {
	if writtenRe.MatchString(content) {
		s = writtenRe.ReplaceAllStringFunc(s, func(esc string) string {
			// The pattern admits only hexadecimal digits.
			n, err := strconv.ParseUint(esc[2:], 16, 32)
			if err != nil {
				return esc
			}
			return string(rune(n))
		})
		s = strings.ReplaceAll(s, `\`, "")
	}
	return strings.ToLower(s)
}

// sameDocument reports whether a and b are the same JSON document as content,
// with the strings that hold a document themselves compared as documents.
func sameDocument(a, b, content string) bool {
	x, okA := decodeDocument(a, content)
	y, okB := decodeDocument(b, content)
	return okA && okB && reflect.DeepEqual(x, y)
}

// decodeDocument decodes a JSON object and the objects serialized in it.
func decodeDocument(s, content string) (map[string]any, bool) {
	var doc map[string]any
	if !strings.HasPrefix(s, "{") || json.Unmarshal([]byte(s), &doc) != nil {
		return nil, false
	}
	for k, v := range doc {
		if text, ok := v.(string); ok {
			if inner, ok := decodeDocument(text, content); ok {
				doc[k] = inner
				continue
			}
			doc[k] = comparedForm(text, content)
		}
	}
	return doc, true
}

// comparedBody anonymizes a request with contents as its messages and returns,
// per message, which bytes were masked and what restoring the body that goes
// out gives. It checks that this body is the content with exactly these bytes
// replaced, and that no pseudonym is left after restoring.
func comparedBody(t *testing.T, engine *Engine, contents []string) (masked [][]Span, restored []string) {
	t.Helper()
	messages := make([]any, len(contents))
	for i, c := range contents {
		messages[i] = map[string]string{"role": "user", "content": c}
	}
	body, err := json.Marshal(map[string]any{"model": "m", "messages": messages})
	if err != nil {
		t.Fatal(err)
	}
	f := engine.NewFilter(testOrgID)
	out := mustAnonymize(t, f, body)
	var sent struct {
		Messages []struct{ Content string }
	}
	if err := json.Unmarshal(out, &sent); err != nil {
		t.Fatal(err)
	}

	detectors := engine.NewFilter(testOrgID).detectors
	if f.model != nil {
		var texts []string
		for _, c := range contents {
			decoded, err := decodedText(c)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(texts, decoded) {
				texts = append(texts, decoded)
			}
		}
		md, err := f.modelSpans(context.Background(), detectors, texts)
		if err != nil {
			t.Fatal(err)
		}
		detectors = append(slices.Clone(detectors), md)
	}
	var back struct {
		Messages []struct{ Content string }
	}
	if err := json.Unmarshal(f.RestoreChat(out), &back); err != nil {
		t.Fatal(err)
	}
	masked = make([][]Span, len(contents))
	restored = make([]string, len(contents))
	for i, c := range contents {
		masked[i] = maskedSpans(t, detectors, c)
		var expr strings.Builder
		expr.WriteString(`\A`)
		cursor := 0
		for _, s := range masked[i] {
			expr.WriteString(regexp.QuoteMeta(c[cursor:s.Start]))
			expr.WriteString(sentPseudonymRe.String())
			cursor = s.End
		}
		expr.WriteString(regexp.QuoteMeta(c[cursor:]) + `\z`)
		if !regexp.MustCompile(expr.String()).MatchString(sent.Messages[i].Content) {
			t.Fatalf("%+q went out as %+q, not with %v replaced", c, sent.Messages[i].Content, masked[i])
		}
		restored[i] = back.Messages[i].Content
		if sentPseudonymRe.MatchString(restored[i]) {
			t.Fatalf("%+q: a pseudonym is left in %+q", c, restored[i])
		}
		if strings.IndexByte(c, '\\') < 0 && !strings.EqualFold(restored[i], c) {
			t.Fatalf("restored %+q, sent %+q", restored[i], c)
		}
	}
	return masked, restored
}

// lostByte returns the first byte of content that is in old and not in now.
func lostByte(old, now []Span) (int, bool) {
	for _, o := range old {
		for i := o.Start; i < o.End; i++ {
			if !slices.ContainsFunc(now, func(s Span) bool { return s.Start <= i && i < s.End }) {
				return i, true
			}
		}
	}
	return 0, false
}

type comparedEngines struct{ old, now, oldModel, nowModel *Engine }

func newComparedEngines(t *testing.T, opts RulesOptions) comparedEngines {
	t.Helper()
	rules := newTestRules(t, opts)
	names, err := NewNameDetector(nil)
	if err != nil {
		t.Fatal(err)
	}
	// The model knows a few names, also in the spelling of address words. It
	// finds them only next to an '@', so that the other texts depend on the
	// search for names found elsewhere, as they do when a model misses one.
	model := &fakeModel{
		rules: []rule{{"Kowalzik", "NAME", 0.9}, {"andr\u00e9", "NAME", 0.9}, {"Quast\u00fc", "NAME", 0.9}},
		mutate: func(texts []string, out [][]ner.Span) [][]ner.Span {
			for i, text := range texts {
				if !strings.Contains(text, "@") {
					out[i] = nil
				}
			}
			return out
		},
	}
	before := []Detector{oldRules{rules}, oldNames{names}}
	now := []Detector{rules, names}
	return comparedEngines{
		old:      NewEngine(testSecret, before),
		now:      NewEngine(testSecret, now),
		oldModel: NewEngine(testSecret, before).WithModel(model, ModelOptions{}),
		nowModel: NewEngine(testSecret, now).WithModel(model, ModelOptions{}),
	}
}

func (e comparedEngines) check(t *testing.T, contents []string) (oldBytes int) {
	t.Helper()
	for _, pair := range [][2]*Engine{{e.old, e.now}, {e.oldModel, e.nowModel}} {
		old, oldBack := comparedBody(t, pair[0], contents)
		now, nowBack := comparedBody(t, pair[1], contents)
		for i, c := range contents {
			// A JSON document that came back as the same document still does,
			// and byte for byte where the masked bytes are the same. Where
			// more is masked, a value written escaped may come back decoded.
			if json.Valid([]byte(c)) && (slices.Equal(old[i], now[i]) && oldBack[i] == c && comparedForm(nowBack[i], c) != comparedForm(c, c) || sameDocument(oldBack[i], c, c) && !sameDocument(nowBack[i], c, c)) {
				t.Fatalf("model %v, %+q of %+q: restored %+q, before %+q", pair[0].model != nil, c, contents, nowBack[i], oldBack[i])
			}
			if at, lost := lostByte(old[i], now[i]); lost {
				t.Fatalf("model %v, %+q of %+q: byte %d (%+q) was masked and is not: old %v, now %v",
					pair[0].model != nil, c, contents, at, c[at:], old[i], now[i])
			}
			for _, s := range old[i] {
				oldBytes += s.End - s.Start
			}
		}
	}
	return oldBytes
}

var comparedOptions = []RulesOptions{
	{}, {Checksums: true}, {GermanIDs: true}, {IPAddresses: true},
	{Checksums: true, GermanIDs: true}, {Checksums: true, IPAddresses: true}, {GermanIDs: true, IPAddresses: true},
	{Checksums: true, GermanIDs: true, IPAddresses: true},
	{Inherited: piipolicy.RuleSets(0).With(piipolicy.Rules{Checksums: true, GermanIDs: true})},
	{Checksums: true, Inherited: piipolicy.RuleSets(0).With(piipolicy.Rules{IPAddresses: true})},
}

func TestOldSearch_FixedCases(t *testing.T) {
	t.Parallel()
	texts := []string{
		"Visa 4111111111111111\u00fcalice@example.com",
		"Visa a@b.de@4111111111111111.de",
		"030 12345678\u00fcanna@example.com",
		"030 123 456 78\u00fca@b.de",
		"l\u00e9anna.kowalzik@example.com. Kowalzik",
		"\u00fc+jens.kowalzik@example.com. Kowalzik",
		"ren\u00e9.kowalzik@example.com und j\u00fcrgen.kowalzik@example.com. Kowalzik",
		"Anna Kowalzik_\u00fc@example.com. Kowalzik",
		"andr\u00e9.kowalzik@example.com",
		`Visa 4111111111111111\u00fcalice@example.com`,
		`030 12345678\u00fcanna@example.com`,
		`030 123 456 78\u00fca@b.de`,
		`l\u00e9anna.kowalzik@example.com. Kowalzik`,
		`{"a":"\u00fc+jens.kowalzik@example.com. Kowalzik"}`,
		// An escape in front of an address, with a longer address further on.
		`\n@example.comDr.@m\u00fcller-bau.de`,
		`\u0040@example.com-Anna@m\u00fcller-bau.de`,
		`{"x":"\n@4111111111111111.de"}`,
		`{"x":"\n@m\u00fcller-bau.de","y":"\t4111111111111111\n@example.com"}`,
		"Visa 4111111111111111.Kowalzik@example.com",
		"030 12345678.Kowalzik@example.com",
		"DE89370400440532013000.Kowalzik@example.com",
		"4111111111111111.Herr.Kowalzik@example.com",
	}
	for _, opts := range comparedOptions {
		e := newComparedEngines(t, opts)
		for _, text := range texts {
			e.check(t, []string{text, "frag andr\u00e9 und Quast\u00fc"})
			e.check(t, []string{text, "Kowalzik"})
		}
	}
	// The words the old, shorter local part taught are still learned.
	names, err := NewNameDetector(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{texts[4], texts[5]} {
		spans, err := names.Find(text)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(spans, Span{Start: len(text) - len("Kowalzik"), End: len(text), Type: "NAME"}) {
			t.Errorf("%+q: the family name is not masked: %v", text, spans)
		}
	}
}

var comparedAtoms = []string{
	"4111111111111111", "4111 1111 1111 1111", "030 12345678", "030 123 456 78", "+49 170 1234567", "0170", "1234567",
	"DE89370400440532013000", "DE89 3704 0044 0532 0130 00", "86095742719", "10.1.2.3", "PLZ 10115", "HRB 12345",
	"alice@example.com", "a@b.de", "anna@", "@", "@", "@example.com", "@4111111111111111.de", "@m\u00fcller-bau.de", ".de", ".com",
	"Anna", "anna", "Kowalzik", "kowalzik", "jens", "l\u00e9anna", "andr\u00e9", "Quast\u00fc", "Herr ", "Dr.", "mein Name ist ", "Kontakt: ",
	"\u00fc", "u\u0308", "\u00e9", "e\u0301", "\u00dc", "\u8bf7", "\uc73c\ub85c",
	" ", " ", " ", ".", ".", "-", "+", "_", "%", ", ", ": ", "\n",
}

var comparedEscapes = []string{`\u00fc`, `\u00e9`, `e\u0301`, `\n`, `\t`, `\"`, `\\`, `\u0040`, `\u0020`, `\u0034`}

func TestOldSearch_NothingLost(t *testing.T) {
	t.Parallel()
	engines := make([]comparedEngines, len(comparedOptions))
	for i, opts := range comparedOptions {
		engines[i] = newComparedEngines(t, opts)
	}
	rng := rand.New(rand.NewSource(12))
	escaped := append(slices.Clone(comparedAtoms), comparedEscapes...)
	escaped = append(escaped, comparedEscapes...)
	text := func() string {
		atoms := comparedAtoms
		if rng.Intn(3) == 0 {
			atoms = escaped
		}
		var b strings.Builder
		for range 1 + rng.Intn(9) {
			b.WriteString(atoms[rng.Intn(len(atoms))])
		}
		if rng.Intn(4) != 0 {
			return b.String()
		}
		// Serialized JSON, once or twice.
		doc, err := json.Marshal(map[string]string{"x": b.String(), "y": atoms[rng.Intn(len(atoms))]})
		if err != nil {
			t.Fatal(err)
		}
		if rng.Intn(4) == 0 {
			if doc, err = json.Marshal(map[string]string{"doc": string(doc)}); err != nil {
				t.Fatal(err)
			}
		}
		return string(doc)
	}
	masked := 0
	for range comparedBodies {
		masked += engines[rng.Intn(len(engines))].check(t, []string{text(), text()})
	}
	if masked < 20*comparedBodies {
		t.Fatalf("only %d masked bytes, the texts do not test much", masked)
	}
}

// TestOldSearch_JoinedSpans checks the two cases by their output.
func TestOldSearch_JoinedSpans(t *testing.T) {
	t.Parallel()
	e := newComparedEngines(t, RulesOptions{Checksums: true, GermanIDs: true, IPAddresses: true})
	// A name the model found under a number joined to an address is masked in
	// the other messages too.
	for _, first := range []string{
		"Visa 4111111111111111.Kowalzik@example.com",
		"030 12345678.Kowalzik@example.com",
		"DE89370400440532013000.Kowalzik@example.com",
	} {
		masked, _ := comparedBody(t, e.nowModel, []string{first, "Kowalzik"})
		if !slices.Equal(masked[1], []Span{{Start: 0, End: len("Kowalzik"), Type: "NAME"}}) {
			t.Errorf("after %q the name is masked as %v", first, masked[1])
		}
	}
	// The name rules learn from such an address what they learned before.
	for _, first := range []string{
		"4111111111111111.hans.mueller@example.com",
		"030 12345678.hans.mueller@example.com",
		"DE89370400440532013000.hans.mueller@example.com",
		"Visa 4111111111111111.Herr.Kowalzik@example.com",
	} {
		e.check(t, []string{first, "Hans Mueller und Kowalzik"})
	}
	// An escaped line break in front of a joined span stays.
	content := `{"x":"\n@4111111111111111.de"}`
	if _, restored := comparedBody(t, e.now, []string{content}); restored[0] != content {
		t.Errorf("restored %q, sent %q", restored[0], content)
	}
}
