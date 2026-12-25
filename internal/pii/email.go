package pii

// Email addresses are found by looking at the characters around every '@'. The
// structured rules and the name rules share this search, so both agree on where
// an address starts and ends.
//
// The local part and the domain hold the ASCII characters of an address and the
// letters, marks and digits of every script, except the scripts that are written
// without spaces between words: there the text around an address is not told
// apart from the address, so such a character ends it. The last part of the
// domain is either made of the letters a to z or holds none of them, so that a
// word ending attached to the address is not taken for a part of it.

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// unspacedScripts are the scripts written without spaces between words.
var unspacedScripts = []*unicode.RangeTable{
	unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai,
	unicode.Lao, unicode.Khmer, unicode.Myanmar,
}

// unspacedRune reports whether r is written in running text without spaces. The
// listed code points are used by Japanese only, but Unicode files them under no
// script of their own: the long vowel marks, the voicing marks and the vertical
// repeat marks.
func unspacedRune(r rune) bool {
	switch {
	case r >= 0x3031 && r <= 0x3035, r == 0x303C, r >= 0x3099 && r <= 0x309C,
		r == 0x30FC, r == 0xFF70, r == 0xFF9E, r == 0xFF9F:
		return true
	}
	return unicode.In(r, unspacedScripts...)
}

// addressRune reports whether the non-ASCII rune r can be part of an address.
func addressRune(r rune) bool {
	return r >= utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r)) && !unspacedRune(r)
}

func asciiLetter(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func asciiAlnum(c byte) bool { return asciiLetter(c) || (c >= '0' && c <= '9') }

// localByte reports whether the ASCII byte c can be part of a local part.
func localByte(c byte) bool {
	return asciiAlnum(c) || c == '.' || c == '_' || c == '%' || c == '+' || c == '-'
}

// findEmails returns the byte ranges of the email addresses of text, in order
// and without overlaps. Its cost grows linearly with the length of text: the
// search to both sides of an '@' stops at the next one.
func findEmails(text string) []window {
	var out []window
	prevEnd := 0
	for off := 0; off < len(text); {
		i := strings.IndexByte(text[off:], '@')
		if i < 0 {
			break
		}
		at := off + i
		off = at + 1
		if at < prevEnd {
			continue
		}
		start := localStart(text, prevEnd, at)
		first := trimLocal(text, start, at)
		// A local part that the address before has taken completely: the two
		// are one stretch, so that the second domain is not left over.
		merge := first == at && start == prevEnd && len(out) > 0 && endsInLocalRune(text[:prevEnd])
		if first == at && !merge {
			continue
		}
		end, ok := domainEnd(text, at+1)
		if !ok {
			continue
		}
		if merge {
			out[len(out)-1].end = end
		} else {
			out = append(out, window{first, end})
		}
		prevEnd = end
	}
	return out
}

// endsInLocalRune reports whether the last character of s can be part of a
// local part.
func endsInLocalRune(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	if r < utf8.RuneSelf {
		return localByte(byte(r))
	}
	return addressRune(r)
}

// localStart returns where the characters of a local part that end at the '@'
// at byte at begin, not before lo.
func localStart(text string, lo, at int) int {
	i := at
	for i > lo {
		if c := text[i-1]; c < utf8.RuneSelf {
			if !localByte(c) {
				break
			}
			i--
			continue
		}
		r, size := utf8.DecodeLastRuneInString(text[lo:i])
		if !addressRune(r) {
			break
		}
		i -= size
	}
	return i
}

// trimLocal moves the start of a local part to its first character that can
// open one. A mark belongs to the character before it. Punctuation opens an
// address only directly after an ASCII letter, digit or underscore, as the
// word boundary of a regular expression does.
func trimLocal(text string, start, at int) int {
	for start < at {
		if c := text[start]; c < utf8.RuneSelf {
			if (c == '.' || c == '%' || c == '+' || c == '-') && (start == 0 || !asciiWordByte(text[start-1])) {
				start++
				continue
			}
			break
		}
		r, size := utf8.DecodeRuneInString(text[start:])
		if !unicode.IsMark(r) {
			break
		}
		start += size
	}
	return start
}

// domainEnd reads the domain that starts at byte from and returns where the
// address ends: after the rightmost part that can be the last one. It reports
// false when the text holds no domain with such a part.
func domainEnd(text string, from int) (int, bool) {
	end, found := 0, false
	for i := from; i < len(text); {
		c := text[i]
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(text[i:])
			if !addressRune(r) {
				break
			}
			i += size
			continue
		}
		if !asciiAlnum(c) && c != '.' && c != '-' {
			break
		}
		if c == '.' && i > from {
			if e, ok := lastPartEnd(text, i+1); ok {
				end, found = e, true
			}
		}
		i++
	}
	return end, found
}

// lastPartEnd reports whether a last part of a domain starts at byte from, and
// where it ends. It is either at least two of the letters a to z that no digit
// or underscore follows, or at least two letters and marks of other scripts
// that no ASCII letter, digit or underscore follows.
func lastPartEnd(text string, from int) (int, bool) {
	i := from
	for i < len(text) && asciiLetter(text[i]) {
		i++
	}
	if i > from {
		if i-from < 2 || (i < len(text) && asciiWordByte(text[i])) {
			return 0, false
		}
		// A mark after the last letter is part of that character.
		for i < len(text) && text[i] >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(text[i:])
			if !unicode.IsMark(r) || unspacedRune(r) {
				break
			}
			i += size
		}
		return i, true
	}
	runes := 0
	for i < len(text) && text[i] >= utf8.RuneSelf {
		r, size := utf8.DecodeRuneInString(text[i:])
		if !addressRune(r) || unicode.IsDigit(r) || (runes == 0 && !unicode.IsLetter(r)) {
			break
		}
		runes++
		i += size
	}
	if runes < 2 || (i < len(text) && asciiWordByte(text[i])) {
		return 0, false
	}
	return i, true
}
