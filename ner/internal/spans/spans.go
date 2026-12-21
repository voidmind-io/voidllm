// Package spans holds the offset logic of the detection helper: UTF-8 byte
// offsets, snapping to character boundaries, word expansion, chunking of long
// texts and merging of overlapping results.
package spans

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"unicode"
	"unicode/utf8"
)

// Span is one detected entity. Start and End are half-open UTF-8 byte offsets
// into the text at Index of the request.
type Span struct {
	Index int     `json:"index"`
	Start int     `json:"start"`
	End   int     `json:"end"`
	Type  string  `json:"type"`
	Score float64 `json:"score"`
}

// ErrInvalidSpan is returned by Validate for a span that violates the
// /v1/detect contract.
var ErrInvalidSpan = errors.New("invalid span")

// Snap moves start back and end forward to the nearest character boundaries.
// Tokenizers can report offsets inside a multi-byte character (for example
// for CJK text), which the contract does not allow. Out-of-range input is
// clamped to the text.
func Snap(text string, start, end int) (int, int) {
	start = max(0, min(start, len(text)))
	end = max(start, min(end, len(text)))
	for start > 0 && start < len(text) && !utf8.RuneStart(text[start]) {
		start--
	}
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	return start, end
}

// isWordRune reports whether r continues a word for expansion. Scripts that
// are written without spaces between words (Han, Hiragana, Katakana, Thai)
// never continue a word, because expansion would swallow the whole run.
func isWordRune(r rune) bool {
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai) {
		return false
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

// Expand snaps [start, end) to character boundaries, drops leading and
// trailing whitespace (byte-level BPE tokens carry their leading space) and
// grows the span to whole words, so a model that marks only a word piece still
// yields the full word. The result is empty (start == end) when only
// whitespace was covered.
func Expand(text string, start, end int) (int, int) {
	start, end = Snap(text, start, end)
	for start < end {
		r, size := utf8.DecodeRuneInString(text[start:])
		if !unicode.IsSpace(r) {
			break
		}
		start += size
	}
	for end > start {
		r, size := utf8.DecodeLastRuneInString(text[:end])
		if !unicode.IsSpace(r) {
			break
		}
		end -= size
	}
	if start == end {
		return start, end
	}
	for start > 0 {
		r, size := utf8.DecodeLastRuneInString(text[:start])
		if !isWordRune(r) {
			break
		}
		start -= size
	}
	for end < len(text) {
		r, size := utf8.DecodeRuneInString(text[end:])
		if !isWordRune(r) {
			break
		}
		end += size
	}
	return start, end
}

// Merge unions overlapping spans of the same index and type, which are the
// duplicates that overlapping windows produce. Spans that merely touch stay
// separate (two adjacent locations are two entities). The merged span keeps
// the highest score. The result is sorted by index, start
// and type.
func Merge(in []Span) []Span {
	s := append([]Span(nil), in...)
	sort.Slice(s, func(i, j int) bool {
		if s[i].Index != s[j].Index {
			return s[i].Index < s[j].Index
		}
		if s[i].Type != s[j].Type {
			return s[i].Type < s[j].Type
		}
		return s[i].Start < s[j].Start
	})
	var out []Span
	for _, sp := range s {
		if n := len(out); n > 0 && out[n-1].Index == sp.Index && out[n-1].Type == sp.Type && sp.Start < out[n-1].End {
			out[n-1].End = max(out[n-1].End, sp.End)
			out[n-1].Score = max(out[n-1].Score, sp.Score)
			continue
		}
		out = append(out, sp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Index != out[j].Index {
			return out[i].Index < out[j].Index
		}
		if out[i].Start != out[j].Start {
			return out[i].Start < out[j].Start
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// Validate checks the spans against the contract the proxy enforces:
// the index is in range, 0 <= start < end <= len(text), start and end sit on
// character boundaries and the score is a finite number in [0, 1].
func Validate(texts []string, in []Span) error {
	for i, sp := range in {
		if sp.Index < 0 || sp.Index >= len(texts) {
			return fmt.Errorf("span %d index out of range: %w", i, ErrInvalidSpan)
		}
		t := texts[sp.Index]
		if sp.Start < 0 || sp.Start >= sp.End || sp.End > len(t) {
			return fmt.Errorf("span %d bounds: %w", i, ErrInvalidSpan)
		}
		if !utf8.RuneStart(t[sp.Start]) || (sp.End < len(t) && !utf8.RuneStart(t[sp.End])) {
			return fmt.Errorf("span %d not on a character boundary: %w", i, ErrInvalidSpan)
		}
		if !(sp.Score >= 0 && sp.Score <= 1) {
			return fmt.Errorf("span %d score: %w", i, ErrInvalidSpan)
		}
	}
	return nil
}

// Round3 rounds f to three decimal places and clamps the result to [0, 1].
func Round3(f float64) float64 {
	return min(1, max(0, math.Floor(f*1000+0.5)/1000))
}
