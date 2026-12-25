package pii

import (
	"unicode"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/piipolicy"
)

// spelledDifferently reports whether the canonical form of text
// (piipolicy.CanonicalRunes) can differ from it in a way that matters to a
// term: it holds composing characters or ones NFC rewrites, or, when spacing matters, anything but
// single spaces between words.
func spelledDifferently(text string, spacing bool) bool {
	afterSpace := false
	for i := 0; i < len(text); {
		c := text[i]
		if c > ' ' && c < utf8.RuneSelf {
			afterSpace = false
			i++
			continue
		}
		if c < utf8.RuneSelf {
			if spacing && ((c == ' ' && afterSpace) || (c >= '\t' && c <= '\r')) {
				return true
			}
			afterSpace = c == ' '
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		if (spacing && unicode.IsSpace(r)) || piipolicy.NeedsNFC(text[i:]) {
			return true
		}
		afterSpace = false
		i += size
	}
	return false
}
