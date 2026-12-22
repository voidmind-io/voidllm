package pii

import (
	stdjson "encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/bytedance/sonic/ast"
)

// ErrTokenInput is returned when a request holds token ids or embeddings where
// text is expected. Both can be turned back into the text they stand for, and
// the detectors cannot read them, so such a request is never anonymized.
var ErrTokenInput = errors.New("pii: token ids cannot be anonymized")

// Shape is the request format of a body, which decides what counts as media or
// token ids in it.
type Shape uint8

const (
	// ShapeOpenAI is a chat completions, completions, embeddings, rerank,
	// score or other OpenAI shaped request.
	ShapeOpenAI Shape = iota
	// ShapeMessages is an Anthropic Messages request.
	ShapeMessages
	// ShapeResponses is an OpenAI Responses request.
	ShapeResponses
)

// native reports whether s has its own anonymizer.
func (s Shape) native() bool { return s == ShapeMessages || s == ShapeResponses }

// Inspection is what one pass over a request body found.
type Inspection struct {
	// Shape is the format the body was read as.
	Shape Shape
	// Media reports content the detectors cannot read, such as images and
	// documents, or a shape that could hide it.
	Media bool
	// TokenInput reports token ids or prompt embeddings in place of text.
	TokenInput bool
	// DuplicateKeys reports an object, at any depth, that repeats a name.
	// Decoders disagree about which value of such a name counts.
	DuplicateKeys bool
}

// scoreFields are the content fields of rerank and score requests, which
// other OpenAI shaped requests can carry as well.
var scoreFields = []string{
	"query", "queries", "documents", "texts", "text_1", "text_2", "data_1", "data_2", "items",
}

// contentFields are the top-level fields that carry content and could hold it
// as token ids or as media parts.
var contentFields = append([]string{"input", "prompt"}, scoreFields...)

// tokenIDNames are the member names that hold token ids wherever they appear in
// a content field of an OpenAI shaped request.
var tokenIDNames = []string{"token_ids", "prompt_token_ids", "input_ids"}

// tokenFields are the top-level fields in which an array with a number in it is
// token input.
var tokenFields = append(slices.Clone(contentFields), append([]string{"tokens"}, tokenIDNames...)...)

// nestedContentFields are further top-level fields whose objects can hold token
// ids under one of tokenIDNames.
var nestedContentFields = []string{"messages", "kv_transfer_params"}

// promptEmbedsField is the field and content part type vLLM takes prompt
// embeddings under, a serialized tensor in place of text.
const promptEmbedsField = "prompt_embeds"

// nativeMediaTypes lists the content block, part and item types of the native
// formats that carry media: images, documents, audio, files and computer-use
// screenshots.
var nativeMediaTypes = map[string]bool{
	"image":                true,
	"document":             true,
	"container_upload":     true,
	"input_image":          true,
	"input_file":           true,
	"input_audio":          true,
	"image_url":            true,
	"file":                 true,
	"audio":                true,
	"video":                true,
	"computer_call_output": true,
}

// scoreMediaParts are the part types, and the member names that stand for one,
// that carry media in the "content" list of a rerank or score input.
var scoreMediaParts = []string{
	"image_url", "video_url", "audio_url", "input_audio", "file",
	"image_embeds", "audio_embeds", "video_embeds",
}

const (
	// maxDocumentDepth bounds the nesting of a body.
	maxDocumentDepth = 1000
	// maxTokenInputDepth bounds the array nesting followed while looking for
	// token ids. A deeper value counts as holding them.
	maxTokenInputDepth = 8
	// maxAttachmentScanDepth bounds the nesting followed while looking for
	// media in tool results.
	maxAttachmentScanDepth = 8
)

// errInspect is the fixed error of Inspect. Decoder errors can quote the body
// and are never passed on.
var errInspect = errors.New("pii: request body could not be parsed")

// Inspect reads body once and reports what it holds. It keeps only the member
// names of the objects that are open, so its memory does not grow with the
// number of values. It fails on malformed JSON and on nesting beyond
// maxDocumentDepth. It does not look past the first value, so a caller that
// forwards body must have validated it.
func Inspect(shape Shape, body []byte) (Inspection, error) {
	in := inspector{found: Inspection{Shape: shape}}
	// The text is read in place: the decoder keeps nothing of it, and the
	// inspector keeps member names only until it returns. body does not change
	// meanwhile.
	text := unsafe.String(unsafe.SliceData(body), len(body))
	if err := ast.Preorder(text, &in, &ast.VisitorOptions{OnlyNumber: true}); err != nil {
		return Inspection{}, errInspect
	}
	if len(in.stack) != 0 {
		return Inspection{}, errInspect
	}
	return in.found, nil
}

// role says which rules apply to a value. A value can have several.
type role uint32

const (
	roleRoot         role = 1 << iota
	roleList              // the "messages" list
	roleMessage           // one message
	roleParts             // the content parts of a chat message
	rolePart              // one chat content part
	roleBlocks            // a list of native content blocks
	roleBlock             // one native content block
	roleItems             // the Responses input list
	roleItem              // one Responses input item
	roleScore             // a rerank or score input, or a list of them
	roleScoreContent      // the "content" list of such an input
	roleScorePart         // one part of it
	roleHidden            // a value of a content field, searched for token ids
	roleToolCalls         // the "tool_calls" list of a message
	roleToolCall          // one tool call
	roleFunction          // a called function, whose "arguments" are tool data
	roleCustom            // a called custom tool, whose "input" is tool data
)

// The watched member names whose repetition or case variant is ambiguous, by
// role. The index of a name is its bit in frame.seen.
var watched = []struct {
	role  role
	shape func(Shape) bool
	names []string
}{
	{roleRoot, func(s Shape) bool { return !s.native() }, []string{"messages"}},
	{roleRoot, func(s Shape) bool { return s == ShapeMessages }, []string{"messages", "system"}},
	{roleRoot, func(s Shape) bool { return s == ShapeResponses }, []string{"input"}},
	{roleMessage, func(Shape) bool { return true }, []string{"content"}},
	{rolePart, func(Shape) bool { return true }, []string{"type"}},
	{roleBlock, func(Shape) bool { return true }, []string{"type", "content"}},
	{roleItem, func(Shape) bool { return true }, []string{"type", "content", "output"}},
}

// frame is one open object or array.
type frame struct {
	object bool
	roles  role
	// key is the name of the member whose value is being read.
	key string
	// keys are the member names read so far.
	keys []string
	// seen marks the watched names found, typed that a "type" member was read
	// and textType that it is "text".
	seen            uint8
	typed, textType bool
	// elements counts the values of an array, numbers reports one that is or
	// holds a number, arrays the array nesting down to here and depth the
	// nesting of content blocks.
	elements int
	numbers  bool
	arrays   int
	depth    int
}

// value describes a member value or array element as it starts.
type value struct {
	kind valueKind
	text string
}

type valueKind uint8

const (
	kindNull valueKind = iota
	kindBool
	kindNumber
	kindString
	kindArray
	kindObject
)

// inspector is the ast.Visitor behind Inspect.
type inspector struct {
	stack []frame
	found Inspection
}

// foldIn reports whether name equals one of names, ignoring letter case.
func foldIn(name string, names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(name, n) })
}

// start applies the rules that are decided as soon as v begins and returns the
// roles of v and, for content blocks, their depth.
func (in *inspector) start(v value) (roles role, depth int) {
	shape := in.found.Shape
	if len(in.stack) == 0 {
		if v.kind != kindObject {
			in.found.Media = true
		}
		return roleRoot, 0
	}
	p := &in.stack[len(in.stack)-1]
	if !p.object {
		return in.element(p, v), p.depth
	}
	key := p.key
	// list gives v the role r when it is an array. Another value than null
	// cannot be checked.
	list := func(r role) {
		switch v.kind {
		case kindArray:
			roles |= r
		case kindNull:
		default:
			in.found.Media = true
		}
	}
	if p.roles&roleRoot != 0 {
		switch {
		case !shape.native() && key == "messages":
			list(roleList)
		case shape == ShapeMessages && key == "messages":
			list(roleList)
		case shape == ShapeMessages && key == "system" && v.kind == kindArray:
			roles |= roleBlocks
		case shape == ShapeResponses && key == "input" && v.kind == kindArray:
			roles |= roleItems
		}
		if !shape.native() && foldIn(key, contentFields) {
			roles |= roleScore
		}
		if !shape.native() && (foldIn(key, tokenFields) || foldIn(key, nestedContentFields)) {
			roles |= roleHidden
		}
		return roles, 0
	}
	if p.roles&roleMessage != 0 && key == "content" && v.kind == kindArray {
		if shape.native() {
			roles |= roleBlocks
		} else {
			roles |= roleParts
		}
	}
	switch {
	case p.roles&roleMessage != 0 && key == "tool_calls" && v.kind == kindArray:
		roles |= roleToolCalls
	case p.roles&roleMessage != 0 && key == "function_call" && v.kind == kindObject,
		p.roles&roleToolCall != 0 && key == "function" && v.kind == kindObject:
		roles |= roleFunction
	case p.roles&roleToolCall != 0 && key == "custom" && v.kind == kindObject:
		roles |= roleCustom
	}
	if p.roles&rolePart != 0 && key == "type" {
		p.typed, p.textType = true, v.kind == kindString && v.text == "text"
	}
	if p.roles&(roleBlock|roleItem) != 0 && key == "type" {
		p.typed = true
		if v.kind != kindNull && (v.kind != kindString || nativeMediaTypes[v.text]) {
			in.found.Media = true
		}
	}
	if v.kind == kindArray {
		if p.roles&roleBlock != 0 && key == "content" {
			roles, depth = roles|roleBlocks, p.depth+1
		}
		if p.roles&roleItem != 0 && (key == "content" || key == "output") {
			roles |= roleBlocks
		}
		if p.roles&roleScore != 0 && strings.EqualFold(key, "content") {
			roles |= roleScoreContent
		}
	}
	if p.roles&roleScorePart != 0 &&
		(slices.Contains(scoreMediaParts, strings.ToLower(key)) ||
			strings.EqualFold(key, "type") && v.kind == kindString && slices.Contains(scoreMediaParts, strings.ToLower(v.text))) {
		in.found.Media = true
	}
	if p.roles&roleHidden != 0 {
		if strings.EqualFold(key, "type") && v.kind == kindString && v.text == promptEmbedsField {
			in.found.TokenInput = true
		}
		// The member names inside a call's arguments are chosen by the tool's
		// author and say nothing about token ids. Tool declarations are
		// top-level fields, which are not searched at all.
		toolData := p.roles&roleFunction != 0 && key == "arguments" || p.roles&roleCustom != 0 && key == "input"
		if !toolData {
			roles |= roleHidden
		}
	}
	return roles, depth
}

// element returns the roles of the array element v of p. Lists of messages,
// parts, blocks and items hold objects only.
func (in *inspector) element(p *frame, v value) role {
	var roles role
	for _, l := range []struct{ list, element role }{
		{roleList, roleMessage}, {roleParts, rolePart}, {roleBlocks, roleBlock}, {roleItems, roleItem},
	} {
		if p.roles&l.list == 0 {
			continue
		}
		if v.kind == kindObject {
			roles |= l.element
		} else {
			in.found.Media = true
		}
	}
	roles |= p.roles & (roleScore | roleHidden)
	if p.roles&roleToolCalls != 0 && v.kind == kindObject {
		roles |= roleToolCall
	}
	if p.roles&roleScoreContent != 0 && v.kind == kindObject {
		roles |= roleScorePart
	}
	return roles
}

// done applies the rules that need the whole value of a member or element.
// numbers reports an array that holds a number, empty null, "" or [].
func (in *inspector) done(numbers, empty, isNumber bool) {
	if len(in.stack) == 0 {
		return
	}
	p := &in.stack[len(in.stack)-1]
	if !p.object {
		p.elements++
		p.numbers = p.numbers || numbers || isNumber
		return
	}
	if p.roles&roleRoot != 0 {
		if numbers && foldIn(p.key, tokenFields) || !empty && strings.EqualFold(p.key, promptEmbedsField) {
			in.found.TokenInput = true
		}
		return
	}
	if p.roles&roleHidden != 0 &&
		(numbers && foldIn(p.key, tokenIDNames) || !empty && strings.EqualFold(p.key, promptEmbedsField)) {
		in.found.TokenInput = true
	}
}

// scalar handles a value that is not a container.
func (in *inspector) scalar(v value) error {
	in.start(v)
	in.done(false, v.kind == kindNull || v.kind == kindString && v.text == "", v.kind == kindNumber)
	return nil
}

func (in *inspector) open(v value) error {
	if len(in.stack) >= maxDocumentDepth {
		return errInspect
	}
	roles, depth := in.start(v)
	f := frame{object: v.kind == kindObject, roles: roles, depth: depth}
	// The name list of the frame last closed at this depth is free again.
	if n := len(in.stack); n < cap(in.stack) {
		f.keys = in.stack[:n+1][n].keys[:0]
	}
	if roles&roleBlocks != 0 && depth >= maxAttachmentScanDepth {
		in.found.Media = true
	}
	if !f.object {
		if n := len(in.stack); n > 0 && !in.stack[n-1].object {
			f.arrays = in.stack[n-1].arrays + 1
		}
		f.numbers = f.arrays >= maxTokenInputDepth
	}
	in.stack = append(in.stack, f)
	return nil
}

func (in *inspector) close() error {
	f := in.stack[len(in.stack)-1]
	in.stack = in.stack[:len(in.stack)-1]
	if f.object {
		in.found.DuplicateKeys = in.found.DuplicateKeys || repeats(f.keys)
		if f.roles&rolePart != 0 && !f.textType || f.roles&roleBlock != 0 && !f.typed {
			in.found.Media = true
		}
		in.done(false, false, false)
		return nil
	}
	in.done(f.numbers, f.elements == 0, false)
	return nil
}

// OnNull implements ast.Visitor.
func (in *inspector) OnNull() error { return in.scalar(value{kind: kindNull}) }

// OnBool implements ast.Visitor.
func (in *inspector) OnBool(bool) error { return in.scalar(value{kind: kindBool}) }

// OnString implements ast.Visitor.
func (in *inspector) OnString(v string) error { return in.scalar(value{kind: kindString, text: v}) }

// OnInt64 implements ast.Visitor.
func (in *inspector) OnInt64(int64, stdjson.Number) error {
	return in.scalar(value{kind: kindNumber})
}

// OnFloat64 implements ast.Visitor.
func (in *inspector) OnFloat64(float64, stdjson.Number) error {
	return in.scalar(value{kind: kindNumber})
}

// OnObjectBegin implements ast.Visitor.
func (in *inspector) OnObjectBegin(int) error { return in.open(value{kind: kindObject}) }

// OnObjectKey implements ast.Visitor.
func (in *inspector) OnObjectKey(key string) error {
	// Decoders replace each invalid byte, which can make two names equal.
	if !utf8.ValidString(key) {
		key = string([]rune(key))
	}
	f := &in.stack[len(in.stack)-1]
	f.key = key
	// Doubling a large list holds less memory at once, and leaves less behind,
	// than the smaller steps of append.
	if len(f.keys) == cap(f.keys) && len(f.keys) >= manyKeys {
		f.keys = append(make([]string, 0, 2*len(f.keys)), f.keys...)
	}
	f.keys = append(f.keys, key)
	for _, w := range watched {
		if f.roles&w.role == 0 || !w.shape(in.found.Shape) {
			continue
		}
		for i, name := range w.names {
			if !strings.EqualFold(key, name) {
				continue
			}
			if key != name || f.seen&(1<<i) != 0 {
				in.found.Media = true
			}
			f.seen |= 1 << i
		}
	}
	return nil
}

// OnObjectEnd implements ast.Visitor.
func (in *inspector) OnObjectEnd() error { return in.close() }

// OnArrayBegin implements ast.Visitor.
func (in *inspector) OnArrayBegin(int) error { return in.open(value{kind: kindArray}) }

// OnArrayEnd implements ast.Visitor.
func (in *inspector) OnArrayEnd() error { return in.close() }

// manyKeys is the object size from which its name list is doubled.
const manyKeys = 4096

// maxLinearKeys is the largest object whose names are compared pairwise.
const maxLinearKeys = 12

// repeats reports whether keys holds a name twice. It may reorder keys.
func repeats(keys []string) bool {
	if len(keys) <= maxLinearKeys {
		for i := 1; i < len(keys); i++ {
			if slices.Contains(keys[:i], keys[i]) {
				return true
			}
		}
		return false
	}
	// Sorting in place needs no second structure of the object's size.
	slices.Sort(keys)
	for i := 1; i < len(keys); i++ {
		if keys[i] == keys[i-1] {
			return true
		}
	}
	return false
}
