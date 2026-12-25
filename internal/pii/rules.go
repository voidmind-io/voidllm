package pii

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// ruleMinScore is the lowest confidence at which a candidate becomes a span.
// It equals the floor that context reinforcement lifts a weak match to, so a
// weak pattern (for example a bare five digit number) is reported only when a
// cue word stands next to it.
const ruleMinScore = 0.4

// ruleContextBoost is the confidence added when a cue word is found in the
// context window before a match.
const ruleContextBoost = 0.35

// ruleContextWords is the number of whitespace separated words before a match
// that are searched for cue words.
const ruleContextWords = 5

// ruleContextMaxBytes bounds the look-back window in bytes so that a long
// unbroken string cannot make the context check expensive.
const ruleContextMaxBytes = 160

// RulesOptions selects the optional recognizer families of a RulesDetector.
// EMAIL and PHONE are always active. The zero value reproduces the behaviour
// of DefaultPatterns, except that a phone number match is not accepted when it
// is cut out of the middle of a longer digit run or word.
type RulesOptions struct {
	// Checksums enables IBAN detection for every country with mod 97 check
	// (spaced and compact forms) and requires a Luhn check for credit card
	// numbers. A number that fails its check is still reported when a cue
	// word such as "Kreditkarte" stands before it.
	Checksums bool
	// GermanIDs enables the German identifier recognizers (tax number,
	// pension insurance number, license plate, ID card, passport, postal
	// code, commercial register, VAT ID, doctor and practice numbers, health
	// insurance number, driving license) and applies the Steuer-IdNr check
	// digit to TAX_ID. It also enables the Swiss and Austrian identifier
	// recognizers (AHV number, UID, Austrian insurance number).
	GermanIDs bool
	// IPAddresses enables IPv4 and IPv6 address detection.
	IPAddresses bool
	// Inherited holds further selections of these three families whose matches
	// are reported as well, those of the policy levels above.
	Inherited piipolicy.RuleSets
}

// recognizer detects one PII type. The confidence model follows the common
// pattern-recognizer design: a pattern gives a base score, an optional
// validator can confirm (passScore), reject (failScore, 0 drops) or abstain,
// and a cue word before the match adds ruleContextBoost.
type recognizer struct {
	typ      string
	validate func(match string) validation
	// refine, when non-nil, may shrink a regexp match to the validated part.
	refine func(text string, start, end int) (int, bool)
	// passScore is the confidence of a validated match.
	passScore float64
	// failScore is the confidence of a match whose validation failed. Zero
	// discards the match.
	failScore float64
	context   []string
	// contextAfter also accepts a cue word in the two words after the match.
	contextAfter bool
	// grows makes a candidate of this recognizer absorb every candidate of
	// the same type from another recognizer that overlaps it, so that an
	// overlap resolved in favor of the longer span never loses the part of
	// the other one that sticks out.
	grows bool
	// layers has one bit per family selection the recognizer belongs to.
	layers uint16
}

// RulesDetector finds structured identifiers (EMAIL, PHONE, IBAN, CREDIT_CARD,
// TAX_ID, German identifiers, IP addresses) with validators and context cue
// words. It is safe for concurrent use; all state is read-only after
// construction.
type RulesDetector struct {
	recs   []recognizer
	groups []*scanGroup
	// layers is the number of family selections. Overlaps are resolved within
	// one selection, and the results of all of them are merged, so that a
	// recognizer of one selection never removes a match of another.
	layers int
	// ipLayers has one bit per selection that detects IP addresses.
	ipLayers uint16
}

// NewRulesDetector builds a RulesDetector for opts. It reports what the
// selected families match, together with everything each selection of
// opts.Inherited matches. It returns an error when an internal expression
// fails to compile.
func NewRulesDetector(opts RulesOptions) (*RulesDetector, error) {
	layers := append([]piipolicy.Rules{{
		Checksums: opts.Checksums, GermanIDs: opts.GermanIDs, IPAddresses: opts.IPAddresses,
	}}, opts.Inherited.List()...)
	mask := func(has func(piipolicy.Rules) bool) uint16 {
		var m uint16
		for i, r := range layers {
			if has(r) {
				m |= 1 << i
			}
		}
		return m
	}
	var specs []recSpec
	add := func(m uint16, more []recSpec) {
		if m == 0 {
			return
		}
		for _, sp := range more {
			sp.layers = m
			specs = append(specs, sp)
		}
	}
	add(mask(func(piipolicy.Rules) bool { return true }), baseSpecs())
	add(mask(func(r piipolicy.Rules) bool { return r.Checksums }), checksumSpecs())
	add(mask(func(r piipolicy.Rules) bool { return !r.Checksums }), legacyIdentifierSpecs())
	withoutGermanIDs := mask(func(r piipolicy.Rules) bool { return !r.GermanIDs })
	add(withoutGermanIDs, legacyTaxIDSpecs())
	withGermanIDs := mask(func(r piipolicy.Rules) bool { return r.GermanIDs })
	add(withGermanIDs, germanSpecs())
	add(withGermanIDs, dachSpecs())

	d, err := newRulesDetectorFromSpecs(specs)
	if err != nil {
		return nil, err
	}
	d.layers = len(layers)
	d.ipLayers = mask(func(r piipolicy.Rules) bool { return r.IPAddresses })
	return d, nil
}

// newRulesDetectorFromSpecs compiles specs into a RulesDetector with one
// family selection.
func newRulesDetectorFromSpecs(specs []recSpec) (*RulesDetector, error) {
	d := &RulesDetector{layers: 1}
	byKey := make(map[string]*scanGroup)
	for i, sp := range specs {
		d.recs = append(d.recs, sp.recognizer())
		for _, p := range sp.patterns {
			g, ok := byKey[p.key()]
			if !ok {
				var err error
				g, err = newScanGroup(p)
				if err != nil {
					return nil, fmt.Errorf("pii: rules: %s: %w", sp.typ, err)
				}
				byKey[p.key()] = g
				d.groups = append(d.groups, g)
			}
			g.users = append(g.users, groupUser{score: p.score, guard: p.guard, rec: i})
		}
	}
	return d, nil
}

// candidate is a scored match produced by one recognizer.
type candidate struct {
	start, end int
	typ        string
	score      float64
	ctx        bool
	order      int
	grows      bool
}

// Find returns the non-overlapping spans of all recognizers. When matches
// overlap, the higher confidence wins, then a cue word hit, then the longer
// match, then the earlier recognizer; matches linked to an email address are
// joined instead, see joinAddresses. The matches of several family selections
// are merged into their union. It never returns an error.
func (d *RulesDetector) Find(text string) ([]Span, error) {
	spans, err := d.FindAll(text)
	if err != nil {
		return nil, err
	}
	return d.mergeLayers(spans), nil
}

// mergeLayers merges the spans of several family selections into their union.
func (d *RulesDetector) mergeLayers(spans []Span) []Span {
	if d.layers == 1 {
		return spans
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

// FindAll returns the matches of every family selection, resolved within each
// selection but not merged across them, so spans of different selections can
// overlap. What a selection matches here keeps its type. It never returns an
// error.
func (d *RulesDetector) FindAll(text string) ([]Span, error) {
	return d.resolve(d.candidates(text), len(text), resolveJoined), nil
}

// resolveJoined removes the overlaps of the candidates of one family
// selection, keeping every byte of those linked to an email address.
func resolveJoined(cands []candidate, textLen int) []Span {
	return resolveCandidates(joinAddresses(absorbOverlaps(cands)), textLen)
}

// resolveApart is resolveJoined without the joining: one candidate wins and the
// others are dropped.
func resolveApart(cands []candidate, textLen int) []Span {
	return resolveCandidates(absorbOverlaps(cands), textLen)
}

// separately returns two other readings of the findings of text, in which
// addresses take nothing with them. asBefore is what the rules report when
// addresses are searched as ASCII only and overlapping matches are not joined.
// besideAddresses is what the other recognizers find on their own; it is nil
// unless one of them is joined to an address. Both say where else a name may
// stand in a span that FindAll reports, and which escape sequences of an
// escaped text a finding has to take in, see findEscaped.
func (d *RulesDetector) separately(text string) (asBefore, besideAddresses []Span) {
	cands := d.candidates(text)
	if overlapsAddress(cands, cands) {
		var others []candidate
		for _, c := range cands {
			if c.typ != "EMAIL" {
				others = append(others, c)
			}
		}
		besideAddresses = d.mergeLayers(d.resolve(others, len(text), resolveApart))
	}
	return d.mergeLayers(d.resolve(asciiReading(text, cands), len(text), resolveApart)), besideAddresses
}

// readings returns what Find reports for text and, from the same matches, the
// asBefore result of separately. differ is false where the two are certainly
// the same, and before is then nil.
func (d *RulesDetector) readings(text string) (now, before []Span, differ bool) {
	cands := d.candidates(text)
	differ = !addressesStandApart(text, cands)
	if differ {
		before = d.mergeLayers(d.resolve(asciiReading(text, cands), len(text), resolveApart))
	}
	// Resolving reorders the candidates, so it comes last.
	return d.mergeLayers(d.resolve(cands, len(text), resolveJoined)), before, differ
}

// addressesStandApart reports whether every address among cands is one of ASCII
// characters with one '@' that no other candidate overlaps. Searching addresses
// as ASCII only and not joining overlaps then changes nothing.
func addressesStandApart(text string, cands []candidate) bool {
	end, found := 0, false
	for _, c := range cands {
		if c.typ != "EMAIL" {
			continue
		}
		// The addresses come in order of their start.
		if c.start < end || !plainAddress(text[c.start:c.end]) {
			return false
		}
		end, found = c.end, true
	}
	if !found {
		return true
	}
	return !overlapsAddress(cands, cands)
}

// overlapsAddress reports whether a candidate of others, not itself an address,
// overlaps an address among cands, which come in order of their start and do
// not overlap each other, as findEmails returns them.
func overlapsAddress(others, cands []candidate) bool {
	var addresses []window
	for _, c := range cands {
		if c.typ == "EMAIL" {
			addresses = append(addresses, window{c.start, c.end})
		}
	}
	return slices.ContainsFunc(others, func(c candidate) bool {
		if c.typ == "EMAIL" {
			return false
		}
		i := sort.Search(len(addresses), func(i int) bool { return addresses[i].end > c.start })
		return i < len(addresses) && addresses[i].start < c.end
	})
}

// asciiReading returns a copy of cands with every address replaced by the
// ASCII addresses in it.
func asciiReading(text string, cands []candidate) []candidate {
	out := make([]candidate, 0, len(cands))
	var parts []window
	for _, c := range cands {
		if c.typ != "EMAIL" {
			out = append(out, c)
			continue
		}
		parts = asciiAddresses(parts[:0], text, c.start, c.end)
		for _, p := range parts {
			c.start, c.end = p.start, p.end
			out = append(out, c)
		}
	}
	return out
}

// candidates returns the scored matches of all recognizers.
func (d *RulesDetector) candidates(text string) []candidate {
	var cands []candidate
	sc := newScanState(text)
	for _, g := range d.groups {
		g.scan(text, sc, func(start, end int) int {
			reported := end
			accepted := false
			for _, u := range g.users {
				if u.guard != nil && !u.guard(text, start, end) {
					continue
				}
				if c, ok := d.recs[u.rec].score(text, start, end, u.score, u.rec); ok {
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
		})
	}
	if d.ipLayers != 0 {
		cands = appendIPCandidates(cands, text, len(d.recs), sc)
	}
	return cands
}

// resolve resolves the candidates of every family selection on their own and
// returns the results one after the other.
func (d *RulesDetector) resolve(cands []candidate, textLen int, pick func([]candidate, int) []Span) []Span {
	if len(cands) == 0 {
		return nil
	}
	if d.layers == 1 {
		return pick(cands, textLen)
	}
	var spans []Span
	own := make([]candidate, 0, len(cands))
	for layer := range d.layers {
		own = own[:0]
		for _, c := range cands {
			layers := d.ipLayers
			if c.order < len(d.recs) {
				layers = d.recs[c.order].layers
			}
			if layers&(1<<layer) != 0 {
				own = append(own, c)
			}
		}
		spans = append(spans, pick(own, textLen)...)
	}
	return spans
}

// absorbOverlaps widens every candidate that grows to the union of itself and
// the candidates of the same type that overlap it and do not grow.
func absorbOverlaps(cands []candidate) []candidate {
	growTypes := make(map[string]bool)
	for _, c := range cands {
		if c.grows {
			growTypes[c.typ] = true
		}
	}
	if len(growTypes) == 0 {
		return cands
	}
	var plain []candidate
	for _, c := range cands {
		if !c.grows && growTypes[c.typ] {
			plain = append(plain, c)
		}
	}
	sort.Slice(plain, func(i, j int) bool { return plain[i].start < plain[j].start })
	// reach[i] is the largest end among plain[0..i], which is non-decreasing
	// and so lets a binary search find the first candidate that can overlap.
	reach := make([]int, len(plain))
	for i, c := range plain {
		reach[i] = c.end
		if i > 0 && reach[i-1] > reach[i] {
			reach[i] = reach[i-1]
		}
	}
	for i := range cands {
		g := &cands[i]
		if !g.grows {
			continue
		}
		for k := sort.SearchInts(reach, g.start+1); k < len(plain) && plain[k].start < g.end; k++ {
			if plain[k].typ != g.typ || plain[k].end <= g.start {
				continue
			}
			if plain[k].start < g.start {
				g.start = plain[k].start
			}
			if plain[k].end > g.end {
				g.end = plain[k].end
			}
		}
	}
	return cands
}

// joinAddresses replaces every group of overlapping candidates that holds an
// email address by one candidate over all of them, with the type and rank of
// the best one. Choosing one candidate of such a group would leave the bytes of
// the others, a part of an address or of a number written against it, in the
// text. Candidates that no address is linked to are returned as they are.
func joinAddresses(cands []candidate) []candidate {
	isAddress := func(c candidate) bool { return c.typ == "EMAIL" }
	if !slices.ContainsFunc(cands, isAddress) {
		return cands
	}
	slices.SortFunc(cands, func(a, b candidate) int { return a.start - b.start })
	// A group is never larger than what it was read from, so out can share the
	// array of cands.
	out := cands[:0]
	for i := 0; i < len(cands); {
		best, end, address := cands[i], cands[i].end, isAddress(cands[i])
		j := i + 1
		for ; j < len(cands) && cands[j].start < end; j++ {
			end = max(end, cands[j].end)
			address = address || isAddress(cands[j])
			if ranksBefore(cands[j], best) {
				best = cands[j]
			}
		}
		if address {
			best.start, best.end = cands[i].start, end
			out = append(out, best)
		} else {
			out = append(out, cands[i:j]...)
		}
		i = j
	}
	return out
}

// ranksBefore reports whether a wins over b where both match the same bytes:
// the higher confidence, then a cue word hit, then the longer match, then the
// earlier recognizer.
func ranksBefore(a, b candidate) bool {
	if a.score != b.score {
		return a.score > b.score
	}
	if a.ctx != b.ctx {
		return a.ctx
	}
	if la, lb := a.end-a.start, b.end-b.start; la != lb {
		return la > lb
	}
	if a.order != b.order {
		return a.order < b.order
	}
	return a.start < b.start
}

// score evaluates one match and returns the candidate when its final
// confidence reaches ruleMinScore.
func (r *recognizer) score(text string, start, end int, base float64, order int) (candidate, bool) {
	if r.refine != nil {
		n, ok := r.refine(text, start, end)
		if !ok {
			return candidate{}, false
		}
		end = n
	}
	score := base
	passed := false
	if r.validate != nil {
		switch r.validate(text[start:end]) {
		case validPass:
			score = r.passScore
			passed = true
		case validFail:
			score = r.failScore
		case validUnknown:
		}
		if score <= 0 {
			return candidate{}, false
		}
	}
	ctx := false
	if len(r.context) > 0 && (hasContext(text, start, r.context) || (r.contextAfter && hasContextAfter(text, end, r.context))) {
		ctx = true
		if passed {
			// A valid check digit together with a cue word is as strong as
			// evidence gets for these identifiers.
			score = 1
		} else if score < 1 {
			score += ruleContextBoost
			if score < ruleMinScore {
				score = ruleMinScore
			}
			if score > 1 {
				score = 1
			}
		}
	}
	if score < ruleMinScore {
		return candidate{}, false
	}
	return candidate{start: start, end: end, typ: r.typ, score: score, ctx: ctx, order: order, grows: r.grows}, true
}

// coverage is a bitset over the bytes of a text. It answers "is any byte of
// this range taken" in time proportional to the range length divided by 64,
// which keeps overlap resolution O(n log n) however many candidates there are.
type coverage []uint64

func newCoverage(n int) coverage { return make(coverage, n/64+1) }

// wordMask returns the mask of bits lo..hi (inclusive) of one word.
func wordMask(lo, hi uint) uint64 {
	return (^uint64(0) << lo) & (^uint64(0) >> (63 - hi))
}

// any reports whether a byte in [start, end) is marked.
func (c coverage) any(start, end int) bool {
	return c.visit(start, end, func(w *uint64, m uint64) bool { return *w&m != 0 })
}

// mark marks the bytes in [start, end).
func (c coverage) mark(start, end int) {
	c.visit(start, end, func(w *uint64, m uint64) bool { *w |= m; return false })
}

// visit calls f for every word that [start, end) touches with the mask of the
// touched bits and stops at the first true result.
func (c coverage) visit(start, end int, f func(w *uint64, mask uint64) bool) bool {
	if end <= start {
		return false
	}
	first, last := start/64, (end-1)/64
	for i := first; i <= last; i++ {
		lo, hi := uint(0), uint(63)
		if i == first {
			lo = uint(start % 64)
		}
		if i == last {
			hi = uint((end - 1) % 64)
		}
		if f(&c[i], wordMask(lo, hi)) {
			return true
		}
	}
	return false
}

// resolveCandidates removes overlaps (best candidate first) and returns the
// remaining spans sorted by start offset. textLen is the length of the text
// the candidates refer to.
func resolveCandidates(cands []candidate, textLen int) []Span {
	sort.Slice(cands, func(i, j int) bool { return ranksBefore(cands[i], cands[j]) })
	kept := make([]candidate, 0, len(cands))
	taken := newCoverage(textLen)
	for _, c := range cands {
		if taken.any(c.start, c.end) {
			continue
		}
		taken.mark(c.start, c.end)
		kept = append(kept, c)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].start < kept[j].start })
	spans := make([]Span, len(kept))
	for i, k := range kept {
		spans[i] = Span{Start: k.start, End: k.end, Type: k.typ}
	}
	return spans
}

// contextTail returns the lower-cased, punctuation-trimmed words that precede
// start, at most ruleContextWords of them, nearest word last.
func contextTail(text string, start int) []string {
	lo := start - ruleContextMaxBytes
	if lo < 0 {
		lo = 0
	}
	// Walk back over at most ruleContextWords whitespace separated words.
	var bounds [ruleContextWords][2]int
	n := 0
	end := start
	for end > lo && n < ruleContextWords {
		for end > lo && isSpaceByte(text[end-1]) {
			end--
		}
		wend := end
		for end > lo && !isSpaceByte(text[end-1]) {
			end--
		}
		if wend > end {
			bounds[n] = [2]int{end, wend}
			n++
		}
	}
	words := make([]string, n)
	for k := 0; k < n; k++ {
		b := bounds[n-1-k]
		w := text[b[0]:b[1]]
		// A word cut by the byte limit may start inside a rune.
		for len(w) > 0 && !utf8.RuneStart(w[0]) {
			w = w[1:]
		}
		words[k] = trimWord(strings.ToLower(w))
	}
	return words
}

// cueDistance returns how many words separate the nearest cue word from
// start: 0 when the cue is the word right before it, and -1 when no cue is in
// the window. Cue words shorter than five characters must equal a whole word,
// which punctuation such as a quote or a colon also ends;
// longer ones may be part of a word, so "strasse" also matches "Hauptstrasse".
func cueDistance(text string, start int, cues []string) int {
	return cueDistanceIn(contextTail(text, start), cues)
}

// cueDistanceIn is cueDistance over words that contextTail already returned.
func cueDistanceIn(words, cues []string) int {
	joined := strings.Join(words, " ")
	best := -1
	for _, cue := range cues {
		if strings.Contains(cue, " ") {
			if k := strings.LastIndex(joined, cue); k >= 0 {
				if d := strings.Count(joined[k+len(cue):], " "); best < 0 || d < best {
					best = d
				}
			}
			continue
		}
		short := utf8.RuneCountInString(cue) < 5
		for i := len(words) - 1; i >= 0; i-- {
			if (short && isWordOfCue(words[i], cue)) || (!short && strings.Contains(words[i], cue)) {
				if d := len(words) - 1 - i; best < 0 || d < best {
					best = d
				}
				break
			}
		}
	}
	return best
}

// cuePunctuation ends a word for a short cue: serialized text puts no space
// between a key, its punctuation and the cue, as in {"note":"PLZ 14288"}.
const cuePunctuation = `"'()[]{}<>:,=`

// isWordOfCue reports whether cue is a word of word, a stretch of text without
// spaces.
func isWordOfCue(word, cue string) bool {
	if word == cue {
		return true
	}
	for {
		i := strings.IndexAny(word, cuePunctuation)
		if i < 0 {
			return trimWord(word) == cue
		}
		if trimWord(word[:i]) == cue {
			return true
		}
		word = word[i+1:]
	}
}

// trimWord removes what is neither letter nor digit from both ends of a word.
func trimWord(w string) string {
	return strings.TrimFunc(w, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// hasContext reports whether one of the cue words appears in the
// ruleContextWords words that precede start.
func hasContext(text string, start int, cues []string) bool {
	return cueDistance(text, start, cues) >= 0
}

// hasContextAfter reports whether one of the cue words is one of the two words
// that follow end.
func hasContextAfter(text string, end int, cues []string) bool {
	tail := text[end:]
	if len(tail) > ruleContextMaxBytes {
		tail = tail[:ruleContextMaxBytes]
	}
	var words []string
	for _, w := range strings.Fields(tail) {
		words = append(words, trimWord(strings.ToLower(w)))
		if len(words) == 2 {
			break
		}
	}
	return cueDistanceIn(words, cues) >= 0
}

// recSpec is the uncompiled description of a recognizer.
type recSpec struct {
	typ       string
	patterns  []specPattern
	validate  func(string) validation
	refine    func(text string, start, end int) (int, bool)
	passScore float64
	failScore float64
	context   []string
	// contextAfter also accepts a cue word in the two words after the match.
	contextAfter bool
	grows        bool
	layers       uint16
}

// recognizer returns the runtime form of the spec without its patterns.
func (s recSpec) recognizer() recognizer {
	rec := recognizer{
		typ:       s.typ,
		validate:  s.validate,
		refine:    s.refine,
		passScore: s.passScore,
		failScore: s.failScore,
		context:   s.context,

		contextAfter: s.contextAfter,
		grows:        s.grows,
		layers:       s.layers,
	}
	if rec.passScore == 0 {
		rec.passScore = 1
	}
	return rec
}

// baseSpecs returns the recognizers that are always active and unchanged by
// any option: EMAIL and PHONE.
func baseSpecs() []recSpec {
	return []recSpec{
		{typ: "EMAIL", patterns: []specPattern{{
			score: 1, scan: scanEmail,
		}}},
		{
			// The recognizer of the plain German forms. It is kept as it
			// was, so that every number found before the extended recognizer
			// was added is still found.
			typ: "PHONE", patterns: []specPattern{{
				expr: mainPhoneExpr, score: 1, scan: scanAnchored, guard: phoneStandsAlone,
			}},
		},
		{
			// International numbers, parenthesized area codes and
			// extensions. A rejected candidate does not hide a number that
			// starts inside it.
			typ: "PHONE", patterns: []specPattern{{
				expr: phoneExprExt, score: 1, scan: scanAnchored, retryInside: true,
			}},
			refine: phoneRefine,
			grows:  true,
		},
		{
			// North American numbers have no prefix that sets them apart from
			// order numbers and IDs, so they need a cue word. With a +1 prefix
			// they are matched by the pattern above without one.
			typ: "PHONE",
			patterns: []specPattern{{
				expr: nanpExpr, score: 0.1, scan: scanWindows, minDigitRun: 3, guard: nanpStandsAlone,
			}},
			context:      phoneCues,
			contextAfter: true,
		},
	}
}

// mainPhoneExpr matches the German phone forms: +49 or the trunk prefix 0, an
// area code with a slash, and the 00/ prefix. It is anchored for scanAnchored.
const mainPhoneExpr = `^(?:\+49[ \-]?|0)[0-9][0-9 \-]{5,14}[0-9]|^0[0-9]{2,4}/[0-9][0-9 \-]{3,11}[0-9]|^00/[1-9][0-9 \-]{5,14}[0-9]`

// phoneSep lists the characters that may separate the groups of a phone number
// inside a regexp character class: space, hyphen, no-break space and narrow
// no-break space.
const phoneSep = ` \-\x{A0}\x{202F}`

// phoneExtExpr matches an optional extension after a phone number: "x123",
// "ext. 123", "Durchwahl 12" or the RFC 3966 form ";ext=77". The \b keeps a
// longer digit run from being cut into an extension.
const phoneExtExpr = `(?:;ext=[0-9]{1,5}\b| ?(?:[xX]|(?i:ext\.?|durchwahl:?) ?)[0-9]{1,5}\b)?`

// phoneExpr matches, in this order of preference: a German number with +49 or
// the trunk prefix 0, a number with an area code and a slash, a 00/ prefix,
// an international number with any country code, an optional trunk zero in
// parentheses ("+49 (0)30 ...") and an optional parenthesized area code, a
// +1 number with dots, and a German number with a parenthesized area code
// ("(030) 12345678"). It is anchored for scanAnchored.
const phoneExpr = `(?:\+49[` + phoneSep + `]?|0)[0-9][0-9` + phoneSep + `]{5,14}[0-9]` +
	`|0[0-9]{2,4}/[0-9][0-9` + phoneSep + `]{3,11}[0-9]` +
	`|00/[1-9][0-9` + phoneSep + `]{5,14}[0-9]` +
	`|\+[1-9][0-9]{0,2}[` + phoneSep + `]?(?:\(0\)[` + phoneSep + `]?)?(?:\([0-9]{1,5}\)[` + phoneSep + `]?)?[0-9][0-9` + phoneSep + `]{5,14}[0-9]` +
	`|\+1\.[2-9][0-9]{2}\.[0-9]{3}\.[0-9]{4}` +
	`|\(0[0-9]{2,5}\)[` + phoneSep + `]?[0-9][0-9` + phoneSep + `]{3,12}[0-9]`

// phoneExprExt is phoneExpr followed by the optional extension. The grouping
// keeps the ^ anchor in front of every alternative.
const phoneExprExt = `^(?:` + phoneExpr + `)` + phoneExtExpr

// nanpExpr matches a North American number: area code (parenthesized or
// followed by a separator), exchange and line number, with an optional
// extension. Area code and exchange start with 2 to 9.
const nanpExpr = `(?:\([2-9][0-9]{2}\) ?|[2-9][0-9]{2}[ .\-])[2-9][0-9]{2}[ .\-][0-9]{4}` + phoneExtExpr

// phoneCues are the words that mark a telephone number in running text.
var phoneCues = []string{
	"phone", "telephone", "telefon", "tel", "call", "mobile", "mobil", "cell", "fax", "handy",
	"rufnummer", "whatsapp", "sms", "contact", "kontakt", "anrufen", "reach",
}

// legacyIdentifierSpecs returns the format-only IBAN and CREDIT_CARD patterns
// of DefaultPatterns, which run without the checksums family.
func legacyIdentifierSpecs() []recSpec {
	return []recSpec{
		{typ: "IBAN", patterns: []specPattern{{expr: `DE\d{20}\b`, score: 1, scan: scanWhole, guard: startsWord}}},
		{typ: "CREDIT_CARD", patterns: []specPattern{{score: 1, scan: scanDigitRun, runMin: 13, runMax: 19}}},
	}
}

// legacyTaxIDSpecs returns the format-only TAX_ID pattern of DefaultPatterns,
// which runs without the german_ids family. With that family germanSpecs holds
// the validated recognizer.
func legacyTaxIDSpecs() []recSpec {
	return []recSpec{{typ: "TAX_ID", patterns: []specPattern{{
		score: 1, scan: scanDigitRun, runMin: 11, runMax: 11, guard: leadingDigitNonZero,
	}}}}
}

// checksumSpecs returns the IBAN and credit card recognizers with check digit
// validation.
func checksumSpecs() []recSpec {
	return []recSpec{
		{
			// German format is always reported, as before; a valid check
			// digit only raises the confidence.
			typ:       "IBAN",
			patterns:  []specPattern{{expr: `DE\d{20}\b`, score: 0.9, scan: scanWhole, guard: startsWord}},
			validate:  func(m string) validation { return boolValidation(ibanValid(m)) },
			failScore: 0.9,
		},
		{
			typ: "IBAN",
			patterns: []specPattern{{
				expr:  `(?i)\b[A-Z]{2}\d{2}(?:[ \t]{0,2}[A-Z0-9]{4}){2,7}(?:[ \t]{0,2}[A-Z0-9]{1,3})?\b`,
				score: 0.1, scan: scanWindows, minDigitRun: 4,
			}},
			validate: func(m string) validation { return boolValidation(ibanValid(compactIBAN(m))) },
			refine:   ibanPrefixLen,
			context:  []string{"iban", "konto", "kontonummer", "bankverbindung", "überweisung", "ueberweisung", "account", "bank"},
		},
		{
			// A number in card grouping is masked when it passes the Luhn
			// check, or when it fails it but the grouping is that of a card
			// (4-4-4-4 or 4-6-5 with spaces) and the prefix fits. A trailing
			// group such as a CVV is cut off when the digits before it are a
			// valid number.
			typ: "CREDIT_CARD",
			patterns: []specPattern{
				{expr: `\b\d{4}(?:(?:[ \t-]\d{4}){2,3}(?:[ \t]*[,/][ \t]*\d{1,4}|[ \t-]\d{1,4})?|[ \t-]\d{6}[ \t-]\d{5}(?:[ \t]*[,/][ \t]*\d{1,4}|[ \t-]\d{1,4})?)\b`, score: 0.9, scan: scanWindows, minDigitRun: 4},
			},
			validate:  cardGroupedValidation,
			refine:    cardPrefixLen,
			failScore: 0.1,
			context:   cardCues,
		},
		{
			// A bare digit run is a card only when it passes Luhn, has a card
			// prefix and is no plausible Unix timestamp. Anything else needs a
			// cue word.
			typ:       "CREDIT_CARD",
			patterns:  []specPattern{{score: 0.1, scan: scanDigitRun, runMin: 13, runMax: 19}},
			validate:  cardBareValidation,
			failScore: 0.1,
			context:   cardCues,
		},
	}
}

// cardCues are the cue words that mark a payment card number.
var cardCues = []string{
	"kreditkarte", "kreditkartennummer", "kartennummer", "visa", "mastercard", "amex",
	"american express", "credit card", "creditcard", "card number", "cardnumber", "debit",
	"kartenzahlung", "karte", "card", "uatp",
}

// compactIBAN removes spaces and tabs from a candidate IBAN and upper-cases it.
func compactIBAN(s string) string {
	return strings.ToUpper(ibanSeparators.Replace(s))
}

// ibanSeparators removes the separators of a spaced IBAN. A replacer is built
// on first use, so it is kept instead of being created per candidate.
var ibanSeparators = strings.NewReplacer(" ", "", "\t", "")

// ibanPrefixLen shrinks a greedy spaced match to its longest valid prefix at a
// group boundary, so trailing words that look like a short group are not
// swallowed, and returns the new end offset. It reports false when no prefix is
// a valid IBAN.
func ibanPrefixLen(text string, start, end int) (int, bool) {
	match := text[start:end]
	n := len(match)
	for n > 0 {
		if ibanValid(compactIBAN(match[:n])) {
			return start + n, true
		}
		i := strings.LastIndexAny(match[:n], " \t")
		if i < 0 {
			return 0, false
		}
		n = len(strings.TrimRight(match[:i], " \t"))
	}
	return 0, false
}

// cardIIN reports whether the digits start with an issuer prefix of a major
// card scheme: 2221-2720 (Mastercard 2-series), 3 (Amex, Diners, JCB),
// 4 (Visa), 5 (Mastercard) or 6 (Discover, UnionPay, Maestro).
func cardIIN(digits string) bool {
	if digits == "" {
		return false
	}
	switch digits[0] {
	case '3', '4', '5', '6':
		return true
	case '2':
		if len(digits) < 4 {
			return false
		}
		p, err := strconv.Atoi(digits[:4])
		return err == nil && p >= 2221 && p <= 2720
	}
	return false
}

// plausibleTimestamp reports whether the digits look like a Unix timestamp
// between the years 2000 and 2100, in seconds (10 digits) or milliseconds
// (13 digits).
func plausibleTimestamp(digits string) bool {
	const lo, hi = 946684800, 4102444800
	switch len(digits) {
	case 10:
		v, err := strconv.ParseInt(digits, 10, 64)
		return err == nil && v >= lo && v <= hi
	case 13:
		v, err := strconv.ParseInt(digits, 10, 64)
		return err == nil && v >= lo*1000 && v <= hi*1000
	}
	return false
}

// cardBareValidation judges a digit run without grouping: it must pass Luhn,
// carry a card prefix and not be a plausible timestamp.
func cardBareValidation(match string) validation {
	digits, ok := onlyDigits(match)
	if !ok || len(digits) < 13 || len(digits) > 19 {
		return validFail
	}
	return boolValidation(luhnValid(digits) && cardIIN(digits) && !plausibleTimestamp(digits))
}

// cardGroupedValidation judges a number in card grouping. Luhn passes. A Luhn
// failure is unknown (kept at the pattern score) when the grouping is that of
// a card and the prefix fits, and a failure (cue word needed) otherwise.
func cardGroupedValidation(match string) validation {
	digits, ok := onlyDigits(match)
	if !ok || len(digits) < 13 || len(digits) > 19 {
		return validFail
	}
	if luhnValid(digits) {
		return validPass
	}
	if cardIIN(digits) && cardGroupingPlausible(match) {
		return validUnknown
	}
	return validFail
}

// cardGroupingPlausible reports whether match is written like a card: groups
// of 4-4-4-4 or 4-6-5 separated by single spaces.
func cardGroupingPlausible(match string) bool {
	groups := strings.Split(match, " ")
	if len(groups) < 3 {
		return false
	}
	sizes := make([]int, len(groups))
	for i, g := range groups {
		sizes[i] = len(g)
	}
	eq := func(want ...int) bool {
		if len(sizes) != len(want) {
			return false
		}
		for i := range want {
			if sizes[i] != want[i] {
				return false
			}
		}
		return true
	}
	return eq(4, 4, 4, 4) || eq(4, 6, 5)
}

// cvvCues are the words that label a trailing group as a card security code.
var cvvCues = []string{"cvv", "cvc", "cid", "prüfziffer", "pruefziffer", "prüfnummer", "sicherheitscode", "security code"}

// cvvCueAfter reports whether a CVV label follows end closely.
func cvvCueAfter(text string, end int) bool {
	tail := text[end:]
	if len(tail) > 24 {
		tail = tail[:24]
	}
	tail = strings.ToLower(tail)
	for _, c := range cvvCues {
		if strings.Contains(tail, c) {
			return true
		}
	}
	return false
}

// cardPrefixLen refines a grouped match and returns the new end offset. A
// trailing group behind a comma or slash is cut off. A trailing group of three
// or four digits behind a space is cut off only when a CVV label follows and
// the digits before it are a valid card number; without a label a valid
// number of up to 19 digits stays whole, because masking too much is the safer
// error. Otherwise the longest valid prefix at a group boundary wins, and
// without one the whole match is kept. A hyphenated number whose first group is
// a year (2024-0815-0001-0023) is a reference, not a card. It reports false
// when the digits are not 13 to 19 or the match is such a reference.
func cardPrefixLen(text string, start, end int) (int, bool) {
	match := text[start:end]
	if strings.Contains(match[:4+1], "-") {
		if y, err := strconv.Atoi(match[:4]); err == nil && y >= 1900 && y <= 2100 {
			return 0, false
		}
	}
	valid := func(s string) bool {
		digits, ok := onlyDigits(s)
		return ok && len(digits) >= 13 && len(digits) <= 19 && luhnValid(digits)
	}
	if i := strings.LastIndexAny(match, " \t,/-"); i > 0 {
		group := match[i+1:]
		sepStart := i
		for sepStart > 0 && strings.IndexByte(" \t,/", match[sepStart-1]) >= 0 {
			sepStart--
		}
		sep := match[sepStart : i+1]
		if len(group) >= 1 && len(group) <= 4 {
			if strings.ContainsAny(sep, ",/") {
				if digits, ok := onlyDigits(match[:sepStart]); !ok || len(digits) < 13 || len(digits) > 19 {
					return 0, false
				}
				return start + sepStart, true
			}
			if len(group) >= 3 && cvvCueAfter(text, end) && valid(match[:sepStart]) {
				return start + sepStart, true
			}
		}
	}
	if valid(match) {
		return end, true
	}
	n := len(match)
	for n > 0 {
		if valid(match[:n]) {
			return start + n, true
		}
		i := strings.LastIndexAny(match[:n], " \t-")
		if i < 0 {
			break
		}
		n = i
	}
	if digits, ok := onlyDigits(match); !ok || len(digits) < 13 || len(digits) > 19 {
		return 0, false
	}
	return end, true
}

// phoneRefine settles the extent of an extended phone candidate. The greedy
// match may run into the digits that follow a + number ("+49 30 12345678
// 2024"), so when the candidate fails phoneStandsAloneIntl it is shortened to
// the previous separator. A shortened candidate is accepted only when it
// matches the complete phone pattern and passes the same checks. It reports
// false when no prefix qualifies.
func phoneRefine(text string, start, end int) (int, bool) {
	if phoneStandsAloneIntl(text, start, end) {
		return end, true
	}
	if text[start] != '+' {
		return 0, false
	}
	for end > start {
		cut := lastPhoneSeparator(text, start, end)
		if cut <= start {
			return 0, false
		}
		end = cut
		if phoneFull.MatchString(text[start:end]) && phoneStandsAloneIntl(text, start, end) {
			return end, true
		}
	}
	return 0, false
}

// lastPhoneSeparator returns the offset where the last run of separators
// inside text[start:end] begins, or -1 when there is none. The separators are
// space, hyphen, semicolon, no-break space and narrow no-break space.
func lastPhoneSeparator(text string, start, end int) int {
	i := end
	for i > start {
		r, size := utf8.DecodeLastRuneInString(text[start:i])
		if isPhoneSeparator(r) {
			for i > start {
				p, n := utf8.DecodeLastRuneInString(text[start:i])
				if !isPhoneSeparator(p) {
					break
				}
				i -= n
			}
			return i
		}
		i -= size
	}
	return -1
}

func isPhoneSeparator(r rune) bool {
	return r == ' ' || r == '-' || r == ';' || r == '\u00a0' || r == '\u202f'
}

// phoneStandsAlone rejects a phone number match that starts inside a word or
// digit run or is cut off in the middle of a digit run. Such a match is a
// fragment of a longer identifier (an IBAN, a tax ID, a card number). It also
// rejects matches that are all zeros, that start with two or more zeros
// without being an international prefix (0049 or 00 49), and digit runs that
// are part of a decimal number.
func phoneStandsAlone(text string, start, end int) bool {
	if !plausiblePhoneDigits(text[start:end]) {
		return false
	}
	if digitRunInDecimal(text, start, end) {
		return false
	}
	if start > 0 {
		r, _ := utf8.DecodeLastRuneInString(text[:start])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
		// Behind a digit-hyphen structure such as 2024-0815-001.
		if (r == '-' || r == '/') && start >= 2 && text[start-2] >= '0' && text[start-2] <= '9' {
			return false
		}
	}
	if end < len(text) {
		r, _ := utf8.DecodeRuneInString(text[end:])
		if unicode.IsDigit(r) {
			return false
		}
		if (r == '-' || r == '/') && end+1 < len(text) && asciiWordByte(text[end+1]) {
			return false
		}
	}
	return true
}

// phoneStandsAloneIntl is phoneStandsAlone for the extended phone recognizer.
// It additionally rejects + numbers that are a date, a timestamp, a decimal
// number, or a compact number glued to "=" or ":".
func phoneStandsAloneIntl(text string, start, end int) bool {
	if !plausiblePhoneDigits(text[start:end]) {
		return false
	}
	if digitRunInDecimal(text, start, end) {
		return false
	}
	if text[start] == '+' {
		if !plausibleInternationalDigits(text[start:end]) || phoneDateShape.MatchString(phoneCore(text[start:end])) {
			return false
		}
		if phoneCompact(text[start:end]) && start > 0 && (text[start-1] == '=' || text[start-1] == ':') {
			return false
		}
		if end < len(text) && (text[end] == '.' || text[end] == ',') {
			if r, _ := utf8.DecodeRuneInString(text[end+1:]); unicode.IsDigit(r) {
				return false
			}
		}
	}
	if start > 0 {
		r, _ := utf8.DecodeLastRuneInString(text[:start])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
		// Behind a digit-hyphen structure such as 2024-0815-001.
		if (r == '-' || r == '/') && start >= 2 && text[start-2] >= '0' && text[start-2] <= '9' {
			return false
		}
	}
	if end < len(text) {
		r, _ := utf8.DecodeRuneInString(text[end:])
		if unicode.IsDigit(r) {
			return false
		}
		if (r == '-' || r == '/') && end+1 < len(text) && asciiWordByte(text[end+1]) {
			return false
		}
	}
	return true
}

// phoneDateShape matches the digits of a + candidate that spell a date,
// YYYY-MM-DD or YYYYMMDD with an optional space or hyphen.
var phoneDateShape = regexp.MustCompile(`^\+(?:19|20)[0-9]{2}[` + phoneSep + `]?(?:0[1-9]|1[0-2])[` + phoneSep + `]?(?:0[1-9]|[12][0-9]|3[01])$`)

// phoneCompact reports whether an international candidate has no separator
// between its digits (an extension is ignored).
func phoneCompact(match string) bool {
	return strings.Trim(strings.Replace(phoneCore(match), "(0)", "", 1)[1:], "0123456789") == ""
}

// phoneFull matches a complete extended phone number, to vet a shortened
// candidate.
var phoneFull = regexp.MustCompile(phoneExprExt + `$`)

// phoneCore returns an international candidate without its extension.
func phoneCore(match string) string {
	if i := strings.IndexFunc(match, func(r rune) bool { return unicode.IsLetter(r) || r == ';' }); i >= 0 {
		match = match[:i]
	}
	return strings.TrimRight(match, " ")
}

// plausibleInternationalDigits reports whether an international number has
// between 8 and 15 digits, the range of E.164 numbers with country code. The
// trunk zero in "(0)" is not part of the number and is not counted; an
// extension is not counted either. A number written without any separator
// needs 11 digits, so that a signed timestamp such as +1700000000 or a date
// is no phone number.
func plausibleInternationalDigits(match string) bool {
	compact := phoneCompact(match)
	match = strings.Replace(phoneCore(match), "(0)", "", 1)
	minDigits := 8
	if compact {
		minDigits = 11
	}
	n := 0
	for i := 0; i < len(match); i++ {
		if match[i] >= '0' && match[i] <= '9' {
			n++
		}
	}
	return n >= minDigits && n <= 15
}

// nanpStandsAlone vets a North American candidate: no word character next to
// it, and not part of a dotted version number such as "212.555.0142.7" or
// "1.212.555.0142".
func nanpStandsAlone(text string, start, end int) bool {
	if !noWordAround(text, start, end) {
		return false
	}
	if start >= 2 && text[start-1] == '.' && text[start-2] >= '0' && text[start-2] <= '9' {
		return false
	}
	if end+1 < len(text) && text[end] == '.' && text[end+1] >= '0' && text[end+1] <= '9' {
		return false
	}
	return true
}

// digitRunInDecimal reports whether text[start:end] is a pure digit run
// without separators that sits directly next to a decimal separator and a
// digit, as in "1234567,0000000". Candidates with separators, a leading plus
// or a leading zero (the national trunk prefix) are never rejected here.
func digitRunInDecimal(text string, start, end int) bool {
	if start >= end || text[start] == '0' {
		return false
	}
	for i := start; i < end; i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	if start > 0 && (text[start-1] == '.' || text[start-1] == ',') {
		if r, _ := utf8.DecodeLastRuneInString(text[:start-1]); unicode.IsDigit(r) {
			return true
		}
	}
	if end < len(text) && (text[end] == '.' || text[end] == ',') {
		if r, _ := utf8.DecodeRuneInString(text[end+1:]); unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// plausiblePhoneDigits reports whether a phone candidate has a believable
// digit structure. It is false for an all-zero candidate and for a candidate
// that begins with "00" unless that is followed, after any spaces, hyphens or
// slashes, by a non-zero digit (an international prefix such as 0049 or 00 49).
func plausiblePhoneDigits(match string) bool {
	if strings.TrimLeft(match, "0 -/") == "" {
		return false
	}
	if !strings.HasPrefix(match, "00") {
		return true
	}
	rest := strings.TrimLeft(match[2:], " -/")
	return rest != "" && rest[0] >= '1' && rest[0] <= '9'
}

// wordRune reports whether r can be part of a word for guard purposes.
func wordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// noWordBefore reports whether the rune before start is neither a word rune
// nor a hyphen.
func noWordBefore(text string, start, _ int) bool {
	if start == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(text[:start])
	return !wordRune(r) && r != '-'
}

// noWordAround additionally requires that no word rune follows the match.
func noWordAround(text string, start, end int) bool {
	if !noWordBefore(text, start, end) {
		return false
	}
	if end >= len(text) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(text[end:])
	return !wordRune(r)
}

// noWordAroundLoose requires no word rune on either side, hyphens allowed.
func noWordAroundLoose(text string, start, end int) bool {
	if start > 0 {
		r, _ := utf8.DecodeLastRuneInString(text[:start])
		if wordRune(r) {
			return false
		}
	}
	if end < len(text) {
		r, _ := utf8.DecodeRuneInString(text[end:])
		if wordRune(r) {
			return false
		}
	}
	return true
}
