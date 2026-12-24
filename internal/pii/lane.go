package pii

import (
	"bytes"
	"strings"
)

// textLane carries the hold-back state of one text field that arrives in
// pieces. Bytes that could be the start of a pseudonym stay in carry until the
// next fragment decides.
type textLane struct {
	carry []byte
	// pend holds the unfinished JSON escape at the end of the last fragment, for
	// normalizeEscapes.
	pend []byte
	// args marks a lane whose text is JSON, restored with escaping.
	args bool
	// norm marks a JSON lane whose \u escapes of pseudonym characters are
	// rewritten to the plain character before the hold-back looks at them.
	norm bool
	// auto marks a lane whose text is JSON only if it starts like it. It is
	// resolved by the first fragment with visible content.
	auto bool
	// prose marks an auto lane of message text: only an object, such as a
	// structured output, makes it JSON, and its bytes are never normalized.
	prose bool
}

// add appends frag to the carry and returns by how much the carry grew.
func (l *textLane) add(frag string) int {
	if l.auto {
		if t := strings.TrimLeft(frag, " \t\r\n"); t != "" {
			l.args = t[0] == '{' || t[0] == '[' && !l.prose
			l.norm = l.args && !l.prose
			l.auto = false
		}
	}
	if l.norm {
		frag = normalizeEscapes(&l.pend, frag)
	}
	l.carry = append(l.carry, frag...)
	return len(frag)
}

// restore restores the pseudonyms in text, escaped when the lane holds JSON.
func (l *textLane) restore(f *Filter, text string) string {
	if l.args {
		return f.restoreArgs(text)
	}
	return f.restoreText(text)
}

// release returns the restored carry without its last hold bytes, which stay.
func (l *textLane) release(f *Filter, hold int) string {
	n := len(l.carry) - hold
	if n <= 0 {
		return ""
	}
	out := l.restore(f, string(l.carry[:n]))
	l.carry = append([]byte(nil), l.carry[n:]...)
	return out
}

// flush ends the lane and returns what it held. A held "PII_" and more that an
// issued pseudonym starts with is a truncated pseudonym; anything else, such as
// a trailing "P", is ordinary text.
func (l *textLane) flush(f *Filter, issued []string) (string, error) {
	l.carry = append(l.carry, l.pend...)
	l.pend = nil
	if l.truncated(issued) {
		return "", errCarryNotEmpty
	}
	return l.release(f, 0), nil
}

// truncated reports whether the carry ends in a truncated issued pseudonym.
func (l *textLane) truncated(issued []string) bool {
	hold := holdBackLen(issued, l.carry)
	return bytes.HasPrefix(l.carry[len(l.carry)-hold:], []byte(pseudonymMarker))
}
