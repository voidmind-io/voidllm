package spans

import (
	"strings"

	"github.com/voidmind-io/voidllm/ner/internal/labels"
)

// Token is one classified token of a window: its BIO(ES) tag as emitted by
// the model, byte offsets relative to the window text and a score.
type Token struct {
	Tag        string
	Start, End int
	Score      float64
}

// Group turns per-token tags into spans. window is the text the tokens were
// computed on and base its byte offset in the full text, so the returned
// spans are in full-text coordinates. Tokens of the same entity type are
// joined when they carry an inside or end tag and only whitespace separates
// them; the span score is the mean token score. Spans carry the raw entity
// name as Type, not yet mapped to a contract label.
func Group(window string, tokens []Token, base int) []Span {
	var out []Span
	var cur *Span
	var n int
	var lastPrefix string
	flush := func() {
		if cur != nil {
			cur.Score = Round3(cur.Score / float64(n))
			out = append(out, *cur)
			cur = nil
		}
	}
	for _, t := range tokens {
		if t.Start < 0 || t.Start >= t.End || t.End > len(window) {
			continue
		}
		// Tokenizers can report an end offset inside a multi-byte character;
		// snap before joining, or the gap check would see half a character.
		t.Start, t.End = Snap(window, t.Start, t.End)
		prefix, name := labels.SplitTag(t.Tag)
		cont := cur != nil && cur.Type == name &&
			(prefix == "I" || prefix == "E") && lastPrefix != "E" && lastPrefix != "S" &&
			gapIsSpace(window, cur.End-base, t.Start)
		if !cont {
			flush()
			cur = &Span{Start: base + t.Start, End: base + t.End, Type: name}
			n = 0
		}
		cur.End = max(cur.End, base+t.End)
		cur.Score += t.Score
		n++
		lastPrefix = prefix
	}
	flush()
	return out
}

// gapIsSpace reports whether window[from:to] is empty or only whitespace.
// Overlapping tokens (to < from) count as adjacent.
func gapIsSpace(window string, from, to int) bool {
	if to <= from {
		return true
	}
	return strings.TrimSpace(window[from:to]) == ""
}
