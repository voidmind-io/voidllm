package pii

import (
	"unicode"
	"unicode/utf8"
)

// nameTok is one word of a text, found by tokenizeWords. Offsets are byte
// offsets into the tokenized text.
type nameTok struct {
	start, end int
	// capital is true when the first rune is an upper case letter.
	capital bool
	// allCaps is true when the token has at least two letters and no lower
	// case letter.
	allCaps bool
	// numeric is true when the token contains a digit.
	numeric bool
	// sentStart is true when the token opens a sentence: it is the first
	// word of the text, or follows a sentence ending full stop, question or
	// exclamation mark, or a blank line.
	sentStart bool
	// runes is the number of runes in the token.
	runes int
}

// abbreviations are lower case words after which a full stop does not end a
// sentence. Single letters are handled separately.
var abbreviations = map[string]struct{}{
	"dr": {}, "prof": {}, "hr": {}, "fr": {}, "hrn": {}, "frn": {}, "mr": {}, "mrs": {}, "ms": {}, "mx": {},
	"st": {}, "nr": {}, "med": {}, "dipl": {}, "ing": {}, "mag": {}, "bzw": {}, "ca": {}, "inkl": {},
	"ggf": {}, "evtl": {}, "vgl": {}, "z": {}, "usw": {}, "sog": {}, "tel": {}, "str": {}, "no": {},
	"jr": {}, "sr": {}, "rer": {}, "nat": {}, "jur": {}, "phil": {}, "habil": {}, "priv": {}, "doz": {},
	"univ": {}, "gez": {}, "hd": {}, "ggü": {}, "abt": {}, "fa": {}, "fam": {},
}

// maxSentenceAbbrevRunes is the length of the longest entry of abbreviations.
const maxSentenceAbbrevRunes = 5

// tokenizeWords splits text into word tokens. A token is a run of letters,
// marks and digits that may contain hyphens and apostrophes between letters
// ("Anna-Lena", "O'Brien"). It also tracks sentence starts for the sentence
// start rule: German capitalizes every noun, so a capitalized word at the
// start of a sentence is no evidence of a name.
func tokenizeWords(text string) []nameTok {
	toks := make([]nameTok, 0, len(text)/6+4)
	pending := true
	newlines := 0
	i := 0
	for i < len(text) {
		r, size := rune(text[i]), 1
		if r >= utf8.RuneSelf {
			r, size = utf8.DecodeRuneInString(text[i:])
		}
		if !isWordRune(r) {
			switch r {
			case '.':
				if !endsAbbreviation(text, toks) {
					pending = true
				}
			case '!', '?', '…':
				pending = true
			case '\n':
				newlines++
				if newlines >= 2 {
					pending = true
				}
				i += size
				continue
			}
			if r != ' ' && r != '\t' && r != '\r' {
				newlines = 0
			}
			i += size
			continue
		}
		newlines = 0
		start := i
		tok := nameTok{start: start, sentStart: pending}
		first := true
		prevLetter := false
		for i < len(text) {
			r, size = rune(text[i]), 1
			if r >= utf8.RuneSelf {
				r, size = utf8.DecodeRuneInString(text[i:])
			}
			switch {
			case isWordRune(r):
				tok.runes++
				if unicode.IsDigit(r) {
					tok.numeric = true
				}
				if first {
					tok.capital = unicode.IsUpper(r)
					tok.allCaps = tok.capital
					first = false
				} else if unicode.IsLower(r) {
					tok.allCaps = false
				}
				prevLetter = unicode.IsLetter(r)
				i += size
				continue
			case (r == '-' || r == '\'' || r == '’') && prevLetter && connectorFollowedByLetter(text, i+size):
				tok.runes++
				prevLetter = false
				i += size
				continue
			}
			break
		}
		tok.end = i
		if tok.runes < 2 {
			tok.allCaps = false
		}
		toks = append(toks, tok)
		pending = false
	}
	return toks
}

// isWordRune reports whether r can be part of a token: a letter, a digit or a
// combining mark.
func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.M, r)
}

// connectorFollowedByLetter reports whether the rune at pos is a letter.
func connectorFollowedByLetter(text string, pos int) bool {
	if pos >= len(text) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(text[pos:])
	return unicode.IsLetter(r)
}

// endsAbbreviation reports whether the full stop that follows the last token
// belongs to an abbreviation or an initial rather than ending a sentence.
func endsAbbreviation(text string, toks []nameTok) bool {
	if len(toks) == 0 {
		return false
	}
	last := toks[len(toks)-1]
	if last.numeric {
		return false
	}
	if last.runes == 1 {
		return true
	}
	// A longer word is no abbreviation. Reading it again at every full stop
	// that follows it would make the cost grow with the square of the length.
	if last.runes > maxSentenceAbbrevRunes {
		return false
	}
	word := lowerASCIIOrFold(text[last.start:last.end])
	_, ok := abbreviations[word]
	return ok
}

// lowerASCIIOrFold lower-cases s.
func lowerASCIIOrFold(s string) string {
	ascii := true
	upper := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= utf8.RuneSelf {
			ascii = false
			break
		}
		if c >= 'A' && c <= 'Z' {
			upper = true
		}
	}
	if ascii && !upper {
		return s
	}
	return foldRunes(s)
}
