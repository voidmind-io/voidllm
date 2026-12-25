package pii

// The same words can be written with different bytes: macOS and many PDFs
// spell an umlaut as a letter followed by a combining mark, word processors put
// a non-breaking space between words, and wrapped text breaks a line there. The
// canonical form removes these differences and remembers which bytes of the
// text every rune came from, so that a match covers the text as written.

import (
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// firstComposingRune is the first rune that can compose with the one before it.
const firstComposingRune = 0x300

// composes reports whether the character at the start of s joins the one
// before it in composed form.
func composes(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return r >= firstComposingRune && !norm.NFC.PropertiesString(s).BoundaryBefore()
}

// spelledDifferently reports whether the canonical form of text can differ from
// it in a way that matters to a term: it holds composing characters, or, when
// spacing matters, anything but single spaces between words.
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
			if spacing && (c == ' ' && afterSpace || c >= '\t' && c <= '\r') {
				return true
			}
			afterSpace = c == ' '
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		if spacing && unicode.IsSpace(r) || composes(text[i:]) {
			return true
		}
		afterSpace = false
		i += size
	}
	return false
}

// canonicalRunes returns text composed (NFC), with every run of white space
// replaced by one space. starts holds, per rune, the byte of text it starts at,
// followed by len(text). The runes of one composed character share theirs.
func canonicalRunes(text string) (runes []rune, starts []int) {
	runes = make([]rune, 0, len(text))
	starts = make([]int, 0, len(text)+1)
	var composed []byte
	for i := 0; i < len(text); {
		r, size := rune(text[i]), 1
		if r >= utf8.RuneSelf {
			r, size = utf8.DecodeRuneInString(text[i:])
		}
		if unicode.IsSpace(r) {
			if n := len(runes); n == 0 || runes[n-1] != ' ' {
				runes = append(runes, ' ')
				starts = append(starts, i)
			}
			i += size
			continue
		}
		end := i + size
		for end < len(text) && text[end] >= utf8.RuneSelf && composes(text[end:]) {
			_, n := utf8.DecodeRuneInString(text[end:])
			end += n
		}
		if end == i+size {
			runes = append(runes, r)
			starts = append(starts, i)
		} else {
			composed = norm.NFC.AppendString(composed[:0], text[i:end])
			for rest := composed; len(rest) > 0; {
				c, n := utf8.DecodeRune(rest)
				runes = append(runes, c)
				starts = append(starts, i)
				rest = rest[n:]
			}
		}
		i = end
	}
	return runes, append(starts, len(text))
}
