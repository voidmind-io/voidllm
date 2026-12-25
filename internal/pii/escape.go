package pii

// Text that arrives in a request can itself be serialized text: a tool result
// that holds JSON, a pasted log line, source code. There a value sits next to
// escape sequences ("\n" before an IBAN) or is spelled with them ("M\u00fcller"),
// which hides it from detectors that read the text as written. Detection
// therefore also runs on decoded views of a text, one per level of escaping,
// and maps what it finds back to the bytes of the text.

import (
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// errEscapeDepth is returned for text that is escaped more often than
// maxJSONNesting levels. It never carries content.
var errEscapeDepth = errors.New("pii: text is escaped too deeply")

// invalidEscapeWindow bounds how far inLiteralText looks around a position.
const invalidEscapeWindow = 256

// changeContext is the text kept on both sides of a newly decoded character for
// the detectors, more than any of them looks back for context. The edge then
// moves outward to whitespace, at most by changeContext again.
const changeContext = 256

// escapeUnit is a stretch of a view that is not a 1:1 copy of the source text:
// the decoded result of one escape sequence, or of several nested ones.
// Offsets are bytes; int32 is enough for any request body.
type escapeUnit struct {
	viewStart, viewEnd int32
	srcStart, srcEnd   int32
}

// textView is a text with some levels of escaping removed. units lists, in
// order, where it differs from the source text; fresh holds the offsets of the
// characters the last level decoded.
type textView struct {
	text  string
	units []escapeUnit
	fresh []int32
}

// unitBefore returns the index of the last unit that starts at or before pos in
// the view, or -1.
func (v *textView) unitBefore(pos int) int {
	return sort.Search(len(v.units), func(i int) bool { return int(v.units[i].viewStart) > pos }) - 1
}

// srcUnitBefore returns the index of the last unit that starts at or before pos
// in the source text, or -1.
func (v *textView) srcUnitBefore(pos int) int {
	return sort.Search(len(v.units), func(i int) bool { return int(v.units[i].srcStart) > pos }) - 1
}

// srcStart maps the start offset of a span of the view to the source text.
func (v *textView) srcStart(pos int) int {
	i := v.unitBefore(pos)
	if i < 0 {
		return pos
	}
	u := v.units[i]
	if pos < int(u.viewEnd) {
		return int(u.srcStart)
	}
	return int(u.srcEnd) + pos - int(u.viewEnd)
}

// srcEnd maps the exclusive end offset of a non-empty span of the view to the
// source text.
func (v *textView) srcEnd(pos int) int {
	i := v.unitBefore(pos - 1)
	if i < 0 {
		return pos
	}
	u := v.units[i]
	if pos-1 < int(u.viewEnd) {
		return int(u.srcEnd)
	}
	return int(u.srcEnd) + pos - int(u.viewEnd)
}

// unitAround returns the unit that holds the source offset pos strictly inside,
// so that a span starting or ending at pos would cut it.
func (v *textView) unitAround(pos int) (escapeUnit, bool) {
	i := v.srcUnitBefore(pos)
	if i < 0 || int(v.units[i].srcStart) >= pos || int(v.units[i].srcEnd) <= pos {
		return escapeUnit{}, false
	}
	return v.units[i], true
}

// viewPos maps a source offset to the view.
func (v *textView) viewPos(pos int) int {
	i := v.srcUnitBefore(pos)
	if i < 0 {
		return pos
	}
	u := v.units[i]
	if pos < int(u.srcEnd) {
		return int(u.viewStart)
	}
	return int(u.viewEnd) + pos - int(u.srcEnd)
}

// escapeAt reads the JSON escape sequence that starts at s[i], which is a
// backslash. It returns the decoded character and the length of the sequence; a
// length of 0 means that s[i:] does not start with a complete escape. Half of a
// surrogate pair stands for no character and reads as U+FFFD.
func escapeAt(s string, i int) (r rune, size int) {
	if i+1 >= len(s) {
		return 0, 0
	}
	switch s[i+1] {
	case 'n':
		return '\n', 2
	case 'r':
		return '\r', 2
	case 't':
		return '\t', 2
	case 'b':
		return '\b', 2
	case 'f':
		return '\f', 2
	case '"', '\\', '/':
		return rune(s[i+1]), 2
	case 'u':
		r, ok := hex4(s, i+2)
		if !ok {
			return 0, 0
		}
		if !utf16.IsSurrogate(r) {
			return r, 6
		}
		if i+7 < len(s) && s[i+6] == '\\' && s[i+7] == 'u' {
			if low, ok := hex4(s, i+8); ok {
				if pair := utf16.DecodeRune(r, low); pair != utf8.RuneError {
					return pair, 12
				}
			}
		}
		return utf8.RuneError, 6
	}
	return 0, 0
}

// hex4 reads the four hex digits at s[i:].
func hex4(s string, i int) (rune, bool) {
	if i+4 > len(s) {
		return 0, false
	}
	n, err := strconv.ParseUint(s[i:i+4], 16, 16)
	if err != nil {
		return 0, false
	}
	return rune(n), true
}

// decodeView removes one level of escaping from prev. Backslashes that do not
// start an escape sequence are kept. It reports whether anything changed.
func decodeView(prev *textView) (textView, bool) {
	in := prev.text
	var b strings.Builder
	var units []escapeUnit
	var fresh []int32
	done, old, shift := 0, 0, 0 // shift is view offset minus offset in in
	// keep takes over the units of prev that end before pos.
	keep := func(pos int) {
		for old < len(prev.units) && int(prev.units[old].viewEnd) <= pos {
			u := prev.units[old]
			u.viewStart += int32(shift)
			u.viewEnd += int32(shift)
			units = append(units, u)
			old++
		}
	}
	for i := strings.IndexByte(in, '\\'); i >= 0 && i < len(in); {
		r, size := escapeAt(in, i)
		if size == 0 {
			i++
		} else {
			if done == 0 && b.Len() == 0 {
				b.Grow(len(in))
			}
			keep(i)
			srcStart, srcEnd := prev.srcStart(i), prev.srcEnd(i+size)
			// Units of prev inside this sequence are part of the new one.
			for old < len(prev.units) && int(prev.units[old].viewStart) < i+size {
				old++
			}
			b.WriteString(in[done:i])
			start := b.Len()
			b.WriteRune(r)
			units = append(units, escapeUnit{
				viewStart: int32(start), viewEnd: int32(b.Len()),
				srcStart: int32(srcStart), srcEnd: int32(srcEnd),
			})
			fresh = append(fresh, int32(start))
			i += size
			done = i
			shift = b.Len() - done
		}
		next := strings.IndexByte(in[i:], '\\')
		if next < 0 {
			break
		}
		i += next
	}
	if b.Len() == 0 {
		return textView{}, false
	}
	keep(len(in))
	b.WriteString(in[done:])
	return textView{text: b.String(), units: units, fresh: fresh}, true
}

// textViews returns text followed by its decoded views, one per level of
// escaping. Text without a backslash has no views. Text that still holds escape
// sequences after maxJSONNesting levels is refused.
func textViews(text string) ([]textView, error) {
	views := []textView{{text: text}}
	for strings.IndexByte(views[len(views)-1].text, '\\') >= 0 {
		next, changed := decodeView(&views[len(views)-1])
		if !changed {
			break
		}
		if len(views) > maxJSONNesting {
			return nil, errEscapeDepth
		}
		views = append(views, next)
	}
	return views, nil
}

// changedRanges returns the parts of v that lie around newly decoded
// characters, merged and in order. The rest of v is text of the view before. It
// returns false when the whole view has to be searched.
func (v *textView) changedRanges() ([][2]int, bool) {
	text := v.text
	var out [][2]int
	total := 0
	for _, f := range v.fresh {
		pos := int(f)
		if n := len(out); n > 0 && pos+changeContext <= out[n-1][1] {
			continue
		}
		start, end := max(0, pos-changeContext), min(len(text), pos+changeContext)
		for limit := start - changeContext; start > 0 && !isASCIISpace(text[start-1]); start-- {
			if start <= limit {
				return nil, false
			}
		}
		for limit := end + changeContext; end < len(text) && !isASCIISpace(text[end]); end++ {
			if end >= limit {
				return nil, false
			}
		}
		if n := len(out); n > 0 && start <= out[n-1][1] {
			total += max(end, out[n-1][1]) - out[n-1][1]
			out[n-1][1] = max(end, out[n-1][1])
		} else {
			total += end - start
			out = append(out, [2]int{start, end})
		}
		if total > len(text)/2 {
			return nil, false
		}
	}
	return out, true
}

func isASCIISpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' }

// scanRanges returns the parts of view that the detectors have to search: all
// of the text itself, and of a decoded view what lies around the newly decoded
// characters.
func scanRanges(view *textView, level int) [][2]int {
	if level > 0 {
		if ranges, partial := view.changedRanges(); partial {
			return ranges
		}
	}
	return [][2]int{{0, len(view.text)}}
}

// findInRanges returns what find reports in the ranges of text, in offsets of
// text.
func findInRanges(text string, ranges [][2]int, find func(string) ([]Span, error)) ([]Span, error) {
	var out []Span
	for _, r := range ranges {
		found, err := find(text[r[0]:r[1]])
		if err != nil {
			return nil, err
		}
		out = slices.Grow(out, len(found))
		for _, sp := range found {
			sp.Start += r[0]
			sp.End += r[0]
			out = append(out, sp)
		}
	}
	return out, nil
}

// decodedOnly is implemented by the model detectors. They are asked about the
// fully decoded view of a text only, so that escaped text does not add to the
// texts the model has to check.
type decodedOnly interface {
	decodedViewOnly()
}

// decodedText returns text with all levels of escaping removed.
func decodedText(text string) (string, error) {
	views, err := textViews(text)
	if err != nil {
		return "", err
	}
	return views[len(views)-1].text, nil
}

// escapeHit is a span found in one view, in offsets of the source text.
type escapeHit struct {
	start, end int
	level      int
	typ        string
	// read is the readings of the text the finding belongs to, see
	// separatingDetector. A deeper finding explains an escape sequence only
	// for findings of the same reading.
	read reading
}

// reading is a way of searching a text for addresses.
type reading uint8

const (
	// readNow is what the detectors report.
	readNow reading = 1 << iota
	// readBefore is what they would report with addresses searched as ASCII
	// only and overlapping matches not joined.
	readBefore
	// readBoth is a finding of a detector that does not tell the two apart.
	readBoth = readNow | readBefore
)

// separatingDetector is implemented by the rules detector, whose findings
// linked to an email address are wider than what its recognizers find one by
// one. An escaped text is searched in both readings and each is aligned with
// the escape sequences on its own: what the narrower one takes in of them is
// not lost because a wider finding lies next to it, and the wider one adds no
// escaped white space to it.
type separatingDetector interface {
	separately(text string) (asBefore, besideAddresses []Span)
	readings(text string) (now, before []Span, differ bool)
}

// hitIndex answers whether any hit of one level or deeper overlaps a range.
type hitIndex struct {
	starts []int
	maxEnd []int
}

func (x hitIndex) overlaps(start, end int) bool {
	n := sort.SearchInts(x.starts, end)
	return n > 0 && x.maxEnd[n-1] > start
}

// compareHits orders hits by start, then the longer one first, then type, then
// the deeper level first. It is a total order, so equal hits are identical.
func compareHits(a, b escapeHit) int {
	switch {
	case a.start != b.start:
		return a.start - b.start
	case a.end != b.end:
		return b.end - a.end
	case a.typ != b.typ:
		return strings.Compare(a.typ, b.typ)
	case a.level != b.level:
		return b.level - a.level
	}
	return int(a.read) - int(b.read)
}

// levelIndex holds the hit index of each reading, by reading value: the hits
// that share a reading with it.
type levelIndex [readBoth + 1]hitIndex

// newHitIndexes returns, for every level, the indexes of the hits of that level
// and deeper. sorted must be ordered by start.
func newHitIndexes(sorted []escapeHit, levels int) []levelIndex {
	out := make([]levelIndex, levels)
	for level := 1; level < levels; level++ {
		for read := readNow; read <= readBoth; read++ {
			x := &out[level][read]
			for _, h := range sorted {
				if h.level < level || h.read&read == 0 {
					continue
				}
				end := h.end
				if n := len(x.maxEnd); n > 0 {
					end = max(end, x.maxEnd[n-1])
				}
				x.starts = append(x.starts, h.start)
				x.maxEnd = append(x.maxEnd, end)
			}
		}
	}
	return out
}

// inLiteralText reports whether the backslashes around the source offset pos
// are literal characters and not escaping, as in a Windows path: the run of text
// around pos, seen in view and bounded by spaces and quotes, holds a backslash
// that starts no escape sequence.
func inLiteralText(view *textView, pos int) bool {
	s := view.text
	p := min(view.viewPos(pos), len(s))
	from, to := p, p
	for from > 0 && p-from < invalidEscapeWindow && s[from-1] > ' ' && s[from-1] != '"' {
		from--
	}
	for to < len(s) && to-p < invalidEscapeWindow && s[to] > ' ' && s[to] != '"' {
		to++
	}
	for i := from; i < to; i++ {
		if s[i] != '\\' {
			continue
		}
		_, size := escapeAt(s, i)
		if size == 0 {
			return true
		}
		i += size - 1
	}
	return false
}

// cuts returns the unit of views[j] that a span starting or ending at pos would
// cut in half. An escape of a control character, such as "\t" or "\n", does not
// count where the backslash is literal text: those are the sequences a path can
// hold by chance.
func cuts(views []textView, j, pos int) (escapeUnit, bool) {
	u, cut := views[j].unitAround(pos)
	if cut && views[j].text[u.viewStart] < ' ' && inLiteralText(&views[j-1], pos) {
		return escapeUnit{}, false
	}
	return u, cut
}

// alignHit moves the ends of h so that it cuts no escape sequence of a deeper
// view in half. A cut means that h was found in text that is still escaped, such
// as the "n" of "\n" read as the first letter of a word. When a deeper view
// finds something in the same place, the sequence is not part of the value and
// is left out; otherwise the whole sequence is taken in.
func alignHit(h *escapeHit, views []textView, deeper []levelIndex) {
	for j := h.level + 1; j < len(views); j++ {
		explained := deeper[j][h.read].overlaps(h.start, h.end)
		if u, cut := cuts(views, j, h.start); cut {
			if explained || h.read == readNow && blank(views[j], u) {
				h.start = int(u.srcEnd)
			} else {
				h.start = int(u.srcStart)
			}
		}
		if u, cut := cuts(views, j, h.end); cut {
			if explained || h.read == readNow && blank(views[j], u) {
				h.end = int(u.srcStart)
			} else {
				h.end = int(u.srcEnd)
			}
		}
	}
}

// blank reports whether the unit u of v stands for white space or a control
// character, which is no part of a value.
func blank(v textView, u escapeUnit) bool {
	r, _ := utf8.DecodeRuneInString(v.text[u.viewStart:u.viewEnd])
	return unicode.IsSpace(r) || unicode.IsControl(r)
}

// valueSpan is a span of a source text together with the value it stands for,
// which is the span with as many levels of escaping removed as it was found at.
type valueSpan struct {
	Span
	value string
}

// findEscaped runs the detectors on every view of a text and returns the merged
// spans in offsets of the text, sorted and without overlaps.
func findEscaped(views []textView, detectors []Detector) ([]valueSpan, error) {
	var hits []escapeHit
	// add records the spans found in the part of a view that starts at off.
	add := func(level, off int, found []Span, read reading) {
		view := &views[level]
		hits = slices.Grow(hits, len(found))
		for _, s := range found {
			if s.Start < s.End {
				hits = append(hits, escapeHit{start: view.srcStart(off + s.Start), end: view.srcEnd(off + s.End), level: level, typ: s.Type, read: read})
			}
		}
	}
	// learned collects the name words of all views, which are then marked in all
	// of them: a name may be introduced where only one view can read it.
	learned := make(map[string]bool)
	ranges := make([][][2]int, len(views))
	// split is set when the two readings of separatingDetector differ anywhere.
	// Until that is known, the findings they share have no reading.
	split := false
	for level := range views {
		view := &views[level]
		ranges[level] = scanRanges(view, level)
		for _, d := range detectors {
			if sep, ok := d.(separatingDetector); ok {
				for _, r := range ranges[level] {
					now, before, differ := sep.readings(view.text[r[0]:r[1]])
					if !differ {
						add(level, r[0], now, 0)
						continue
					}
					split = true
					add(level, r[0], now, readNow)
					add(level, r[0], before, readBefore)
				}
				continue
			}
			var found []Span
			var err error
			if _, only := d.(decodedOnly); only {
				if level == len(views)-1 {
					found, err = d.Find(view.text)
				}
			} else {
				find := d.Find
				if l, ok := d.(nameLearner); ok {
					find = func(text string) ([]Span, error) { return l.findLearning(text, learned), nil }
				}
				found, err = findInRanges(view.text, ranges[level], find)
			}
			if err != nil {
				return nil, err
			}
			add(level, 0, found, readBoth)
		}
	}
	for _, d := range detectors {
		l, ok := d.(nameLearner)
		if !ok || len(learned) == 0 {
			continue
		}
		for level := range views {
			found, err := findInRanges(views[level].text, ranges[level], func(text string) ([]Span, error) {
				return l.findLearned(text, learned), nil
			})
			if err != nil {
				return nil, err
			}
			add(level, 0, found, readBoth)
		}
	}
	if len(hits) == 0 {
		return nil, nil
	}

	// Where the readings are the same everywhere, one hit stands for both.
	// Otherwise each is aligned on its own.
	for i, n := 0, len(hits); i < n; i++ {
		if hits[i].read != 0 {
			continue
		}
		if !split {
			hits[i].read = readBoth
			continue
		}
		hits[i].read = readNow
		hits = append(hits, hits[i])
		hits[len(hits)-1].read = readBefore
	}

	// The same hit is often found twice, by a detector and again by the pass
	// for learned names.
	slices.SortFunc(hits, compareHits)
	hits = slices.Compact(hits)
	deeper := newHitIndexes(hits, len(views))
	aligned := hits[:0]
	for _, h := range hits {
		alignHit(&h, views, deeper)
		if h.start < h.end {
			aligned = append(aligned, h)
		}
	}
	// The order makes the merge deterministic: for the same range the lowest
	// type wins, and the value is the one of the deepest level.
	slices.SortFunc(aligned, compareHits)

	// Overlapping hits are merged into their union, like deOverlap does. The
	// longest contribution decides the type and how often the union is decoded.
	var merged []escapeHit
	longest := 0
	for _, h := range aligned {
		n := len(merged)
		if n == 0 || h.start >= merged[n-1].end {
			merged = append(merged, h)
			longest = h.end - h.start
			continue
		}
		cur := &merged[n-1]
		same := h.start == cur.start && h.end == cur.end
		cur.end = max(cur.end, h.end)
		if h.end-h.start > longest {
			longest = h.end - h.start
			cur.typ, cur.level = h.typ, h.level
		} else if same {
			cur.level = max(cur.level, h.level)
		}
	}

	source := views[0].text
	out := make([]valueSpan, len(merged))
	for i, m := range merged {
		value := textView{text: source[m.start:m.end]}
		for range m.level {
			next, changed := decodeView(&value)
			if !changed {
				break
			}
			value = next
		}
		out[i] = valueSpan{Span: Span{Start: m.start, End: m.end, Type: m.typ}, value: value.text}
	}
	return out, nil
}

// replaceEscaped replaces what the detectors find in any view of an escaped
// text. The pseudonym needs no escaping, so it stands at every level of the
// text, and it stands for the decoded value.
func replaceEscaped(views []textView, detectors []Detector, replace func(typ, value string) (string, error)) (string, bool, error) {
	text := views[0].text
	spans, err := findEscaped(views, detectors)
	if err != nil || len(spans) == 0 {
		return text, false, err
	}
	var b strings.Builder
	b.Grow(len(text) + len(spans)*pseudonymLen)
	cursor := 0
	for _, s := range spans {
		b.WriteString(text[cursor:s.Start])
		pseudo, err := replace(s.Type, s.value)
		if err != nil {
			return "", false, err
		}
		b.WriteString(pseudo)
		cursor = s.End
	}
	b.WriteString(text[cursor:])
	return b.String(), true, nil
}
