package pii

// This file reads and rewrites request documents without decoding them into
// maps and slices, so that the memory a walk needs does not grow with the
// number of array elements. Values are sub-slices of the body. Only the member
// positions of an object are held, and only rewritten values are allocated.
//
// Every function that takes a value expects one JSON value of a validated
// document without surrounding whitespace. requestDocument, jsonObject and the
// array functions return values like that, and so does decoding into
// jsonx.RawMessage, so no caller trims a value again.

import (
	"bytes"
	"cmp"
	stdjson "encoding/json"
	"math"
	"slices"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// maxNesting is the number of objects and arrays a document can nest.
const maxNesting = 4096

// requestDocument validates body and returns its value without surrounding
// whitespace. Syntax and string contents are checked strictly, nesting is
// limited to maxNesting levels, and each invalid UTF-8 byte is replaced by
// U+FFFD, as jsonx.Unmarshal replaces it. It reports false for every other
// body. body is never modified; the value is a copy of it when bytes had to be
// replaced, or when much of it is whitespace.
func requestDocument(body []byte) (jsonx.RawMessage, bool) {
	if !stdjson.Valid(body) {
		return nil, false
	}
	if !utf8.Valid(body) {
		body = correctUTF8(body)
	}
	// Member positions are 32 bit, with one bit spare.
	if len(body) > math.MaxInt32 {
		return nil, false
	}
	space, depth := measure(body)
	if depth > maxNesting {
		return nil, false
	}
	// A walk reads a value once for every level around it, and whitespace costs
	// as much to read as content. Much of it is therefore removed up front, so
	// that it is read once. The encoders drop it from a rewritten body anyway,
	// and an unchanged body is forwarded as it was received.
	if space > len(body)/8 {
		body = stripSpace(body, len(body)-space)
	}
	start := skipSpace(body, 0)
	end := skipValue(body, start)
	return body[start:end:end], true
}

// correctUTF8 returns a copy of b with each byte that is not part of a valid
// UTF-8 sequence replaced by U+FFFD.
func correctUTF8(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && n == 1 {
			out = utf8.AppendRune(out, utf8.RuneError)
		} else {
			out = append(out, b[i:i+n]...)
		}
		i += n
	}
	return out
}

// isSpace reports whether c is JSON whitespace.
func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\t' || c == '\r' }

// measure returns the number of whitespace bytes outside of strings in the
// valid document b, and how deeply its objects and arrays nest.
func measure(b []byte) (space, depth int) {
	open := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			i = skipString(b, i) - 1
		case '{', '[':
			open++
			depth = max(depth, open)
		case '}', ']':
			open--
		case ' ', '\n', '\t', '\r':
			space++
		}
	}
	return space, depth
}

// stripSpace returns a copy of the valid document b without the whitespace
// outside of strings. size is the length of the result.
func stripSpace(b []byte, size int) []byte {
	out := make([]byte, 0, size)
	// b[from:i] is still to be copied.
	from := 0
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '"':
			i = skipString(b, i) - 1
		case isSpace(b[i]):
			out = append(out, b[from:i]...)
			from = i + 1
		}
	}
	return append(out, b[from:]...)
}

// isNull reports whether the value raw is the JSON null.
func isNull(raw jsonx.RawMessage) bool { return string(raw) == "null" }

// skipSpace returns the position of the first byte at or after i that is not
// JSON whitespace.
func skipSpace(b []byte, i int) int {
	for i < len(b) && isSpace(b[i]) {
		i++
	}
	return i
}

// skipString returns the position after the string literal that starts at i.
func skipString(b []byte, i int) int {
	for j := i + 1; ; j++ {
		q := bytes.IndexByte(b[j:], '"')
		if q < 0 {
			return len(b)
		}
		j += q
		// The quote ends the literal unless an odd number of backslashes
		// precedes it.
		n := j - 1
		for n > i && b[n] == '\\' {
			n--
		}
		if (j-1-n)%2 == 0 {
			return j + 1
		}
	}
}

// skipValue returns the position after the value that starts at i.
func skipValue(b []byte, i int) int {
	if i >= len(b) {
		return i
	}
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for i < len(b) {
			switch b[i] {
			case '"':
				i = skipString(b, i)
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return i
	}
	for i < len(b) {
		switch b[i] {
		case ',', '}', ']', ' ', '\n', '\t', '\r':
			return i
		}
		i++
	}
	return i
}

// appendCompact appends src, a piece of a valid document that starts and ends
// outside of string literals, the way the JSON encoder writes raw values:
// without whitespace, and with the characters that are unsafe in HTML escaped
// inside strings.
func appendCompact(dst, src []byte) []byte {
	const hex = "0123456789abcdef"
	inString := false
	// src[from:i] is still to be copied.
	from := 0
	for i := 0; i < len(src); i++ {
		c := src[i]
		if !inString {
			switch c {
			case '"':
				inString = true
			case ' ', '\n', '\t', '\r':
				dst = append(dst, src[from:i]...)
				from = i + 1
			}
			continue
		}
		switch c {
		case '"':
			inString = false
		case '\\':
			i++
		case '<', '>', '&':
			dst = append(dst, src[from:i]...)
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
			from = i + 1
		case 0xe2:
			// U+2028 and U+2029.
			if i+2 < len(src) && src[i+1] == 0x80 && src[i+2]&^1 == 0xa8 {
				dst = append(dst, src[from:i]...)
				dst = append(dst, '\\', 'u', '2', '0', '2', hex[src[i+2]&0xf])
				i += 2
				from = i + 1
			}
		}
	}
	return append(dst, src[from:]...)
}

// decodeString returns the value of a string. Like decoding into a Go string it
// reads null as "" and reports false for every other value.
func decodeString(raw jsonx.RawMessage) (string, bool) {
	if len(raw) >= 2 && raw[0] == '"' && bytes.IndexByte(raw, '\\') < 0 {
		return string(raw[1 : len(raw)-1]), true
	}
	// Other values are refused without asking the decoder, which would cost an
	// allocation for each of them.
	if len(raw) == 0 || raw[0] != '"' && raw[0] != 'n' {
		return "", false
	}
	return unmarshalString(raw)
}

// unmarshalString decodes raw with the JSON decoder.
func unmarshalString(raw jsonx.RawMessage) (string, bool) {
	var s string
	if jsonx.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// isArray reports whether raw is a JSON array.
func isArray(raw jsonx.RawMessage) bool { return len(raw) > 0 && raw[0] == '[' }

// eachElement calls fn with every element of the array raw and the position it
// starts at, in order, and stops at the first error.
func eachElement(raw jsonx.RawMessage, fn func(start int, elem jsonx.RawMessage) error) error {
	for i := skipSpace(raw, 1); i < len(raw) && raw[i] != ']'; {
		end := skipValue(raw, i)
		if err := fn(i, raw[i:end:end]); err != nil {
			return err
		}
		if i = skipSpace(raw, end); i < len(raw) && raw[i] == ',' {
			i = skipSpace(raw, i+1)
		}
	}
	return nil
}

// rewriteArray calls fn with every element of the array raw, in order. When fn
// reports a change it returns a new array with the replaced elements, written
// as by appendCompact, and otherwise raw itself. Nothing is kept per element.
func rewriteArray(raw jsonx.RawMessage, fn func(elem jsonx.RawMessage) (jsonx.RawMessage, bool, error)) (jsonx.RawMessage, bool, error) {
	var out []byte
	// raw[done:] is not yet in out.
	done := 0
	err := eachElement(raw, func(start int, elem jsonx.RawMessage) error {
		replaced, did, err := fn(elem)
		if err != nil || !did {
			return err
		}
		if out == nil {
			out = make([]byte, 0, len(raw)+len(raw)/8)
		}
		out = appendCompact(out, raw[done:start])
		out = appendCompact(out, replaced)
		done = start + len(elem)
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if out == nil {
		return raw, false, nil
	}
	return appendCompact(out, raw[done:]), true, nil
}

// arenaKey marks a member position that points into jsonObject.arena.
const arenaKey = 1 << 31

// member is the position of one object member: its name and its value.
type member struct{ key, keyEnd, val, valEnd uint32 }

// jsonObject is an object read without copying it. Its members are unique and
// sorted by name; of a repeated name the last member counts.
type jsonObject struct {
	raw     jsonx.RawMessage
	members []member
	// arena holds the names that are not spelled as they read, and added ones.
	arena []byte
	// changed holds the replaced values, by member.val, which is unique.
	changed map[uint32]jsonx.RawMessage
	// added counts the members that set added.
	added uint32
}

// countedObjectBytes is the object size from which the members are counted
// before they are stored, so that a large object is not grown step by step.
const countedObjectBytes = 64 << 10

// asObject reads raw as an object. It reports false for every other value,
// null included.
func asObject(raw jsonx.RawMessage) (*jsonObject, bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	o := &jsonObject{raw: raw}
	if len(raw) >= countedObjectBytes {
		n := 0
		eachMember(raw, func(int, int, int, int) { n++ })
		o.members = make([]member, 0, n)
	}
	ok := true
	eachMember(raw, func(key, keyEnd, val, valEnd int) {
		m := member{uint32(key + 1), uint32(keyEnd - 1), uint32(val), uint32(valEnd)}
		if bytes.IndexByte(raw[m.key:m.keyEnd], '\\') >= 0 {
			name, decoded := decodeString(raw[key:keyEnd])
			ok = ok && decoded
			m.key = arenaKey | uint32(len(o.arena))
			o.arena = append(o.arena, name...)
			m.keyEnd = arenaKey | uint32(len(o.arena))
		}
		o.members = append(o.members, m)
	})
	if !ok {
		return nil, false
	}
	o.sort()
	return o, true
}

// eachMember calls fn with the positions of the name literal and the value of
// every member of the object raw.
func eachMember(raw jsonx.RawMessage, fn func(key, keyEnd, val, valEnd int)) {
	for i := skipSpace(raw, 1); i < len(raw) && raw[i] == '"'; {
		keyEnd := skipString(raw, i)
		val := skipSpace(raw, skipSpace(raw, keyEnd)+1)
		valEnd := skipValue(raw, val)
		fn(i, keyEnd, val, valEnd)
		if i = skipSpace(raw, valEnd); i < len(raw) && raw[i] == ',' {
			i = skipSpace(raw, i+1)
		}
	}
}

// name returns the decoded name of member i.
func (o *jsonObject) name(i int) []byte { return o.nameOf(o.members[i]) }

func (o *jsonObject) nameOf(m member) []byte {
	if m.key&arenaKey != 0 {
		return o.arena[m.key&^arenaKey : m.keyEnd&^arenaKey]
	}
	return o.raw[m.key:m.keyEnd]
}

// sort orders the members by name and drops all but the last of a name.
func (o *jsonObject) sort() {
	slices.SortFunc(o.members, func(a, b member) int {
		return cmp.Or(bytes.Compare(o.nameOf(a), o.nameOf(b)), cmp.Compare(a.val, b.val))
	})
	kept := o.members[:0]
	for i, m := range o.members {
		if i+1 < len(o.members) && bytes.Equal(o.nameOf(m), o.nameOf(o.members[i+1])) {
			continue
		}
		kept = append(kept, m)
	}
	o.members = kept
}

// find returns the index of the member called name, or where it would be.
func (o *jsonObject) find(name string) (int, bool) {
	return slices.BinarySearchFunc(o.members, name, func(m member, name string) int {
		return cmp.Compare(string(o.nameOf(m)), name)
	})
}

// value returns the current value of member i.
func (o *jsonObject) value(i int) jsonx.RawMessage {
	m := o.members[i]
	if v, ok := o.changed[m.val]; ok {
		return v
	}
	return o.raw[m.val:m.valEnd:m.valEnd]
}

// get returns the current value of the member called name.
func (o *jsonObject) get(name string) (jsonx.RawMessage, bool) {
	i, ok := o.find(name)
	if !ok {
		return nil, false
	}
	return o.value(i), true
}

// replace sets the value of member i.
func (o *jsonObject) replace(i int, value jsonx.RawMessage) {
	if o.changed == nil {
		o.changed = make(map[uint32]jsonx.RawMessage)
	}
	o.changed[o.members[i].val] = value
}

// set replaces the value of the member called name, or adds the member.
func (o *jsonObject) set(name string, value jsonx.RawMessage) {
	i, ok := o.find(name)
	if !ok {
		// An added member has no value in raw. It takes a position beyond any
		// that a parsed value can have, so that changed can tell it apart.
		o.added++
		val := math.MaxUint32 - o.added
		start := uint32(len(o.arena))
		o.arena = append(o.arena, name...)
		o.members = slices.Insert(o.members, i, member{
			key: arenaKey | start, keyEnd: arenaKey | uint32(len(o.arena)),
			val: val, valEnd: val,
		})
	}
	o.replace(i, value)
}

// encode writes the object with its members in name order, names and values as
// the JSON encoder writes a map of raw values.
func (o *jsonObject) encode() (jsonx.RawMessage, error) {
	out := append(make([]byte, 0, o.encodedSize()), '{')
	for i := range o.members {
		if i > 0 {
			out = append(out, ',')
		}
		name := o.name(i)
		if plainName(name) {
			out = append(append(append(out, '"'), name...), '"')
		} else {
			enc, err := jsonx.Marshal(string(name))
			if err != nil {
				return nil, err
			}
			out = append(out, enc...)
		}
		out = append(out, ':')
		out = appendCompact(out, o.value(i))
	}
	return append(out, '}'), nil
}

// encodedSize estimates the length of what encode writes.
func (o *jsonObject) encodedSize() int {
	// The replaced values take the place of the old ones in raw. The sum is 64
	// bit, because it can exceed an int where that has 32.
	size := uint64(len(o.raw))
	for _, m := range o.members {
		if v, ok := o.changed[m.val]; ok {
			size += uint64(max(0, len(v)-int(m.valEnd-m.val)))
		}
	}
	// Each character that is unsafe in HTML grows by five bytes. Counting them
	// first avoids growing a large result step by step.
	for _, c := range []byte("<>&") {
		size += 5 * uint64(bytes.Count(o.raw, []byte{c}))
	}
	if size > math.MaxInt {
		return len(o.raw)
	}
	return int(size)
}

// plainName reports whether the encoder writes name as it is.
func plainName(name []byte) bool {
	for _, c := range name {
		if c < 0x20 || c >= utf8.RuneSelf || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			return false
		}
	}
	return true
}
