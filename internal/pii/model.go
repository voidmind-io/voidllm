package pii

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

// ErrDetectorUnavailable is returned by the anonymization methods when model
// detection is configured but cannot be done: the helper is down, too slow,
// or returned something that violates the contract. The caller must not
// forward the request; it carries no content.
var ErrDetectorUnavailable = ner.ErrUnavailable

// ErrDetectorLicenseRequired is returned when model detection is refused for
// lack of a license. It wraps ErrDetectorUnavailable.
var ErrDetectorLicenseRequired = ner.ErrLicenseRequired

// ModelDetector detects names, organizations and places with a model. It
// receives all texts of one request at once and returns the validated spans
// per text, in the order of texts. Implementations must be safe for
// concurrent use.
type ModelDetector interface {
	// Detect returns the spans of every text. An error means detection was
	// not possible and must wrap ErrDetectorUnavailable.
	Detect(ctx context.Context, orgID string, texts []string) ([][]ner.Span, error)
}

// ScopedModelDetector is a ModelDetector that takes per-call options: the
// minimum score and the cache scope of the PII policy a request runs under.
// ner.Service implements it.
type ScopedModelDetector interface {
	ModelDetector
	// DetectWith is Detect under the given options.
	DetectWith(ctx context.Context, orgID string, opts ner.DetectOptions, texts []string) ([][]ner.Span, error)
}

// ModelOptions tunes how model spans are merged with the rule based ones.
type ModelOptions struct {
	// Lexicon holds the collision data for the common word filter. A nil
	// lexicon switches the filter off.
	Lexicon *Lexicon
	// CommonWordMinScore is the score from which a model NAME span that
	// consists of everyday words only, and has no other evidence, is kept.
	CommonWordMinScore float64
	// NeverMask lists words and phrases that never count as model hits. It
	// applies to model spans only, never to rule or checksum spans.
	NeverMask *NeverMask
	// DisableContextRule switches the determiner context rule off. The
	// stoplist and the common word score rule stay.
	DisableContextRule bool
}

// Bounds of the never_mask list.
const (
	// MaxNeverMaskTerms is the largest number of never_mask entries.
	MaxNeverMaskTerms = 1000
	// MaxNeverMaskRunes is the longest never_mask entry in characters.
	MaxNeverMaskRunes = 100
)

// NeverMask is a set of words and phrases, matched case-insensitively as whole
// words, that never count as model hits. It is read-only and safe for
// concurrent use.
type NeverMask struct {
	matcher *acMatcher
}

// NewNeverMask compiles the terms. An entry must not be empty and must not
// exceed MaxNeverMaskRunes characters, and there may be at most
// MaxNeverMaskTerms entries. No terms give a nil NeverMask.
func NewNeverMask(terms []string) (*NeverMask, error) {
	if len(terms) == 0 {
		return nil, nil
	}
	if len(terms) > MaxNeverMaskTerms {
		return nil, fmt.Errorf("pii: never_mask has more than %d entries", MaxNeverMaskTerms)
	}
	acTerms := make([]acTerm, 0, len(terms))
	for i, t := range terms {
		t = strings.TrimSpace(t)
		if t == "" {
			return nil, fmt.Errorf("pii: never_mask[%d] is empty", i)
		}
		if utf8.RuneCountInString(t) > MaxNeverMaskRunes {
			return nil, fmt.Errorf("pii: never_mask[%d] is longer than %d characters", i, MaxNeverMaskRunes)
		}
		acTerms = append(acTerms, acTerm{norm: foldRunes(t)})
	}
	m, err := newACMatcher(acTerms)
	if err != nil {
		return nil, fmt.Errorf("pii: compile never_mask: %w", err)
	}
	return &NeverMask{matcher: m}, nil
}

// covers returns, for text, the byte ranges of every whole-word occurrence of
// an entry.
func (n *NeverMask) covers(text string) [][2]int {
	if n == nil {
		return nil
	}
	runes := []rune(text)
	folded := make([]rune, len(runes))
	offsets := make([]int, len(runes)+1)
	pos := 0
	for i, r := range runes {
		folded[i] = unicode.ToLower(r)
		offsets[i] = pos
		pos += utf8.RuneLen(r)
	}
	offsets[len(runes)] = pos
	if pos != len(text) {
		return nil
	}
	var out [][2]int
	for _, m := range n.matcher.match(folded) {
		if m.startRune > 0 && isWordRune(runes[m.startRune-1]) {
			continue
		}
		if m.endRune < len(runes) && isWordRune(runes[m.endRune]) {
			continue
		}
		out = append(out, [2]int{offsets[m.startRune], offsets[m.endRune]})
	}
	return out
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

// stoplistPath is the embedded list of greeting and interface words that never
// count as a name on their own, see Lexicon.stop.
const stoplistPath = "gazetteer_packs/ner-stoplist.txt.gz"

// loadStoplist reads the embedded stoplist: one lower case word per line, lines
// starting with # are comments.
func loadStoplist() (stop map[string]struct{}, err error) {
	f, err := embeddedPacks.Open(stoplistPath)
	if err != nil {
		return nil, fmt.Errorf("pii: open stoplist: %w", err)
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("pii: decompress stoplist: %w", err)
	}
	defer func() { err = errors.Join(err, zr.Close()) }()
	data, err := io.ReadAll(io.LimitReader(zr, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("pii: read stoplist: %w", err)
	}
	stop = make(map[string]struct{})
	for _, line := range strings.Split(string(data), "\n") {
		w := strings.TrimSpace(line)
		if w == "" || strings.HasPrefix(w, "#") {
			continue
		}
		stop[w] = struct{}{}
	}
	return stop, nil
}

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
	stop, err := loadStoplist()
	if err != nil {
		return nil, err
	}
	lex.stop = stop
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
	// byText holds the spans of every text for rewriting: the model spans after
	// all filters, plus the names propagated from other texts.
	byText map[string][]Span
	// strict holds the model spans the text itself has, with only the score
	// threshold applied, never the context rule or the stoplist (those only
	// make sense where the text can be rewritten). Object keys and signed
	// text are judged by it.
	strict map[string][]Span
	// propagated holds the names found in the text by propagation. Names that
	// only count because of an adjacent name are not among them.
	propagated map[string][]Span
	// adjacent holds, folded, the names that only count because another name
	// stands next to them, see filterModel.
	adjacent map[string]struct{}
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
	originals := f.originals
	if len(md.adjacent) > 0 {
		originals = func() []string { return md.refusable(f.originals(), f.detectors) }
	}
	return walk(detectors, originals)
}

// refusable returns the originals whose presence in text that is forwarded
// verbatim refuses the request: all of them except the names that were replaced
// only because another name stands next to them. Taking such a name back must
// not refuse a request that would otherwise pass. A value that another detector
// finds in some text of the request stays. When a detector fails, all originals
// are returned.
func (d *modelDetector) refusable(originals []string, detectors []Detector) []string {
	only := maps.Clone(d.adjacent)
	for text := range d.byText {
		for _, det := range detectors {
			found, err := det.Find(text)
			if err != nil {
				return originals
			}
			for _, s := range found {
				delete(only, foldValue(text[s.Start:s.End]))
			}
		}
	}
	return slices.DeleteFunc(originals, func(o string) bool {
		_, ok := only[foldValue(o)]
		return ok
	})
}

// foldValue is the form in which two occurrences of a value are compared.
func foldValue(v string) string { return string(foldRunes(strings.TrimSpace(v))) }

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
// the common word filter, propagation of names within the request, and
// precedence of structured identifiers. The helper must be up even when no
// text is worth sending, so Detect is always called.
func (f *Filter) modelSpans(ctx context.Context, texts []string) (*modelDetector, error) {
	byText := make(map[string][]Span, len(texts))
	send := make([]string, 0, len(texts))
	for _, t := range texts {
		byText[t] = nil
		if worthChecking(t) {
			send = append(send, t)
		}
	}
	res, err := f.detect(ctx, send)
	if err != nil {
		return nil, err
	}
	if len(res) != len(send) {
		return nil, fmt.Errorf("%w: %w", ErrDetectorUnavailable, errModelSpans)
	}
	strict := make(map[string][]Span, len(texts))
	propagated := make(map[string][]Span)
	for _, t := range texts {
		strict[t] = nil
	}
	structured := make(map[string][]Span)
	precedence := func(t string, in []Span) ([]Span, error) {
		cut, ok := structured[t]
		if !ok {
			var err error
			if cut, err = structuredSpansExact(f.detectors, t); err != nil {
				return nil, err
			}
			structured[t] = cut
		}
		return applyPrecedence(t, in, cut), nil
	}
	// names are looked for in every text. adjacent are the names that only
	// count next to another one: they are replaced like any name but never
	// refuse a request. firm holds the folded values of all other model spans.
	var names, adjacent []string
	firm := make(map[string]struct{})
	seenName := make(map[string]struct{})
	seenAdjacent := make(map[string]struct{})
	adjacentValues := make(map[string]struct{})
	propagatable := func(v string) bool {
		return utf8.RuneCountInString(v) >= minPropagatedRunes && worthChecking(v)
	}
	for i, t := range send {
		keptStrict, _, err := f.filterModel(t, res[i], true)
		if err != nil {
			return nil, err
		}
		if strict[t], err = precedence(t, keptStrict); err != nil {
			return nil, err
		}
		kept, takenBack, err := f.filterModel(t, res[i], false)
		if err != nil {
			return nil, err
		}
		pieces, err := precedence(t, kept)
		if err != nil {
			return nil, err
		}
		back, err := precedence(t, takenBack)
		if err != nil {
			return nil, err
		}
		byText[t] = append(pieces, back...)
		for _, s := range pieces {
			v := strings.TrimSpace(t[s.Start:s.End])
			firm[foldValue(v)] = struct{}{}
			if s.Type != "NAME" || !propagatable(v) {
				continue
			}
			if _, dup := seenName[v]; !dup {
				seenName[v] = struct{}{}
				names = append(names, v)
			}
		}
		for _, s := range back {
			v := strings.TrimSpace(t[s.Start:s.End])
			adjacentValues[foldValue(v)] = struct{}{}
			if !propagatable(v) {
				continue
			}
			if _, dup := seenAdjacent[v]; !dup {
				seenAdjacent[v] = struct{}{}
				adjacent = append(adjacent, v)
			}
		}
	}
	// add puts the occurrences found by propagation into the spans that are
	// rewritten.
	add := func(t string, pieces []Span) {
		have := make(map[Span]struct{}, len(byText[t]))
		for _, s := range byText[t] {
			have[s] = struct{}{}
		}
		for _, s := range pieces {
			if _, dup := have[s]; !dup {
				have[s] = struct{}{}
				byText[t] = append(byText[t], s)
			}
		}
	}
	for _, group := range []struct {
		names []string
		// refuses says whether an occurrence in signed text refuses the request.
		refuses bool
	}{{names, true}, {adjacent, false}} {
		found, err := propagatedNames(texts, group.names)
		if err != nil {
			return nil, err
		}
		for t, spans := range found {
			pieces, err := precedence(t, spans)
			if err != nil {
				return nil, err
			}
			if group.refuses {
				propagated[t] = pieces
			}
			add(t, pieces)
		}
	}
	for v := range firm {
		delete(adjacentValues, v)
	}
	return &modelDetector{byText: byText, strict: strict, propagated: propagated, adjacent: adjacentValues}, nil
}

// detect runs the model on texts, with the per-request options of a policy
// filter when the detector accepts them.
func (f *Filter) detect(ctx context.Context, texts []string) ([][]ner.Span, error) {
	var stats *ner.DetectStats
	if names := f.names; names != nil {
		stats = &ner.DetectStats{}
		start := time.Now()
		defer func() {
			names.Ran = true
			names.Duration += time.Since(start)
			names.CacheHits += stats.CacheHits
			names.CacheMisses += stats.CacheMisses
		}()
	}
	if f.detectOpts != nil || stats != nil {
		if sm, ok := f.model.(ScopedModelDetector); ok {
			var opts ner.DetectOptions
			if f.detectOpts != nil {
				opts = *f.detectOpts
			}
			opts.Stats = stats
			return sm.DetectWith(ctx, f.orgID, opts, texts)
		}
	}
	return f.model.Detect(ctx, f.orgID, texts)
}

// NameRecognition says what the model based name recognition did for one
// filter. It holds no content.
type NameRecognition struct {
	// Ran reports whether the model detector was asked.
	Ran bool
	// Duration is the time the detector took.
	Duration time.Duration
	// CacheHits is the number of distinct texts served from the cache.
	CacheHits int
	// CacheMisses is the number of distinct texts that had to be checked.
	CacheMisses int
}

// ObserveNames makes f record what name recognition does from now on and
// returns the record. It is for tracing; a filter that is not observed pays
// nothing for it.
func (f *Filter) ObserveNames() *NameRecognition {
	f.names = &NameRecognition{}
	return f.names
}

// minPropagatedRunes is the shortest name that is looked for in the other
// texts of a request.
const minPropagatedRunes = 3

// filterModel checks the bounds of the validated model spans of one text and
// drops the ones the common word filter rejects. It works in two passes. The
// first judges every span on its own and gives kept. The second takes back the
// NAME spans that only the common word rule rejected and that stand next to a
// NAME span of kept, separated by one space: a first name no list knows is
// evidence for the surname beside it. These are returned in adjacent and are no
// evidence for further spans.
//
// With strict set only the score threshold of the common word rule applies,
// not the context rule or the stoplist, and there is no second pass: that is
// the judgment for text that cannot be rewritten.
func (f *Filter) filterModel(text string, spans []ner.Span, strict bool) (kept, adjacent []Span, err error) {
	if len(spans) == 0 {
		return nil, nil, nil
	}
	ev := &evidence{f: f, text: text}
	never := f.modelOpts.NeverMask.covers(text)
	kept = make([]Span, 0, len(spans))
	var common []Span
	for _, s := range spans {
		if s.Start < 0 || s.Start >= s.End || s.End > len(text) {
			return nil, nil, fmt.Errorf("%w: %w", ErrDetectorUnavailable, errModelSpans)
		}
		if f.minScore > 0 && s.Score < f.minScore {
			continue
		}
		if coveredBy(never, s.Start, s.End) {
			continue
		}
		v, err := ev.judge(s, strict)
		if err != nil {
			return nil, nil, err
		}
		span := Span{Start: s.Start, End: s.End, Type: s.Type}
		switch v {
		case verdictKeep:
			kept = append(kept, span)
		case verdictCommonWord:
			common = append(common, span)
		case verdictDrop:
		}
	}
	if strict {
		return kept, nil, nil
	}
	for _, c := range common {
		if nextToName(text, c, kept) {
			adjacent = append(adjacent, c)
		}
	}
	return kept, adjacent, nil
}

// nextToName reports whether a NAME span of names ends one space before s or
// starts one space after it.
func nextToName(text string, s Span, names []Span) bool {
	for _, n := range names {
		if n.Type != "NAME" {
			continue
		}
		if (n.End+1 == s.Start && text[n.End] == ' ') || (s.End+1 == n.Start && text[s.End] == ' ') {
			return true
		}
	}
	return false
}

// coveredBy reports whether one of the ranges contains [start, end).
func coveredBy(ranges [][2]int, start, end int) bool {
	for _, r := range ranges {
		if r[0] <= start && end <= r[1] {
			return true
		}
	}
	return false
}

// applyPrecedence lets structured identifiers (checksum validated or fixed
// format types) keep their type: every span gives up the bytes a structured
// span covers and is trimmed to its first and last letter, digit or mark.
func applyPrecedence(text string, spans, structured []Span) []Span {
	var out []Span
	for _, s := range spans {
		for _, piece := range subtractSpans(s, structured) {
			if trimmed, ok := trimSpan(text, piece); ok {
				out = append(out, trimmed)
			}
		}
	}
	return out
}

// refine turns the validated model spans of one text into pii spans: the
// common word filter and the precedence of structured identifiers, without
// propagation between texts.
func (f *Filter) refine(text string, spans []ner.Span) ([]Span, error) {
	kept, adjacent, err := f.filterModel(text, spans, false)
	kept = append(kept, adjacent...)
	if err != nil || len(kept) == 0 {
		return nil, err
	}
	structured, err := structuredSpansExact(f.detectors, text)
	if err != nil {
		return nil, err
	}
	return applyPrecedence(text, kept, structured), nil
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

// verdict is what the common word filter decides for one model span.
type verdict int

const (
	// verdictKeep keeps the span.
	verdictKeep verdict = iota
	// verdictDrop drops it by the stoplist or the context rule.
	verdictDrop
	// verdictCommonWord drops it by the common word score rule alone.
	verdictCommonWord
)

// keptOr returns verdictKeep when ok, and otherwise the given verdict.
func keptOr(ok bool, otherwise verdict) verdict {
	if ok {
		return verdictKeep
	}
	return otherwise
}

// judge decides on the model span s. Only NAME spans are put to the test, in
// this order:
//
//   - Unless strict: a span of one token that is on the stoplist (greeting and
//     interface words that are never names), or that is a common noun by its
//     context (see precededByDeterminer), is dropped, unless there is name evidence.
//   - A span below the common word score whose every word is an ordinary word
//     that is also on the name lists is dropped, unless there is name evidence.
//
// Name evidence is: another detector found something there (a salutation or
// title cue, a rule, the gazetteer), a clean given name or family name (not
// also an ordinary word) stands directly next to the span, or, for a single
// token, the token itself is a clean given name or family name.
func (e *evidence) judge(s ner.Span, strict bool) (verdict, error) {
	lex := e.f.modelOpts.Lexicon
	if s.Type != "NAME" || lex == nil {
		return verdictKeep, nil
	}
	words := tokenizeWords(e.text[s.Start:s.End])
	if len(words) == 0 {
		return verdictKeep, nil
	}
	if len(words) == 1 && !strict {
		key := lowerASCIIOrFold(e.text[s.Start+words[0].start : s.Start+words[0].end])
		_, stop := lex.stop[key]
		if (stop && !e.vocativeOrSignature(s)) || (!e.f.modelOpts.DisableContextRule && isOccupationalSurname(lex.lookup(key)) && e.precededByDeterminer(s)) {
			if lex.cleanName(key) {
				return verdictKeep, nil
			}
			hit, err := e.otherDetectorHit(s)
			if err != nil {
				return verdictDrop, err
			}
			return keptOr(hit || e.neighborEvidence(s), verdictDrop), nil
		}
	}
	if lex.empty() || s.Score >= e.f.modelOpts.CommonWordMinScore {
		return verdictKeep, nil
	}
	for _, w := range words {
		flags := lex.lookup(lowerASCIIOrFold(e.text[s.Start+w.start : s.Start+w.end]))
		if flags&(lexFirstColl|lexSurnameColl) == 0 {
			return verdictKeep, nil
		}
	}
	hit, err := e.otherDetectorHit(s)
	if err != nil {
		return verdictDrop, err
	}
	return keptOr(hit || e.neighborEvidence(s), verdictCommonWord), nil
}

// isOccupationalSurname reports whether the lexicon flags mark a word that is
// a family name and also an ordinary word (Schneider, Wagner, Koch), and not a
// given name: only such a word can be a common noun in the context rule. A word
// that is also a given name (Frank, Wolf) is a name often enough to stay.
func isOccupationalSurname(flags lexFlags) bool {
	return flags&lexSurnameColl != 0 && flags&lexFirst == 0
}

// vocativeOrSignature reports whether the span is a direct address or a
// signature: it is followed directly by a comma or a line break, or it stands
// after a dash. A stoplist word used like that is kept, because the word
// there can be the name of the person addressed or signing.
func (e *evidence) vocativeOrSignature(s ner.Span) bool {
	if s.End < len(e.text) {
		switch e.text[s.End] {
		case ',', '\n', '\r':
			return true
		}
	}
	before := strings.TrimRight(e.text[:s.Start], " \t")
	for _, dash := range []string{"-", "\u2013", "\u2014"} {
		if strings.HasSuffix(before, dash) {
			return true
		}
	}
	return false
}

// cleanName reports whether the folded word is a known given name or family
// name that is not also an ordinary word.
func (l *Lexicon) cleanName(folded string) bool {
	flags := l.lookup(folded)
	return flags&(lexFirst|lexSurname) != 0 && flags&(lexFirstColl|lexSurnameColl) == 0
}

// determiners are the German and English articles, demonstratives and
// possessives that open a noun phrase. German forms with case endings are
// matched by isDeterminer. The English article "an" is left out on purpose:
// in German it is a preposition that very often stands before a name
// ("Rückruf an Quastmeier").
var determiners = map[string]struct{}{
	"der": {}, "die": {}, "das": {}, "den": {}, "dem": {}, "des": {},
	"ein": {}, "eine": {}, "einen": {}, "einem": {}, "einer": {}, "eines": {},
	"kein": {}, "unser": {}, "euer": {}, "mein": {}, "dein": {}, "sein": {}, "ihr": {},
	"jeder": {}, "jede": {}, "jedes": {}, "jeden": {}, "jedem": {},
	"dieser": {}, "diese": {}, "dieses": {}, "diesen": {}, "diesem": {},
	"the": {}, "a": {}, "our": {}, "your": {},
	"my": {}, "his": {}, "her": {}, "their": {}, "every": {}, "each": {},
}

// determinerStems take the case endings e, en, em, er and es in German.
var determinerStems = []string{"kein", "unser", "mein", "dein", "sein", "ihr", "euer"}

// isDeterminer reports whether the lower case word is a determiner: one of
// the listed words or a listed German stem with a case ending ("keinen",
// "unserem", "eure").
func isDeterminer(w string) bool {
	if _, ok := determiners[w]; ok {
		return true
	}
	for _, stem := range determinerStems {
		if rest, ok := strings.CutPrefix(w, stem); ok {
			switch rest {
			case "e", "en", "em", "er", "es":
				return true
			}
		}
	}
	if w == "eure" || w == "euren" || w == "eurem" || w == "eurer" || w == "eures" {
		return true
	}
	return false
}

// startsLower reports whether w starts with a lower case letter.
func startsLower(w string) bool {
	r, _ := utf8.DecodeRuneInString(w)
	return unicode.IsLower(r)
}

// spaceOnly reports whether gap is one or more blanks or tabs: no punctuation
// and no line break between two words.
func spaceOnly(gap string) bool {
	return gap != "" && strings.Trim(gap, " \t") == ""
}

// precededByDeterminer reports whether the model span s is a single token that
// stands in a noun phrase: directly after a determiner ("der Wagner", "the
// Baker"), or after a determiner and one attributive adjective ("ein
// erfahrener Schneider", "unser neuer Koch", "the senior Baker"). Words must be
// separated by blanks only, so a comma or a line break ends the phrase. An
// adjective is a lower case word ending in e, er, es, en or em (German) or any
// lower case word (English; the German endings are a subset). The rule is narrow on purpose: it looks at two
// words before the span and nothing else.
func (e *evidence) precededByDeterminer(s ner.Span) bool {
	if !e.toksOK {
		e.toks = tokenizeWords(e.text)
		e.toksOK = true
	}
	i := -1
	for k, t := range e.toks {
		if t.start == s.Start && t.end == s.End {
			i = k
			break
		}
	}
	if i < 1 {
		return false
	}
	word := func(k int) string { return lowerASCIIOrFold(e.text[e.toks[k].start:e.toks[k].end]) }
	linked := func(k int) bool { return spaceOnly(e.text[e.toks[k].end:e.toks[k+1].start]) }
	if !linked(i - 1) {
		return false
	}
	if isDeterminer(word(i - 1)) {
		return true
	}
	if i < 2 || !linked(i-2) || !isDeterminer(word(i-2)) {
		return false
	}
	return isAttributiveAdjective(e.text[e.toks[i-1].start:e.toks[i-1].end])
}

// isAttributiveAdjective reports whether w can be an attributive adjective
// between a determiner and a noun. English adjectives are any lower case word,
// and German ones are lower case words ending in e, er, es, en or em, which is
// a subset of that. Without a language guess the rule is therefore: a lower
// case word.
func isAttributiveAdjective(w string) bool { return startsLower(w) }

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
		if s.Start > 0 && t.end == s.Start-1 && e.text[t.end] == ' ' && clean(t) {
			return true
		}
		if s.End < len(e.text) && t.start == s.End+1 && e.text[s.End] == ' ' && clean(t) {
			return true
		}
	}
	return false
}

// propagatedNames returns, per text, the exact occurrences of the names the
// model found anywhere in the request. A name that was caught in one message
// and missed in another would let the provider link the plaintext to the
// pseudonym. An occurrence counts when it does not touch a letter, digit or
// mark. The spans still have to go through the precedence step.
func propagatedNames(texts []string, names []string) (map[string][]Span, error) {
	if len(names) == 0 {
		return nil, nil
	}
	terms := make([]acTerm, len(names))
	for i, n := range names {
		terms[i] = acTerm{norm: n, typ: "NAME"}
	}
	matcher, err := newACMatcher(terms)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDetectorUnavailable, errModelSpans)
	}
	out := make(map[string][]Span)
	for _, t := range texts {
		if _, done := out[t]; done {
			continue
		}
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
			return nil, errors.New("pii: request text is not valid UTF-8")
		}
		out[t] = nil
		for _, m := range matcher.match(runes) {
			if m.startRune > 0 && isWordRune(runes[m.startRune-1]) {
				continue
			}
			if m.endRune < len(runes) && isWordRune(runes[m.endRune]) {
				continue
			}
			out[t] = append(out[t], Span{Start: offsets[m.startRune], End: offsets[m.endRune], Type: "NAME"})
		}
	}
	return out, nil
}

// textChecker is implemented by the model detectors. It checks text that
// cannot be rewritten (signed reasoning, object keys): the collect pass
// records it for the model, the second pass reports whether the model found
// anything in it.
type textChecker interface {
	// CheckText reports whether the model found an entity in text.
	CheckText(text string) (bool, error)
}

// FindKey records an object key for the model and reports no span.
func (c *collectDetector) FindKey(text string) ([]Span, error) {
	return c.Find(text)
}

// CheckText records text for the model and reports no hit.
func (c *collectDetector) CheckText(text string) (bool, error) {
	_, err := c.Find(text)
	return false, err
}

// CheckText reports whether the model found an entity in text that cannot be
// rewritten (signed reasoning): its own strict spans, or a name found in
// another text of the request. The context rule and the stoplist do not apply
// here, so a hit they would drop for rewritable text still rejects.
func (d *modelDetector) CheckText(text string) (bool, error) {
	if _, ok := d.byText[text]; !ok {
		return false, errModelSpans
	}
	return len(d.strict[text]) > 0 || len(d.propagated[text]) > 0, nil
}

// FindKey returns the strict spans of an object key or function name: only a
// hit on the text itself counts, never a name propagated from other texts.
func (d *modelDetector) FindKey(text string) ([]Span, error) {
	if _, ok := d.byText[text]; !ok {
		return nil, errModelSpans
	}
	return d.strict[text], nil
}

// modelKeyHit reports whether a model detector among detectors found an entity
// in the object key itself.
func modelKeyHit(detectors []Detector, key string) (bool, error) {
	for _, d := range detectors {
		kf, ok := d.(keyFinder)
		if !ok {
			continue
		}
		found, err := kf.FindKey(key)
		if err != nil || len(found) > 0 {
			return len(found) > 0, err
		}
	}
	return false, nil
}

// modelHit reports whether a model detector among detectors found an entity
// in text that must not be rewritten. Without a model detector it is false.
func modelHit(detectors []Detector, text string) (bool, error) {
	for _, d := range detectors {
		tc, ok := d.(textChecker)
		if !ok {
			continue
		}
		hit, err := tc.CheckText(text)
		if err != nil || hit {
			return hit, err
		}
	}
	return false, nil
}
