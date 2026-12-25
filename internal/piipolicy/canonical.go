package piipolicy

// The same words can be written with different bytes: macOS and many PDFs
// spell an umlaut as a letter followed by a combining mark, word processors put
// a non-breaking space between words, and wrapped text breaks a line there. The
// canonical form removes these differences. The policy matcher scans it, and
// the identity of a term is taken from it.

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// firstComposingRune is the first rune that can compose with the one before it.
const firstComposingRune = 0x300

// Composes reports whether the character at the start of s joins the one
// before it in composed form.
func Composes(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return r >= firstComposingRune && !norm.NFC.PropertiesString(s).BoundaryBefore()
}

// NeedsNFC reports whether the character at the start of s can be written
// otherwise in composed form: it joins the one before it, or NFC changes it
// also on its own, as it does U+0958 or the Angstrom sign.
func NeedsNFC(s string) bool {
	r, size := utf8.DecodeRuneInString(s)
	if r < firstComposingRune {
		return false
	}
	p := norm.NFC.PropertiesString(s)
	// Only a character with a decomposition is changed on its own.
	return !p.BoundaryBefore() || (p.Decomposition() != nil && !norm.NFC.IsNormalString(s[:size]))
}

// CanonicalRunes returns text composed (NFC), with every run of white space
// replaced by one space. starts holds, per rune, the byte of text it starts at,
// followed by len(text). The runes of one composed character share theirs.
func CanonicalRunes(text string) (runes []rune, starts []int) {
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
		for end < len(text) && text[end] >= utf8.RuneSelf && Composes(text[end:]) {
			_, n := utf8.DecodeRuneInString(text[end:])
			end += n
		}
		if end == i+size && !NeedsNFC(text[i:]) {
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

// CanonicalTerm returns term trimmed and in canonical form, as the policy
// matcher compiles it before folding its case.
func CanonicalTerm(term string) string {
	runes, _ := CanonicalRunes(strings.TrimSpace(term))
	return string(runes)
}
