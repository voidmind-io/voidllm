package pii

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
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

// decodedViewOnly makes the collector record the decoded view of a text, the
// one the model detector is asked about.
func (c *collectDetector) decodedViewOnly() {}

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
	// propagated holds the names found in the text by propagation.
	propagated map[string][]Span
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

// decodedViewOnly marks the detector as one of decoded views, see decodedOnly.
func (d *modelDetector) decodedViewOnly() {}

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
	// The precedence step and the second pass read the same texts with the
	// same rules, so what the rules find is kept until this call returns.
	rules := reuseRules(f.detectors)
	md, err := f.modelSpans(ctx, rules, col.texts)
	if err != nil {
		return nil, err
	}
	detectors := make([]Detector, 0, len(rules)+1)
	detectors = append(detectors, rules...)
	detectors = append(detectors, md)
	return walk(detectors, f.originals)
}

// reusedRules is the rules detector of one request. It searches every text once
// for Find and once for FindAll, whose results differ, and returns the same
// findings when asked again. It holds texts of the request and must be dropped
// with it; it is not safe for concurrent use.
type reusedRules struct {
	*RulesDetector
	found, foundAll map[string][]Span
}

// Find returns the spans of the rules detector for text.
func (r reusedRules) Find(text string) ([]Span, error) {
	return reused(r.found, text, r.RulesDetector.Find)
}

// FindAll returns the spans of every family selection of the rules detector for
// text.
func (r reusedRules) FindAll(text string) ([]Span, error) {
	return reused(r.foundAll, text, r.RulesDetector.FindAll)
}

// reused returns a copy of what find reported for text, asking it only the
// first time.
func reused(found map[string][]Span, text string, find func(string) ([]Span, error)) ([]Span, error) {
	spans, ok := found[text]
	if !ok {
		var err error
		if spans, err = find(text); err != nil {
			return nil, err
		}
		found[text] = spans
	}
	return slices.Clone(spans), nil
}

// reuseRules returns detectors with every rules detector replaced by one that
// keeps its findings.
func reuseRules(detectors []Detector) []Detector {
	out := slices.Clone(detectors)
	for i, d := range out {
		if rules, ok := d.(*RulesDetector); ok {
			out[i] = reusedRules{RulesDetector: rules, found: make(map[string][]Span), foundAll: make(map[string][]Span)}
		}
	}
	return out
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
// the common word filter, propagation of names within the request, and
// precedence of structured identifiers. The helper must be up even when no
// text is worth sending, so Detect is always called. detectors are the ones of
// the request without the model.
func (f *Filter) modelSpans(ctx context.Context, detectors []Detector, texts []string) (*modelDetector, error) {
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
			if cut, err = structuredSpansExact(detectors, t); err != nil {
				return nil, err
			}
			structured[t] = cut
		}
		return applyPrecedence(t, in, cut), nil
	}
	var names []string
	seenName := make(map[string]struct{})
	// spread collects the names of spans of t to look for in every text.
	spread := func(t string, spans []Span) {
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
	for i, t := range send {
		keptStrict, err := f.filterModel(detectors, t, res[i], true)
		if err != nil {
			return nil, err
		}
		if strict[t], err = precedence(t, keptStrict); err != nil {
			return nil, err
		}
		kept, err := f.filterModel(detectors, t, res[i], false)
		if err != nil {
			return nil, err
		}
		pieces, err := precedence(t, kept)
		if err != nil {
			return nil, err
		}
		byText[t] = pieces
		spread(t, pieces)
		// A name that only the width of an address covers here is looked for
		// in the other texts all the same.
		if !underAddress(t, kept, structured[t]) {
			continue
		}
		asBefore, beside, err := separateCuts(detectors, t)
		if err != nil {
			return nil, err
		}
		spread(t, applyPrecedence(t, kept, asBefore))
		if beside != nil {
			spread(t, applyPrecedence(t, kept, beside))
		}
	}
	found, err := propagatedNames(texts, names)
	if err != nil {
		return nil, err
	}
	for t, spans := range found {
		pieces, err := precedence(t, spans)
		if err != nil {
			return nil, err
		}
		propagated[t] = pieces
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
	return &modelDetector{byText: byText, strict: strict, propagated: propagated}, nil
}

// underAddress reports whether a name of spans overlaps a span of cut that
// holds an address.
func underAddress(text string, spans, cut []Span) bool {
	for _, c := range cut {
		if strings.IndexByte(text[c.Start:c.End], '@') < 0 {
			continue
		}
		for _, s := range spans {
			if s.Type == "NAME" && s.Start < c.End && c.Start < s.End {
				return true
			}
		}
	}
	return false
}

// separateCuts returns what structuredSpansExact returns for text with the
// rules read the two ways of separatingDetector. beside is nil when the second
// reading does not differ.
func separateCuts(detectors []Detector, text string) (asBefore, beside []Span, err error) {
	var other []Span
	separated := false
	for _, d := range detectors {
		if IsNameBased(d) {
			continue
		}
		if sep, ok := d.(separatingDetector); ok {
			before, without := sep.separately(text)
			asBefore = append(asBefore, before...)
			if without != nil {
				beside = append(beside, without...)
				separated = true
			}
			continue
		}
		found, err := d.Find(text)
		if err != nil {
			return nil, nil, err
		}
		other = append(other, found...)
	}
	asBefore = append(asBefore, other...)
	if !separated {
		return asBefore, nil, nil
	}
	return asBefore, append(append([]Span{}, beside...), other...), nil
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
// drops the ones the common word filter rejects. With strict set only the
// score threshold of the common word rule applies, not the context rule or the
// stoplist: that is the judgment for text that cannot be rewritten.
func (f *Filter) filterModel(detectors []Detector, text string, spans []ner.Span, strict bool) ([]Span, error) {
	if len(spans) == 0 {
		return nil, nil
	}
	ev := &evidence{f: f, detectors: detectors, text: text}
	never := f.modelOpts.NeverMask.covers(text)
	kept := make([]Span, 0, len(spans))
	for _, s := range spans {
		if s.Start < 0 || s.Start >= s.End || s.End > len(text) {
			return nil, fmt.Errorf("%w: %w", ErrDetectorUnavailable, errModelSpans)
		}
		if f.minScore > 0 && s.Score < f.minScore {
			continue
		}
		if coveredBy(never, s.Start, s.End) {
			continue
		}
		keep, err := ev.keep(s, strict)
		if err != nil {
			return nil, err
		}
		if keep {
			kept = append(kept, Span{Start: s.Start, End: s.End, Type: s.Type})
		}
	}
	return kept, nil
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
	kept, err := f.filterModel(f.detectors, text, spans, false)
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
		// A cut outside s cannot touch any piece of it.
		if c.End <= s.Start || s.End <= c.Start {
			continue
		}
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
	f *Filter
	// detectors are asked for evidence; nil means those of f.
	detectors []Detector
	text      string
	toks      []nameTok
	toksOK    bool
	base      []Span
	baseOK    bool
}

// keep reports whether the model span s is kept. Only NAME spans are put to
// the test, in this order:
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
func (e *evidence) keep(s ner.Span, strict bool) (bool, error) {
	lex := e.f.modelOpts.Lexicon
	if s.Type != "NAME" || lex == nil {
		return true, nil
	}
	words := tokenizeWords(e.text[s.Start:s.End])
	if len(words) == 0 {
		return true, nil
	}
	if len(words) == 1 && !strict {
		key := lowerASCIIOrFold(e.text[s.Start+words[0].start : s.Start+words[0].end])
		_, stop := lex.stop[key]
		if (stop && !e.vocativeOrSignature(s)) || (!e.f.modelOpts.DisableContextRule && isOccupationalSurname(lex.lookup(key)) && e.precededByDeterminer(s)) {
			if lex.cleanName(key) {
				return true, nil
			}
			hit, err := e.otherDetectorHit(s)
			if err != nil || hit {
				return hit, err
			}
			return e.neighborEvidence(s), nil
		}
	}
	if lex.empty() || s.Score >= e.f.modelOpts.CommonWordMinScore {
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
		detectors := e.detectors
		if detectors == nil {
			detectors = e.f.detectors
		}
		for _, d := range detectors {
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
		decoded, err := decodedText(key)
		if err != nil {
			return false, err
		}
		found, err := kf.FindKey(decoded)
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
		decoded, err := decodedText(text)
		if err != nil {
			return false, err
		}
		hit, err := tc.CheckText(decoded)
		if err != nil || hit {
			return hit, err
		}
	}
	return false, nil
}
