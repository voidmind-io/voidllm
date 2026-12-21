package pii

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

// ErrDetectorUnavailable is returned by the anonymization methods when model
// detection is configured but cannot be done: the helper is down, too slow,
// or returned something that violates the contract. The caller must not
// forward the request; it carries no content.
var ErrDetectorUnavailable = ner.ErrUnavailable

// ModelDetector detects names, organizations and places with a model. It
// receives all texts of one request at once and returns the validated spans
// per text, in the order of texts. Implementations must be safe for
// concurrent use.
type ModelDetector interface {
	// Detect returns the spans of every text. An error means detection was
	// not possible and must wrap ErrDetectorUnavailable.
	Detect(ctx context.Context, orgID string, texts []string) ([][]ner.Span, error)
}

// ModelOptions tunes how model spans are merged with the rule based ones.
type ModelOptions struct {
	// Lexicon holds the collision data for the common word filter. A nil
	// lexicon switches the filter off.
	Lexicon *Lexicon
	// CommonWordMinScore is the score from which a model NAME span that
	// consists of everyday words only, and has no other evidence, is kept.
	CommonWordMinScore float64
}

// errModelSpans is returned when the model spans do not fit the request
// texts. It never carries content.
var errModelSpans = errors.New("pii: model detection result does not match the request")

// WithModel adds model based detection to the engine. Every filter created
// afterwards runs the rule detectors as before and adds the spans of m. Call
// it once, before the engine serves requests.
func (e *Engine) WithModel(m ModelDetector, opts ModelOptions) *Engine {
	e.model = m
	e.modelOpts = opts
	return e
}

// commonWordPacks are the embedded packs whose collision marks feed the
// common word filter.
var commonWordPacks = []string{"de-firstnames-large", "en-firstnames", "de-surnames", "en-surnames"}

// NewCommonWordLexicon loads the word lists the common word filter needs: the
// large given name and family name packs with their marks for names that are
// also ordinary words. It is independent of the gazetteer settings and adds
// no detection by itself.
func NewCommonWordLexicon() (*Lexicon, error) {
	lex := newLexicon()
	for _, name := range commonWordPacks {
		g, err := loadEmbeddedPack(name)
		if err != nil {
			return nil, err
		}
		lex.add(g)
	}
	return lex, nil
}

// collectDetector records the texts the request walkers scan, without
// finding anything. Running a walker with it is the first pass of model
// detection: it gathers every text of the request without changing it.
type collectDetector struct {
	seen  map[string]struct{}
	texts []string
}

// Find records text and reports no span.
func (c *collectDetector) Find(text string) ([]Span, error) {
	if c.seen == nil {
		c.seen = make(map[string]struct{})
	}
	if _, ok := c.seen[text]; !ok {
		c.seen[text] = struct{}{}
		c.texts = append(c.texts, text)
	}
	return nil, nil
}

// NameBased marks the collector as name-based so the walkers do not feed it
// object keys and number literals.
func (c *collectDetector) NameBased() bool { return true }

// modelDetector serves the precomputed model spans of one request. The
// request walkers call Find with exactly the texts of the first pass.
type modelDetector struct {
	byText map[string][]Span
}

// Find returns the model spans of text. A text that was not part of the first
// pass is an error: the request must then not be forwarded.
func (d *modelDetector) Find(text string) ([]Span, error) {
	spans, ok := d.byText[text]
	if !ok {
		return nil, errModelSpans
	}
	return spans, nil
}

// NameBased marks the detector as name-based, see IsNameBased.
func (d *modelDetector) NameBased() bool { return true }

// walker runs one request walker with the given detectors. originals lists
// the original values replaced so far (used by the native walkers).
type walker func(detectors []Detector, originals func() []string) ([]byte, error)

// anonymize runs walk. Without a model detector that is one pass with the rule
// detectors. With one it is two: a collect pass gathers all texts, one model
// call checks the ones not cached, and the second pass anonymizes with the rule
// detectors and the model spans.
func (f *Filter) anonymize(ctx context.Context, walk walker) ([]byte, error) {
	if f.model == nil {
		return walk(f.detectors, f.originals)
	}
	col := &collectDetector{}
	if _, err := walk([]Detector{col}, func() []string { return nil }); err != nil {
		return nil, err
	}
	md, err := f.modelSpans(ctx, col.texts)
	if err != nil {
		return nil, err
	}
	detectors := make([]Detector, 0, len(f.detectors)+1)
	detectors = append(detectors, f.detectors...)
	detectors = append(detectors, md)
	return walk(detectors, f.originals)
}

// worthChecking reports whether text can hold an entity: it has at least two
// letters.
func worthChecking(text string) bool {
	letters := 0
	for _, r := range text {
		if unicode.IsLetter(r) {
			letters++
			if letters >= 2 {
				return true
			}
		}
	}
	return false
}

// modelSpans runs the model on texts and merges its spans with the request:
// the common word filter, precedence of structured identifiers, and
// propagation of names within the request.
func (f *Filter) modelSpans(ctx context.Context, texts []string) (*modelDetector, error) {
	byText := make(map[string][]Span, len(texts))
	send := make([]string, 0, len(texts))
	for _, t := range texts {
		byText[t] = nil
		if worthChecking(t) {
			send = append(send, t)
		}
	}
	if len(send) == 0 {
		return &modelDetector{byText: byText}, nil
	}
	res, err := f.model.Detect(ctx, f.orgID, send)
	if err != nil {
		return nil, err
	}
	if len(res) != len(send) {
		return nil, fmt.Errorf("%w: %w", ErrDetectorUnavailable, errModelSpans)
	}
	var names []string
	seenName := make(map[string]struct{})
	for i, t := range send {
		spans, err := f.refine(t, res[i])
		if err != nil {
			return nil, err
		}
		byText[t] = spans
		for _, s := range spans {
			if s.Type != "NAME" {
				continue
			}
			v := strings.TrimSpace(t[s.Start:s.End])
			if utf8.RuneCountInString(v) < minPropagatedRunes || !worthChecking(v) {
				continue
			}
			if _, dup := seenName[v]; !dup {
				seenName[v] = struct{}{}
				names = append(names, v)
			}
		}
	}
	if err := propagateNames(byText, names); err != nil {
		return nil, err
	}
	return &modelDetector{byText: byText}, nil
}

// minPropagatedRunes is the shortest name that is looked for in the other
// texts of a request.
const minPropagatedRunes = 3

// refine turns the validated model spans of one text into pii spans: spans
// the common word filter rejects are dropped, and spans that overlap a
// structured identifier (checksum validated or fixed format types) give up
// the overlapping bytes, so the identifier keeps its type.
func (f *Filter) refine(text string, spans []ner.Span) ([]Span, error) {
	if len(spans) == 0 {
		return nil, nil
	}
	ev := &evidence{f: f, text: text}
	kept := make([]ner.Span, 0, len(spans))
	for _, s := range spans {
		if s.Start < 0 || s.Start >= s.End || s.End > len(text) {
			return nil, fmt.Errorf("%w: %w", ErrDetectorUnavailable, errModelSpans)
		}
		keep, err := ev.keep(s)
		if err != nil {
			return nil, err
		}
		if keep {
			kept = append(kept, s)
		}
	}
	if len(kept) == 0 {
		return nil, nil
	}
	structured, err := structuredSpansExact(f.detectors, text)
	if err != nil {
		return nil, err
	}
	var out []Span
	for _, s := range kept {
		for _, piece := range subtractSpans(Span{Start: s.Start, End: s.End, Type: s.Type}, structured) {
			if trimmed, ok := trimSpan(text, piece); ok {
				out = append(out, trimmed)
			}
		}
	}
	return out, nil
}

// structuredSpansExact returns the spans of the structured identifier
// detectors (every detector that is not name based) with offsets into text.
func structuredSpansExact(detectors []Detector, text string) ([]Span, error) {
	var out []Span
	for _, d := range detectors {
		if IsNameBased(d) {
			continue
		}
		found, err := d.Find(text)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

// subtractSpans returns the parts of s that no span of cut covers.
func subtractSpans(s Span, cut []Span) []Span {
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

// trimSpan shrinks s to its first and last letter or digit. It reports false
// when s holds none.
func trimSpan(text string, s Span) (Span, bool) {
	part := text[s.Start:s.End]
	start := strings.IndexFunc(part, isWordRune)
	if start < 0 {
		return Span{}, false
	}
	end := strings.LastIndexFunc(part, isWordRune)
	_, size := utf8.DecodeRuneInString(part[end:])
	return Span{Start: s.Start + start, End: s.Start + end + size, Type: s.Type}, true
}

// evidence decides whether a model NAME span stays, lazily computing what the
// decision needs for one text.
type evidence struct {
	f      *Filter
	text   string
	toks   []nameTok
	toksOK bool
	base   []Span
	baseOK bool
}

// keep reports whether the model span s is kept. Only NAME spans below the
// common word score whose every word is an ordinary word that is also a name
// are put to the test; they stay when another detector found something
// there, or a clean given name or family name stands next to them.
func (e *evidence) keep(s ner.Span) (bool, error) {
	lex := e.f.modelOpts.Lexicon
	if s.Type != "NAME" || lex.empty() || s.Score >= e.f.modelOpts.CommonWordMinScore {
		return true, nil
	}
	words := tokenizeWords(e.text[s.Start:s.End])
	if len(words) == 0 {
		return true, nil
	}
	for _, w := range words {
		flags := lex.lookup(lowerASCIIOrFold(e.text[s.Start+w.start : s.Start+w.end]))
		if flags&(lexFirstColl|lexSurnameColl) == 0 {
			return true, nil
		}
	}
	hit, err := e.otherDetectorHit(s)
	if err != nil || hit {
		return hit, err
	}
	return e.neighborEvidence(s), nil
}

// otherDetectorHit reports whether a rule, the gazetteer or the name rules
// found something that overlaps s.
func (e *evidence) otherDetectorHit(s ner.Span) (bool, error) {
	if !e.baseOK {
		for _, d := range e.f.detectors {
			found, err := d.Find(e.text)
			if err != nil {
				return false, err
			}
			e.base = append(e.base, found...)
		}
		e.baseOK = true
	}
	for _, b := range e.base {
		if b.Start < s.End && s.Start < b.End {
			return true, nil
		}
	}
	return false, nil
}

// neighborEvidence reports whether a capitalized word that is a clean given
// name or family name (not also an ordinary word) stands directly before or
// after s, separated by a single space.
func (e *evidence) neighborEvidence(s ner.Span) bool {
	if !e.toksOK {
		e.toks = tokenizeWords(e.text)
		e.toksOK = true
	}
	lex := e.f.modelOpts.Lexicon
	clean := func(t nameTok) bool {
		if !t.capital || t.allCaps || t.numeric {
			return false
		}
		flags := lex.lookup(lowerASCIIOrFold(e.text[t.start:t.end]))
		name := flags&(lexFirst|lexSurname) != 0
		return name && flags&(lexFirstColl|lexSurnameColl) == 0
	}
	for _, t := range e.toks {
		if t.end == s.Start-1 && e.text[t.end] == ' ' && clean(t) {
			return true
		}
		if t.start == s.End+1 && e.text[s.End] == ' ' && clean(t) {
			return true
		}
	}
	return false
}

// propagateNames adds, to every text, the exact occurrences of the names the
// model found anywhere in the request. A name that was caught in one message
// and missed in another would let the provider link the plaintext to the
// pseudonym. An occurrence counts when it does not touch a letter or digit.
func propagateNames(byText map[string][]Span, names []string) error {
	if len(names) == 0 {
		return nil
	}
	terms := make([]acTerm, len(names))
	for i, n := range names {
		terms[i] = acTerm{norm: n, typ: "NAME"}
	}
	matcher, err := newACMatcher(terms)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrDetectorUnavailable, errModelSpans)
	}
	texts := make([]string, 0, len(byText))
	for t := range byText {
		texts = append(texts, t)
	}
	sort.Strings(texts)
	for _, t := range texts {
		runes := []rune(t)
		offsets := make([]int, len(runes)+1)
		pos := 0
		for i, r := range runes {
			offsets[i] = pos
			pos += utf8.RuneLen(r)
		}
		offsets[len(runes)] = pos
		if len(t) != pos {
			// Invalid UTF-8 in the text: rune offsets cannot be trusted.
			return errors.New("pii: request text is not valid UTF-8")
		}
		for _, m := range matcher.match(runes) {
			if m.startRune > 0 && isWordRune(runes[m.startRune-1]) {
				continue
			}
			if m.endRune < len(runes) && isWordRune(runes[m.endRune]) {
				continue
			}
			byText[t] = append(byText[t], Span{Start: offsets[m.startRune], End: offsets[m.endRune], Type: "NAME"})
		}
	}
	return nil
}
