package pii

import (
	"bufio"
	"compress/gzip"
	"embed"
	"fmt"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

//go:embed gazetteer_packs/*.txt gazetteer_packs/*.txt.gz
var embeddedPacks embed.FS

// Roles of a gazetteer. A gazetteer without a role is matched with the term
// automaton, character by character. A gazetteer with a role is loaded into
// the word-level Lexicon, which scales to tens of thousands of entries and
// feeds the name rules.
const (
	// RoleFirstName marks a list of given names.
	RoleFirstName = "firstname"
	// RoleSurname marks a list of family names.
	RoleSurname = "surname"
	// RolePlace marks a list of place names.
	RolePlace = "place"
)

// maxPackDecompressedBytes caps the size of one decompressed embedded pack.
const maxPackDecompressedBytes = 16 << 20

// maxGazetteerMatches is the maximum number of raw automaton hits (before
// word-boundary filtering) allowed for a single Find call. Exceeding this
// cap causes Find to return an error so the request is rejected fail-closed
// rather than silently truncated. Truncation would leave PII unmasked;
// rejection is always safer. 200 000 is well above any realistic match
// density for legitimate input and low enough to bound per-request work.
const maxGazetteerMatches = 200_000

// Gazetteer describes a named collection of terms that identify a single PII
// type (e.g. city names, company suffixes). The Locale field is selection
// metadata only; matching itself is language-blind.
type Gazetteer struct {
	// Name is the unique identifier used to select this pack in config
	// (e.g. "company-forms", "de-cities").
	Name string
	// Locale is an informational BCP-47 locale tag (e.g. "de", "universal").
	// It has no effect on matching behaviour.
	Locale string
	// Type is the PII type label assigned to spans matched by this gazetteer
	// (e.g. "ORG", "CITY").
	Type string
	// Terms is the list of terms to match. Empty terms are ignored.
	Terms []string
	// Role, when non-empty, selects word-level matching instead of the term
	// automaton: one of RoleFirstName, RoleSurname or RolePlace. In a pack
	// file it is set with a "# role:" header.
	Role string
	// RulesOnly makes the gazetteer evidence for the name rules only: its
	// terms never match on their own. In a pack file it is set with the
	// header "# match: rules-only".
	RulesOnly bool
	// CollidingTerms lists terms of a role gazetteer that are also ordinary
	// words. They never match on their own and, as given names, need a
	// known family name next to them before the name rules fire. In a pack
	// file they are the lines that start with "~".
	CollidingTerms []string
}

// GazetteerOptions controls matching behaviour of a GazetteerDetector.
type GazetteerOptions struct {
	// CaseInsensitive folds the case of both dictionary terms and the scanned
	// text before matching. Original byte offsets are always preserved in the
	// returned Spans. Default: true. Terms of up to 3 runes written
	// entirely in uppercase, such as "AB", "AG" or "LLC", are still matched
	// with exact case, so that "ab" in running text is not mistaken for a
	// company form. Mixed-case or lowercase short terms ("Ltd", "Oy", "Jan")
	// stay case-insensitive. This applies to embedded packs and operator
	// terms alike, so an operator who writes a short name in all caps
	// ("LI") gets exact-case matching for it.
	CaseInsensitive bool
	// FullyCaseInsensitive turns off the exact-case rule for short all-caps
	// terms, so every term matches in any case. It is for operator and policy
	// terms; the shipped packs keep the rule they were designed with.
	FullyCaseInsensitive bool
	// AnySpelling also matches a term where the text spells it differently
	// without reading differently: in decomposed Unicode form, with other
	// Unicode spaces, or with several spaces or line breaks between its words.
	// Spans cover the text as written. It is for policy terms.
	AnySpelling bool
}

// GazetteerDetector finds PII spans using a set of gazetteer term lists.
// It is built once and safe for concurrent Find calls; all state is
// read-only after construction.
//
// Case folding: when GazetteerOptions.CaseInsensitive is true, matching
// uses simple per-rune unicode.ToLower folding (see foldRunes). This does
// not perform Unicode full case folding, so variants such as "ß" vs "ss",
// Greek final sigma, and, without GazetteerOptions.AnySpelling,
// NFC/NFD-different accented forms are not matched. Operators should add
// spelling and case variants to their gazetteer lists for full coverage.
type GazetteerDetector struct {
	matcher *acMatcher
	opts    GazetteerOptions
	// lex holds the word-level role gazetteers. It is never nil.
	lex *Lexicon
	// customLists is the number of word lists that are not shipped packs.
	customLists int
	// spacedTerms is set when a term holds a space, so that the spacing of a
	// text matters under GazetteerOptions.AnySpelling.
	spacedTerms bool
}

// CustomLists returns the number of the operator's own word lists the
// detector was loaded with: one per file of the configured directories and
// one per inline term group.
func (d *GazetteerDetector) CustomLists() int { return d.customLists }

// Lexicon returns the word-level lexicon built from the role gazetteers. The
// name rules use it as evidence. It is empty when no role gazetteer is loaded.
func (d *GazetteerDetector) Lexicon() *Lexicon {
	return d.lex
}

// maxAbbreviationRunes is the longest term, in runes, that is treated as an
// abbreviation by exactCaseAbbreviation.
const maxAbbreviationRunes = 3

// exactCaseAbbreviation reports whether term is a short abbreviation written
// entirely in uppercase (such as "AB", "AG" or "LLC"). Such terms collide
// with ordinary words when folded ("ab", "se"), so they are matched with
// exact case even when case-insensitive matching is on. Mixed-case and
// lowercase short terms ("Ltd", "Oy", "Jan") stay case-insensitive.
func exactCaseAbbreviation(term string) bool {
	if utf8.RuneCountInString(term) > maxAbbreviationRunes {
		return false
	}
	hasUpper := false
	for _, r := range term {
		if unicode.IsLower(r) {
			return false
		}
		if unicode.IsUpper(r) {
			hasUpper = true
		}
	}
	return hasUpper
}

// foldWith folds s for matching under opts: simple case folding when
// FullyCaseInsensitive is set, the per-rune lower casing otherwise. Both keep
// one output rune per input rune.
func foldWith(opts GazetteerOptions, s string) string {
	if opts.FullyCaseInsensitive {
		return piipolicy.Fold(s)
	}
	return foldRunes(s)
}

// foldRunes lowercases s one rune at a time using unicode.ToLower, guaranteeing
// a strict 1:1 rune correspondence between the input and output strings.
// Both the dictionary term normalization and the scan-text folding in Find use
// this function so the two sides are always folded identically — a requirement
// for correct byte-offset alignment in the returned Spans.
//
// Documented limitation (FIX 6): foldRunes uses simple per-rune unicode.ToLower,
// not Unicode full case folding (golang.org/x/text/unicode/norm or cases.Fold).
// As a result, the following variants are NOT matched by CaseInsensitive mode:
//
//   - "ß" (U+00DF) vs "ss": unicode.ToLower('ß') == 'ß'; it does NOT expand to
//     "ss", so Straße and STRASSE are treated as distinct strings. Operators
//     must add both spelling variants to their gazetteer lists.
//   - Greek final sigma (ς / σ): treated as distinct runes by unicode.ToLower.
//   - NFC/NFD-different forms of accented characters (e.g. "é" as U+00E9 vs
//     "e" + U+0301): not normalized; operators should use a single canonical form.
//
// Full Unicode case folding or NFC normalization would require changing rune
// count or byte length, which would break the security-critical 1:1
// rune-index-to-byte-offset mapping. Accepting a slightly weaker matching model
// is the correct tradeoff for a privacy-critical anonymizer where incorrect
// byte offsets could silently mis-mask a different text region.
func foldRunes(s string) string {
	runes := []rune(s)
	for i, r := range runes {
		runes[i] = unicode.ToLower(r)
	}
	return string(runes)
}

// NewGazetteerDetector builds a GazetteerDetector from the given gazetteers.
// One Aho-Corasick automaton is compiled from all terms across all gazetteers;
// each term carries its gazetteer's Type.
//
// When opts.CaseInsensitive is true (the default), terms are folded to
// lowercase for the automaton dictionary, and the input text is also folded
// before scanning. Matches are then mapped back to original byte offsets in the
// returned Spans.
//
// Returns an error if the total number of automaton states would exceed
// maxGazetteerStates (see ahocorasick.go).
func NewGazetteerDetector(gazes []Gazetteer, opts GazetteerOptions) (*GazetteerDetector, error) {
	// Collect all (term, type) pairs, deduplicating identical (norm, type) pairs.
	type termKey struct {
		norm  string
		exact string
		typ   string
	}
	seen := make(map[termKey]struct{})
	var terms []acTerm
	lex := newLexicon()
	spaced := false

	for _, g := range gazes {
		if g.Role != "" {
			switch g.Role {
			case RoleFirstName, RoleSurname, RolePlace:
				lex.add(g)
			default:
				return nil, fmt.Errorf("pii: gazetteer %q: unknown role %q", g.Name, g.Role)
			}
			continue
		}
		for _, raw := range g.Terms {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			if opts.AnySpelling {
				canon, _ := canonicalRunes(raw)
				raw = string(canon)
				spaced = spaced || strings.ContainsRune(raw, ' ')
			}
			norm := raw
			if opts.CaseInsensitive {
				norm = foldWith(opts, raw)
			}
			exact := ""
			if opts.CaseInsensitive && !opts.FullyCaseInsensitive && exactCaseAbbreviation(raw) {
				exact = raw
			}
			k := termKey{norm: norm, exact: exact, typ: g.Type}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			terms = append(terms, acTerm{norm: norm, exact: exact, typ: g.Type})
		}
	}

	matcher, err := newACMatcher(terms)
	if err != nil {
		return nil, err
	}

	return &GazetteerDetector{matcher: matcher, opts: opts, lex: lex, spacedTerms: spaced}, nil
}

// Find returns all non-overlapping PII spans in text where a gazetteer term
// matches at a whole-token boundary. Whole-token filtering: a match at
// [start, end) is accepted only when the rune before start and the rune after
// end are NOT Unicode letters or digits (or the match is at the start/end of
// the string). This prevents partial-word matches such as "Berg" matching
// inside "Bergmann".
//
// When multiple spans overlap, the leftmost match wins; ties are broken by
// longest match (same policy as RegexDetector). The returned Spans use byte
// offsets into the original text, regardless of whether case folding was used.
//
// Find returns an error when the number of raw automaton hits before boundary
// filtering exceeds maxGazetteerMatches. The caller must treat this as a
// hard failure (fail-closed): an over-cap condition means the input is
// pathologically term-dense and cannot be safely processed — partial results
// would risk leaving PII unmasked. The request must be rejected rather than
// forwarded with incomplete anonymization.
func (d *GazetteerDetector) Find(text string) ([]Span, error) {
	if len(text) == 0 {
		return nil, nil
	}
	spans, err := d.findTerms(text)
	if err != nil {
		return nil, err
	}
	if d.lex.empty() {
		return spans, nil
	}
	lexSpans := d.lex.standaloneSpans(text, tokenizeWords(text))
	if len(lexSpans) == 0 {
		return spans, nil
	}
	return mergeSpans(spans, lexSpans), nil
}

// mergeSpans combines two span lists into one list without overlaps: the
// leftmost span wins, ties go to the longest. It joins term matches with the
// word-level spans of the name lexicon and keeps the behavior of the name
// detection; only overlapping term matches are merged to a union (findTerms).
func mergeSpans(a, b []Span) []Span {
	all := make([]Span, 0, len(a)+len(b))
	all = append(all, a...)
	all = append(all, b...)
	sort.Slice(all, func(i, j int) bool {
		if all[i].Start != all[j].Start {
			return all[i].Start < all[j].Start
		}
		return all[i].End > all[j].End
	})
	out := all[:0]
	cursor := 0
	for _, s := range all {
		if s.Start < cursor {
			continue
		}
		out = append(out, s)
		cursor = s.End
	}
	return out
}

// findTerms runs the term automaton over text.
func (d *GazetteerDetector) findTerms(text string) ([]Span, error) {
	if len(d.matcher.states) == 0 {
		return nil, nil
	}

	// Build the rune slice to scan and, per rune, the byte offset in text it
	// starts at, followed by len(text). A rune ends where the next one starts,
	// so matches map back to the text as written. In the canonical form the
	// runes of one composed character share their offset and a run of white
	// space is one rune.
	//
	// Note: Find assumes valid UTF-8 input. The proxy guarantees this via
	// Sonic ConfigStd JSON parsing before detection. If the input contains
	// invalid UTF-8, []rune yields U+FFFD replacement characters whose byte
	// lengths differ from the original sequences, causing the offsets to be
	// incorrect for the affected positions.
	var origRunes []rune
	var runeByteStart []int
	// scanned is origRunes as a string.
	scanned := text
	if d.opts.AnySpelling && spelledDifferently(text, d.spacedTerms) {
		origRunes, runeByteStart = canonicalRunes(text)
		scanned = string(origRunes)
	} else {
		origRunes = []rune(text)
		runeByteStart = make([]int, len(origRunes)+1)
		byteOff := 0
		for i, r := range origRunes {
			runeByteStart[i] = byteOff
			n := utf8.RuneLen(r)
			if n < 0 {
				// origRunes comes from []rune(text) so all runes are valid;
				// treat the impossible case as 1 to avoid corrupting byteOff.
				n = 1
			}
			byteOff += n
		}
		runeByteStart[len(origRunes)] = len(text)
	}
	// The scan slice is folded by the function used for the dictionary, which
	// keeps one rune for every rune.
	scanRunes := origRunes
	if d.opts.CaseInsensitive {
		scanRunes = []rune(foldWith(d.opts, scanned))
	}

	// Run the automaton over the (possibly folded) rune slice, applying the
	// word-boundary filter inline to avoid materializing all raw hits before
	// filtering. The cap is checked against the raw hit count (before
	// boundary filtering) so that a dictionary attack via a term-dense input
	// is detected even when most hits are rejected by the boundary filter.
	var filtered []acMatch
	cur := int32(0)
	rawCount := 0
	states := d.matcher.states
	terms := d.matcher.terms

	for pos, r := range scanRunes {
		// Follow failure links until we find a valid goto or reach root.
		for cur != 0 {
			if _, ok := states[cur].children[r]; ok {
				break
			}
			cur = states[cur].fail
		}
		if next, ok := states[cur].children[r]; ok {
			cur = next
		}

		// Collect all outputs at this state (term matches ending at pos+1).
		for _, tIdx := range states[cur].output {
			t := terms[tIdx]
			startRune := pos + 1 - t.runeLen
			// An exact-case term that does not match the original case is
			// not a hit and does not count toward the cap.
			if t.exact != "" && string(origRunes[startRune:pos+1]) != t.exact {
				continue
			}
			rawCount++
			if rawCount > maxGazetteerMatches {
				return nil, fmt.Errorf("pii: gazetteer: match count exceeded %d for a single input (request rejected)", maxGazetteerMatches)
			}
			// Apply word-boundary filter inline so only whole-token hits
			// are kept; this avoids a separate allocation for all raw hits.
			if isWordBoundary(origRunes, runeByteStart, startRune, pos+1) {
				filtered = append(filtered, acMatch{
					startRune: startRune,
					endRune:   pos + 1,
					termIdx:   int(tIdx),
				})
			}
		}
	}

	if len(filtered) == 0 {
		return nil, nil
	}

	// Sort: leftmost first; on tie, longest first (largest endRune first).
	sort.Slice(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		if a.startRune != b.startRune {
			return a.startRune < b.startRune
		}
		return a.endRune > b.endRune
	})

	// Leftmost-longest selection. A match that overlaps the previous one
	// extends it to the union, so no character of any matched term is left
	// unmasked (a term that begins inside another one would otherwise be
	// dropped together with its tail).
	result := make([]Span, 0, len(filtered))
	cursor := 0
	for _, m := range filtered {
		if m.startRune < cursor {
			if m.endRune > cursor {
				result[len(result)-1].End = runeByteStart[m.endRune]
				cursor = m.endRune
			}
			continue
		}
		result = append(result, Span{
			Start: runeByteStart[m.startRune],
			End:   runeByteStart[m.endRune],
			Type:  d.matcher.terms[m.termIdx].typ,
		})
		cursor = m.endRune
	}
	return result, nil
}

// isWordBoundary reports whether a match at [startRune, endRune) in runes is
// at a whole-token boundary. The character before startRune and the one after
// endRune-1 must not start with a Unicode letter or digit. Runes that share a
// start offset are one character of the text (a letter with marks that do not
// compose), which a match must not cut.
func isWordBoundary(runes []rune, starts []int, startRune, endRune int) bool {
	if startRune > 0 {
		i := startRune - 1
		if starts[i] == starts[startRune] {
			return false
		}
		for i > 0 && starts[i-1] == starts[i] {
			i--
		}
		if unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) {
			return false
		}
	}
	if endRune < len(runes) {
		next := runes[endRune]
		if starts[endRune] == starts[endRune-1] || unicode.IsLetter(next) || unicode.IsDigit(next) {
			return false
		}
	}
	return true
}

// embeddedPackRegistry maps pack names to their embedded Gazetteer loaded from
// the embedded file system. Packs are loaded lazily by loadEmbeddedPack and
// cached here.
var embeddedPackRegistry = map[string]string{
	"company-forms": "gazetteer_packs/company-forms.txt",
	"de-cities":     "gazetteer_packs/de-cities.txt",
	"de-firstnames": "gazetteer_packs/de-firstnames.txt",

	// Packs generated from Wikidata (CC0) by scripts/genpiipacks. They are
	// stored gzip-compressed and decompressed only when selected.
	"de-firstnames-large": "gazetteer_packs/de-firstnames-large.txt.gz",
	"en-firstnames":       "gazetteer_packs/en-firstnames.txt.gz",
	"de-surnames":         "gazetteer_packs/de-surnames.txt.gz",
	"en-surnames":         "gazetteer_packs/en-surnames.txt.gz",
	"de-places":           "gazetteer_packs/de-places.txt.gz",
	"en-places":           "gazetteer_packs/en-places.txt.gz",
}

// commonPackPath is the core pack of the most frequent German given names.
const commonPackPath = "gazetteer_packs/core-firstnames-de.txt.gz"

// corePackPaths are the small embedded lists of the most common given names.
// The name rules always load them; they never match on their own.
var corePackPaths = []string{
	commonPackPath,
	"gazetteer_packs/core-firstnames-en.txt.gz",
}

// loadEmbeddedPack loads a Gazetteer from an embedded pack file by name.
// Returns an error for unknown pack names.
func loadEmbeddedPack(name string) (Gazetteer, error) {
	path, ok := embeddedPackRegistry[name]
	if !ok {
		return Gazetteer{}, fmt.Errorf("pii: gazetteer: unknown embedded pack %q", name)
	}
	f, err := embeddedPacks.Open(path)
	if err != nil {
		return Gazetteer{}, fmt.Errorf("pii: gazetteer: open embedded pack %q: %w", name, err)
	}
	defer f.Close()
	return parseEmbeddedPack(f, path, name)
}

// parseEmbeddedPack parses an embedded pack file, decompressing it first when
// its name ends in .gz. The decompressed size is capped.
func parseEmbeddedPack(f io.Reader, path, name string) (g Gazetteer, err error) {
	if !strings.HasSuffix(path, ".gz") {
		return parseGazetteerFile(f, name)
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		return Gazetteer{}, fmt.Errorf("pii: gazetteer: decompress pack %q: %w", name, err)
	}
	defer func() {
		if cerr := zr.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("pii: gazetteer: close pack %q: %w", name, cerr)
		}
	}()
	return parseGazetteerFile(io.LimitReader(zr, maxPackDecompressedBytes), name)
}

// maxGazetteerFiles is the maximum total number of *.txt files read across
// all loadGazetteerDir calls in one LoadGazetteerDetector invocation.
// Exceeding this limit causes an error at startup so that a misconfigured
// set of directories (e.g. pointing at /usr/share) fails fast rather than
// reading thousands of files before the trie cap fires.
const maxGazetteerFiles = 256

// maxGazetteerBytes is the maximum total byte volume read across all files
// in all loadGazetteerDir calls in one LoadGazetteerDetector invocation
// (64 MiB). Together with maxGazetteerFiles this bounds the startup I/O
// surface for operator-supplied gazetteer directories.
const maxGazetteerBytes = 64 << 20 // 64 MiB

// loadGazetteerDir reads every *.txt regular file in dir and appends the
// resulting Gazetteers to *out. The shared counters *fileCount and
// *totalBytes are incremented as files are processed; both limits are
// enforced globally across all directories in a single loader run.
//
// Returns an error if dir does not exist, cannot be read, the cumulative
// number of *.txt files across all dirs exceeds maxGazetteerFiles, or the
// cumulative byte volume exceeds maxGazetteerBytes.
func loadGazetteerDir(dir string, out *[]Gazetteer, fileCount *int, totalBytes *int64) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("pii: gazetteer: dir %q: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("pii: gazetteer: %q is not a directory", dir)
	}

	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}

		// FIX 3: skip symlinks and any non-regular file (FIFOs, devices,
		// sockets). Symlinks are excluded explicitly to prevent an operator
		// from pointing a symlink into a sensitive path that bypasses the
		// byte-volume cap. FIFOs and device files would stall os.Open
		// indefinitely at startup.
		//
		// d.Type() returns the file-mode type bits. A regular file has no
		// type bits set (Type() == 0); a symlink has ModeSymlink set;
		// FIFOs, sockets, and devices have their own bits. We use
		// d.Type().IsRegular() (i.e. Type() == 0) as the affirmative check
		// so that any future special-file type is also skipped by default.
		if !d.Type().IsRegular() {
			return nil
		}

		if !strings.HasSuffix(d.Name(), ".txt") {
			return nil
		}

		*fileCount++
		if *fileCount > maxGazetteerFiles {
			return fmt.Errorf("pii: gazetteer: directory exceeds %d file limit", maxGazetteerFiles)
		}

		// Use d.Info() for the file size. Since we confirmed the entry is a
		// regular file above, Info() reflects the file itself, not a symlink
		// target, and will not block on a FIFO.
		fi, statErr := d.Info()
		if statErr != nil {
			return fmt.Errorf("pii: gazetteer: stat %q: %w", path, statErr)
		}
		*totalBytes += fi.Size()
		if *totalBytes > maxGazetteerBytes {
			return fmt.Errorf("pii: gazetteer: directory exceeds %d byte limit", maxGazetteerBytes)
		}

		f, openErr := os.Open(path)
		if openErr != nil {
			return fmt.Errorf("pii: gazetteer: open %q: %w", path, openErr)
		}
		defer f.Close()

		name := strings.TrimSuffix(d.Name(), ".txt")
		g, parseErr := parseGazetteerFile(f, name)
		if parseErr != nil {
			return fmt.Errorf("pii: gazetteer: parse %q: %w", path, parseErr)
		}
		*out = append(*out, g)
		return nil
	})
}

// parseGazetteerFile reads a gazetteer text file from r and returns a Gazetteer.
// The file format is:
//
//	# locale: <locale>   (optional comment header)
//	# type: <TYPE>       (required comment header; sets the PII type)
//	<term>               (one term per line)
//	# <comment>          (ignored)
//	                     (blank lines ignored)
//
// The name parameter sets Gazetteer.Name. The type parsed from a "# type:"
// header (uppercased) is required — a file with an empty or missing "# type:"
// header is considered malformed and returns an error. This is consistent with
// inline-term validation in LoadGazetteerDetector, which also rejects empty types.
func parseGazetteerFile(r io.Reader, name string) (Gazetteer, error) {
	g := Gazetteer{
		Name: name,
	}

	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			// Parse metadata headers.
			rest := strings.TrimSpace(line[1:])
			if strings.HasPrefix(rest, "locale:") {
				g.Locale = strings.TrimSpace(rest[len("locale:"):])
			} else if strings.HasPrefix(rest, "type:") {
				g.Type = strings.TrimSpace(strings.ToUpper(rest[len("type:"):]))
			} else if strings.HasPrefix(rest, "role:") {
				g.Role = strings.TrimSpace(strings.ToLower(rest[len("role:"):]))
			} else if strings.HasPrefix(rest, "match:") {
				g.RulesOnly = strings.TrimSpace(strings.ToLower(rest[len("match:"):])) == "rules-only"
			}
			continue
		}
		if g.Role != "" && strings.HasPrefix(line, "~") {
			if term := strings.TrimSpace(line[1:]); term != "" {
				g.CollidingTerms = append(g.CollidingTerms, term)
			}
			continue
		}
		g.Terms = append(g.Terms, line)
	}
	if err := scanner.Err(); err != nil {
		return Gazetteer{}, fmt.Errorf("pii: gazetteer: scan: %w", err)
	}
	// FIX 5: reject files with an empty or missing # type: header. An empty
	// type would create anonymous spans whose pseudonyms collide across types
	// and whose meaning is undefined. Consistent with inline-term validation
	// which also rejects empty types.
	if g.Type == "" {
		return Gazetteer{}, fmt.Errorf("pii: gazetteer: file %q: missing or empty '# type:' header", name)
	}
	return g, nil
}
