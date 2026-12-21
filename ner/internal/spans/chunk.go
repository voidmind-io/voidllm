package spans

import (
	"unicode"
	"unicode/utf8"
)

// Window is a byte range [Start, End) of a text that is classified as one
// unit.
type Window struct {
	Start, End int
}

// unit is a whitespace-delimited word, or a piece of one that is too long for
// a single window, with its token cost.
type unit struct {
	start, end, cost int
}

// Plan splits text into windows of at most maxTokens tokens that overlap by
// about overlap tokens. Windows start and end at word boundaries, so a window
// never cuts a word, with one exception: a word too long to be a unit is
// split into pieces at character boundaries first (unspaced CJK text).
//
// The overlap is a guarantee, not a hint. For overlap >= 2, every substring of
// at most overlap tokens that starts and ends on a non-space character lies
// completely inside at least one window, so an entity of that size is never
// cut at every window boundary. To make that hold, words are split into pieces
// of at most (maxTokens-overlap+2)/2 tokens, and the next window starts at the
// first unit that leaves at least overlap-1 tokens in common. The overlap is
// capped at maxTokens-1. cost reports the token count of a word. Plan returns
// nil for text without non-space content.
func Plan(text string, cost func(string) int, maxTokens, overlap int) []Window {
	maxTokens = max(1, maxTokens)
	overlap = max(0, min(overlap, maxTokens-1))
	if overlap < 2 {
		overlap = 0
	}
	pieceMax := maxTokens
	if overlap > 0 {
		pieceMax = max(1, (maxTokens-overlap+2)/2)
	}
	units := splitUnits(text, cost, pieceMax)
	if len(units) == 0 {
		return nil
	}
	var out []Window
	for a := 0; a < len(units); {
		b, used := a, 0
		for b < len(units) && (b == a || used+units[b].cost <= maxTokens) {
			used += units[b].cost
			b++
		}
		out = append(out, Window{units[a].start, units[b-1].end})
		if b == len(units) {
			break
		}
		back, n := b, 0
		for back > a+1 && n < overlap-1 {
			back--
			n += units[back].cost
		}
		a = back
	}
	return out
}

func splitUnits(text string, cost func(string) int, maxTokens int) []unit {
	var units []unit
	i := 0
	for i < len(text) {
		r, size := utf8.DecodeRuneInString(text[i:])
		if unicode.IsSpace(r) {
			i += size
			continue
		}
		j := i
		for j < len(text) {
			r, size := utf8.DecodeRuneInString(text[j:])
			if unicode.IsSpace(r) {
				break
			}
			j += size
		}
		units = appendWord(units, text, i, j, cost, maxTokens)
		i = j
	}
	return units
}

// appendWord adds text[start:end] as one unit, or halves it at a character
// boundary until every piece fits maxTokens (or is a single character).
func appendWord(units []unit, text string, start, end int, cost func(string) int, maxTokens int) []unit {
	c := max(1, cost(text[start:end]))
	if c <= maxTokens || utf8.RuneCountInString(text[start:end]) <= 1 {
		return append(units, unit{start, end, c})
	}
	mid := start + (end-start)/2
	for mid < end && !utf8.RuneStart(text[mid]) {
		mid++
	}
	if mid >= end {
		mid = start
		_, size := utf8.DecodeRuneInString(text[start:])
		mid += size
	}
	units = appendWord(units, text, start, mid, cost, maxTokens)
	return appendWord(units, text, mid, end, cost, maxTokens)
}
