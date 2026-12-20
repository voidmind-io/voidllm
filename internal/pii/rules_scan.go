package pii

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// scanKind selects how a scanGroup finds candidate matches in a text. The
// kinds exist for speed: a full regexp scan per recognizer is too slow when
// more than twenty recognizers run on every string of every request, so each
// recognizer is routed to the cheapest scan that finds exactly its matches.
type scanKind int

const (
	// scanWindows runs the expression on windows around digit runs of at
	// least minDigitRun digits.
	scanWindows scanKind = iota
	// scanWhole runs the expression on the whole text. It is used for
	// expressions that start with a literal, which the regexp engine skips
	// to quickly.
	scanWhole
	// scanDigitRun matches maximal digit runs of runMin to runMax digits that
	// are not adjacent to a letter or underscore, the equivalent of
	// \b\d{runMin,runMax}\b.
	scanDigitRun
	// scanToken matches maximal ASCII word tokens of exactly runMin
	// characters that satisfy shape, the equivalent of \b<shape>\b.
	scanToken
	// scanAtWindows runs the expression on windows around '@' bytes.
	scanAtWindows
	// scanAnchored runs an expression that starts with ^ at every position
	// that holds a '0', '+' or '(' and is not preceded by a word byte.
	scanAnchored
)

// specPattern is the uncompiled description of one pattern of a recognizer.
type specPattern struct {
	// expr is the regular expression. It is empty for scanDigitRun and
	// scanToken.
	expr  string
	score float64
	// guard, when non-nil, vets a match using the surrounding text. It
	// replaces look-around assertions, which RE2 does not support.
	guard func(text string, start, end int) bool
	scan  scanKind
	// minDigitRun is the shortest digit run every match of a scanWindows
	// expression contains.
	minDigitRun int
	// requiredByte, when non-zero, must occur in the text for the pattern to
	// run at all.
	requiredByte byte
	// runMin and runMax bound the length of a scanDigitRun or scanToken
	// match.
	runMin, runMax int
	// shapeKey identifies shape for grouping; shape checks a scanToken match.
	shapeKey string
	shape    func(token string) bool
	// prefixLen, when non-zero, reports only the first prefixLen bytes of a
	// token and afterByte must follow the token. It finds a document number
	// at the start of a longer machine readable zone field, such as
	// C26311T473D<<: number, check digit and nationality code before '<'.
	prefixLen int
	afterByte byte
	// retryInside makes a scanAnchored scan continue one byte after the start
	// of a rejected candidate instead of at its end, so that a number that
	// starts inside the rejected text is still found.
	retryInside bool
}

// key identifies patterns that can share one scan.
func (p specPattern) key() string {
	return fmt.Sprintf("%d|%s|%d|%d|%d|%d|%s|%d|%d|%t", p.scan, p.expr, p.minDigitRun, p.requiredByte, p.runMin, p.runMax, p.shapeKey, p.prefixLen, p.afterByte, p.retryInside)
}

// groupUser is one recognizer pattern that consumes the matches of a group.
type groupUser struct {
	score float64
	guard func(text string, start, end int) bool
	// rec is the index of the owning recognizer in RulesDetector.recs.
	rec int
}

// scanGroup is one compiled scan and every pattern that uses it. Recognizers
// with identical scans (for example the ID card and the passport number) share
// one pass over the text.
type scanGroup struct {
	kind         scanKind
	re           *regexp.Regexp
	minDigitRun  int
	requiredByte byte
	runMin       int
	runMax       int
	shape        func(token string) bool
	prefixLen    int
	afterByte    byte
	retryInside  bool
	users        []groupUser
}

func newScanGroup(p specPattern) (*scanGroup, error) {
	g := &scanGroup{
		kind:         p.scan,
		minDigitRun:  p.minDigitRun,
		requiredByte: p.requiredByte,
		runMin:       p.runMin,
		runMax:       p.runMax,
		shape:        p.shape,
		prefixLen:    p.prefixLen,
		afterByte:    p.afterByte,
		retryInside:  p.retryInside,
	}
	if p.expr != "" {
		re, err := regexp.Compile(p.expr)
		if err != nil {
			return nil, fmt.Errorf("compile %q: %w", p.expr, err)
		}
		g.re = re
	}
	return g, nil
}

// scan calls emit for every candidate match of the group in text. emit
// returns the end of the span it reported, which may be shorter than the match
// when the recognizer refined it (a trailing CVV cut off, a trailing word
// dropped from an IBAN). The scan resumes at that end, so a second number that
// directly follows the first is not swallowed by the first match.
func (g *scanGroup) scan(text string, sc *scanState, emit func(start, end int) int) {
	if g.requiredByte != 0 && strings.IndexByte(text, g.requiredByte) < 0 {
		return
	}
	switch g.kind {
	case scanWhole:
		g.regexEach(text, 0, len(text), emit)
	case scanWindows:
		for _, w := range sc.digitWindows(g.minDigitRun) {
			g.regexEach(text, w.start, w.end, emit)
		}
	case scanDigitRun:
		resume := 0
		for _, r := range sc.digitRuns() {
			if n := r.end - r.start; r.start >= resume && n >= g.runMin && n <= g.runMax {
				resume = emit(r.start, r.end)
			}
		}
	case scanToken:
		resume := 0
		for _, t := range sc.tokens() {
			if t.start < resume || t.end-t.start != g.runMin || !g.shape(text[t.start:t.end]) {
				continue
			}
			if g.prefixLen == 0 {
				resume = emit(t.start, t.end)
			} else if t.end < len(text) && text[t.end] == g.afterByte {
				resume = emit(t.start, t.start+g.prefixLen)
			}
		}
	case scanAtWindows:
		for _, w := range sc.atWindows() {
			g.regexEach(text, w.start, w.end, emit)
		}
	case scanAnchored:
		cursor := 0
		for i := 0; i < len(text); i++ {
			if i < cursor || (text[i] != '0' && text[i] != '+' && text[i] != '(') {
				continue
			}
			if i > 0 && asciiWordByte(text[i-1]) {
				continue
			}
			end := i + anchoredMaxLen
			if end > len(text) {
				end = len(text)
			}
			if loc := g.re.FindStringIndex(text[i:end]); loc != nil {
				cursor = emit(i, i+loc[1])
			}
		}
	}
}

// regexEach runs the group's expression over text[lo:hi] one match at a time
// and resumes each search at the end of the span emit reported. The slice
// start gives the expression no left context; every expression that starts
// with a word boundary ends with one, and the others use guards that look at
// the whole text, so a search that resumes mid-text cannot start a false
// match.
func (g *scanGroup) regexEach(text string, lo, hi int, emit func(start, end int) int) {
	pos := lo
	for pos < hi {
		loc := g.re.FindStringIndex(text[pos:hi])
		if loc == nil {
			return
		}
		start, end := pos+loc[0], pos+loc[1]
		next := emit(start, end)
		if next <= start || next > end {
			next = end
		}
		if next <= pos {
			next = pos + 1
		}
		pos = next
	}
}

// anchoredMaxLen is the longest text a scanAnchored expression can match.
const anchoredMaxLen = 96

// window is a byte range of the text that a regexp is run on.
type window struct{ start, end int }

// windowPad is the number of bytes kept on both sides of a digit run. It
// covers the longest structured identifier (a spaced IBAN) plus separators.
const windowPad = 48

// windowSnap is how far a window edge may move outward to land on whitespace,
// so that word boundary assertions at the edge behave as on the full text.
const windowSnap = 24

// emailPadBefore and emailPadAfter size the window around an '@' byte: RFC
// 5321 limits a local part to 64 bytes and a domain to 255, plus the bytes
// the window edge may snap outward.
const (
	emailPadBefore = 80
	emailPadAfter  = 270
)

// scanState holds the per-text structures that several groups share. It lives
// for one Find call only.
type scanState struct {
	text     string
	runKinds []int
	runWins  [][]window
	digits   []window
	digitsOK bool
	toks     []window
	toksOK   bool
	ats      []window
	atsOK    bool
}

func newScanState(text string) *scanState {
	return &scanState{text: text}
}

// digitWindows returns merged windows around every digit run of at least
// minRun digits.
func (s *scanState) digitWindows(minRun int) []window {
	for i, r := range s.runKinds {
		if r == minRun {
			return s.runWins[i]
		}
	}
	var out []window
	text := s.text
	n := len(text)
	for i := 0; i < n; {
		if text[i] < '0' || text[i] > '9' {
			i++
			continue
		}
		j := i
		for j < n && text[j] >= '0' && text[j] <= '9' {
			j++
		}
		if j-i >= minRun {
			out = mergeWindow(out, window{start: snapLeft(text, i-windowPad), end: snapRight(text, j+windowPad)})
		}
		i = j
	}
	s.runKinds = append(s.runKinds, minRun)
	s.runWins = append(s.runWins, out)
	return out
}

// atWindows returns merged windows around every '@' byte.
func (s *scanState) atWindows() []window {
	if s.atsOK {
		return s.ats
	}
	s.atsOK = true
	text := s.text
	for off := 0; off < len(text); {
		i := strings.IndexByte(text[off:], '@')
		if i < 0 {
			break
		}
		pos := off + i
		s.ats = mergeWindow(s.ats, window{start: snapLeft(text, pos-emailPadBefore), end: snapRight(text, pos+emailPadAfter)})
		off = pos + 1
	}
	return s.ats
}

// mergeWindow appends w to out, merging it into the last window when they
// overlap. Windows arrive in ascending order.
func mergeWindow(out []window, w window) []window {
	if n := len(out); n > 0 && w.start <= out[n-1].end {
		if w.end > out[n-1].end {
			out[n-1].end = w.end
		}
		return out
	}
	return append(out, w)
}

// digitRuns returns the maximal ASCII digit runs of the text that are not
// adjacent to a letter or underscore.
func (s *scanState) digitRuns() []window {
	if s.digitsOK {
		return s.digits
	}
	s.digitsOK = true
	text := s.text
	n := len(text)
	for i := 0; i < n; {
		if text[i] < '0' || text[i] > '9' {
			i++
			continue
		}
		j := i
		for j < n && text[j] >= '0' && text[j] <= '9' {
			j++
		}
		if (i == 0 || !asciiWordByte(text[i-1])) && (j == n || !asciiWordByte(text[j])) {
			s.digits = append(s.digits, window{i, j})
		}
		i = j
	}
	return s.digits
}

// minTokenLen and maxTokenLen bound the word tokens that scanToken groups
// look at.
const (
	minTokenLen = 9
	maxTokenLen = 13
)

// tokens returns the maximal ASCII word tokens of minTokenLen to maxTokenLen
// bytes.
func (s *scanState) tokens() []window {
	if s.toksOK {
		return s.toks
	}
	s.toksOK = true
	text := s.text
	n := len(text)
	for i := 0; i < n; {
		if !asciiWordByte(text[i]) {
			i++
			continue
		}
		j := i
		for j < n && asciiWordByte(text[j]) {
			j++
		}
		if l := j - i; l >= minTokenLen && l <= maxTokenLen {
			s.toks = append(s.toks, window{i, j})
		}
		i = j
	}
	return s.toks
}

// asciiWordByte reports whether c is an ASCII letter, digit or underscore,
// the characters that make a regexp word boundary \b.
func asciiWordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// startsWord is a guard that requires that no letter, digit or underscore
// precedes the match. It stands in for a leading word boundary on expressions
// that begin with a literal.
func startsWord(text string, start, _ int) bool {
	return start == 0 || !asciiWordByte(text[start-1])
}

// leadingDigitNonZero requires the first digit of a match not to be 0.
func leadingDigitNonZero(text string, start, _ int) bool {
	return text[start] != '0'
}

// elsterStates are the two digit prefixes of the 13 digit federal tax number
// that stand for a single state: the first digits of the four digit federal
// tax office number (BUFA-Nr.). North Rhine-Westphalia (5) and Bavaria (9) use
// a single digit and are handled separately.
var elsterStates = map[string]struct{}{
	"10": {}, "11": {}, "21": {}, "22": {}, "23": {}, "24": {}, "26": {}, "27": {}, "28": {},
	"30": {}, "31": {}, "32": {}, "40": {}, "41": {},
}

// elsterPrefix requires the state prefix of the 13 digit federal tax number
// at the start of a match: 5 (NRW), 9 (Bavaria) or one of elsterStates.
func elsterPrefix(text string, start, _ int) bool {
	if c := text[start]; c == '5' || c == '9' {
		return true
	}
	_, ok := elsterStates[text[start:start+2]]
	return ok
}

// snapLeft moves pos left to a position that follows whitespace (or the text
// start) when one is within windowSnap bytes, and otherwise to a rune start.
func snapLeft(text string, pos int) int {
	if pos <= 0 {
		return 0
	}
	for k := pos; k > 0 && pos-k < windowSnap; k-- {
		if isSpaceByte(text[k-1]) {
			return k
		}
	}
	for pos > 0 && !utf8.RuneStart(text[pos]) {
		pos--
	}
	return pos
}

// snapRight moves pos right to a whitespace position (or the text end) when
// one is within windowSnap bytes, and otherwise to a rune start.
func snapRight(text string, pos int) int {
	if pos >= len(text) {
		return len(text)
	}
	for k := pos; k < len(text) && k-pos < windowSnap; k++ {
		if isSpaceByte(text[k]) {
			return k
		}
	}
	for pos < len(text) && !utf8.RuneStart(text[pos]) {
		pos++
	}
	return pos
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\n' || c == '\t' || c == '\r'
}
