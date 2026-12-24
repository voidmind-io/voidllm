package pii

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// NativeFormat identifies a provider-native wire format that is forwarded
// without translation and therefore needs its own request walker and response
// restorer.
type NativeFormat int

const (
	// NativeMessages is the Anthropic Messages format, used by /v1/messages and
	// /v1/messages/count_tokens.
	NativeMessages NativeFormat = iota + 1
	// NativeResponses is the OpenAI Responses format, used by /v1/responses.
	NativeResponses
)

// errNativeBody is the error the native request walkers return for a body they
// cannot process. It never carries body content or PII values.
var errNativeBody = errors.New("pii: request body could not be processed for anonymization")

// ErrNativeUnsupported is returned by AnonymizeNative for a request that uses a
// feature which cannot work while PII anonymization applies (context
// compaction). The caller may report it to the client as such; it carries no
// content.
var ErrNativeUnsupported = errors.New("pii: request uses a feature that is not supported while PII anonymization applies")

// AnonymizeNative replaces PII in a request body of the given native format
// with deterministic pseudonyms, like AnonymizeJSON does for chat completions.
// The returned slice is a new allocation; the input is never modified.
//
// Every text-bearing field is walked with default-deny semantics: a block, item
// or tool type the walker does not know is rejected, never forwarded. Content
// that cannot be inspected (images, documents, audio, files, server-side tools,
// stored item references) is rejected as well. Reasoning content that the
// provider signed or encrypted (Anthropic thinking and redacted_thinking
// blocks, Responses reasoning items) cannot be rewritten without invalidating
// it, so it is forwarded verbatim when it has the expected shape and carries no
// original value that was found elsewhere in the same request, and rejected
// otherwise.
//
// Fail-closed: on any parse, shape or mapping error an error is returned and
// the caller must not forward the original body to a PII-applying hop.
//
// AnonymizeNative runs without a deadline of its own; with a model detector
// configured, use AnonymizeNativeContext.
func (f *Filter) AnonymizeNative(format NativeFormat, body []byte) ([]byte, error) {
	return f.AnonymizeNativeContext(context.Background(), format, body)
}

// AnonymizeNativeContext is AnonymizeNative with a context for the model
// detector. When model detection is configured and unavailable it returns an
// error that wraps ErrDetectorUnavailable.
func (f *Filter) AnonymizeNativeContext(ctx context.Context, format NativeFormat, body []byte) ([]byte, error) {
	shape := ShapeMessages
	if format == NativeResponses {
		shape = ShapeResponses
	} else if format != NativeMessages {
		return nil, errNativeBody
	}
	found, err := Inspect(shape, body)
	if err != nil {
		return nil, errNativeBody
	}
	return f.AnonymizeInspected(ctx, found, body)
}

// originals returns every original value that this filter replaced so far.
func (f *Filter) originals() []string {
	out := make([]string, 0, len(f.rev))
	for _, orig := range f.rev {
		out = append(out, orig)
	}
	return out
}

// checkVerbatim rejects text that is forwarded verbatim but holds PII: any
// original value replaced elsewhere in the request (matched case-insensitively
// with one Aho-Corasick pass) or a hit of a high-precision detector. Pseudonyms
// this proxy issued are blanked out first so they cannot trigger a detector.
func checkVerbatim(texts []string, originals []string, detectors []Detector) error {
	if len(texts) == 0 {
		return nil
	}
	terms := make([]acTerm, 0, len(originals))
	for _, o := range originals {
		if n := foldRunes(strings.TrimSpace(o)); n != "" {
			terms = append(terms, acTerm{norm: n})
		}
	}
	matcher, err := newACMatcher(terms)
	if err != nil {
		return errNativeBody
	}
	for _, text := range texts {
		views, err := textViews(text)
		if err != nil {
			return errNativeBody
		}
		for _, view := range views {
			if len(matcher.match([]rune(foldRunes(view.text)))) > 0 {
				return errNativeBody
			}
		}
		if hit, err := structuredHit(detectors, text, "IP_ADDRESS"); err != nil || hit {
			return errNativeBody
		}
	}
	return nil
}

// allFinder is implemented by detectors that merge overlapping matches into one
// span with one type. FindAll returns the matches before that, so that a
// refusal decided by type cannot be lost to a match it overlaps.
type allFinder interface {
	FindAll(text string) ([]Span, error)
}

// structuredSpans returns the spans that the structured-identifier detectors
// (every detector that is not name based, see IsNameBased) find in text. Spans
// can overlap, see allFinder.
// Canonical pseudonyms are blanked out first, so a pseudonym issued by this
// proxy never triggers one. Escaped text is searched in its decoded views as
// well; the offsets of a span are those of the view it was found in.
func structuredSpans(detectors []Detector, text string) ([]Span, error) {
	views, err := textViews(nativeCanonicalRe.ReplaceAllString(text, " "))
	if err != nil {
		return nil, err
	}
	var spans []Span
	for _, d := range detectors {
		if IsNameBased(d) {
			continue
		}
		find := d.Find
		if all, ok := d.(allFinder); ok {
			find = all.FindAll
		}
		for _, view := range views {
			found, err := find(view.text)
			if err != nil {
				return nil, err
			}
			spans = append(spans, found...)
		}
	}
	return spans, nil
}

// structuredHit reports whether any structured-identifier detector finds PII
// in text, ignoring the types listed in ignore.
func structuredHit(detectors []Detector, text string, ignore ...string) (bool, error) {
	spans, err := structuredSpans(detectors, text)
	if err != nil {
		return false, err
	}
	for _, sp := range spans {
		if !containsString(ignore, sp.Type) {
			return true, nil
		}
	}
	return false, nil
}

// numberCueRe matches key names that announce an identifier. A number under
// such a key is rejected when any structured detector flags it; under other
// keys only a payment card number is.
var numberCueRe = regexp.MustCompile(`(?i)(card|karte|iban|phone|tel|mobile|handy|fax|steuer|tax|ssn|rvnr|vat|passport|ausweis|konto|account)`)

// numberHit reports whether the number literal lit under key must be rejected.
// A number cannot be swapped for a string pseudonym without changing its type,
// and numeric ids, timestamps, sizes and ports are everywhere in developer
// data, so only high-confidence identifiers count: a card number (the detector
// validates the checksum and rejects timestamps) anywhere, and any other
// structured identifier only under a key that names it.
func numberHit(detectors []Detector, key, lit string) (bool, error) {
	spans, err := structuredSpans(detectors, lit)
	if err != nil {
		return false, err
	}
	cued := numberCueRe.MatchString(key)
	for _, sp := range spans {
		if sp.Type == "CREDIT_CARD" || cued {
			return true, nil
		}
	}
	return false, nil
}

// anonymizeNative is the testable core of AnonymizeNative. originals is
// consulted after the whole body was walked, to check the text that is
// forwarded verbatim.
func anonymizeNative(format NativeFormat, body []byte, detectors []Detector, replace func(typ, value string) (string, error), originals func() []string) ([]byte, error) {
	var refused refusedName
	out, err := anonymizeNativeFields(format, body, detectors, replace, originals, &refused)
	if err != nil && refused.set {
		return nil, refused.locate(body)
	}
	return out, err
}

// anonymizeNativeFields is anonymizeNative, which also tells a refusal over a
// field name apart from the others through refused.
func anonymizeNativeFields(format NativeFormat, body []byte, detectors []Detector, replace func(typ, value string) (string, error), originals func() []string, refused *refusedName) ([]byte, error) {
	root, valid := requestDocument(body)
	doc, ok := asObject(root)
	if !valid || !ok {
		return nil, errNativeBody
	}

	fns := newScanFns(detectors, replace, refused)
	w := &nativeWalker{detect: fns.text, fns: fns, detectors: detectors}
	var touched bool
	var err error
	switch format {
	case NativeMessages:
		touched, err = w.messagesRequest(doc)
	case NativeResponses:
		touched, err = w.responsesRequest(doc)
	default:
		err = errNativeBody
	}
	if err != nil {
		if errors.Is(err, ErrNativeUnsupported) {
			return nil, ErrNativeUnsupported
		}
		return nil, errNativeBody
	}
	for _, text := range w.verbatim {
		if hit, err := modelHit(detectors, text); err != nil || hit {
			return nil, errNativeBody
		}
	}
	if err := checkVerbatim(w.verbatim, originals(), detectors); err != nil {
		return nil, err
	}
	if !touched {
		out := make([]byte, len(body))
		copy(out, body)
		return out, nil
	}
	out, err := doc.encode()
	if err != nil {
		return nil, errNativeBody
	}
	return out, nil
}

// anthropicToolTypeRe matches the tool types of Anthropic client-executed
// tools. Server-executed tools (web search, code execution, MCP connector and
// so on) answer with encrypted or provider-signed blocks and are not supported.
var anthropicToolTypeRe = regexp.MustCompile(`^(custom|bash_[0-9]{8}|text_editor_[0-9]{8}|computer_[0-9]{8}|memory_[0-9]{8})$`)

// nativeWalker rewrites native request bodies. Its methods return the
// (possibly rewritten) value, whether anything changed, and errNativeBody on
// any unexpected shape.
type nativeWalker struct {
	detect func(string) (string, bool, error)
	// fns are the scanners behind detect, including the key check.
	fns scanFns
	// detectors are the detectors behind detect, for the structured-only checks
	// of object keys and numbers.
	detectors []Detector
	// verbatim collects text that is forwarded unchanged because the provider
	// signed or encrypted it. It is checked against the originals found in the
	// whole request once the walk is complete.
	verbatim []string
}

// isJSONString reports whether raw is a JSON string literal.
func isJSONString(raw jsonx.RawMessage) bool {
	return len(raw) > 0 && raw[0] == '"'
}

// isJSONNullOrAbsent reports whether raw is empty or the JSON null literal.
func isJSONNullOrAbsent(raw jsonx.RawMessage) bool {
	return len(raw) == 0 || isNull(raw)
}

// text pseudonymizes a JSON string value.
func (w *nativeWalker) text(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	if !isJSONString(raw) {
		return nil, false, errNativeBody
	}
	s, ok := decodeString(raw)
	if !ok {
		return nil, false, errNativeBody
	}
	replaced, did, err := w.detect(s)
	if err != nil {
		return nil, false, errNativeBody
	}
	if !did {
		return raw, false, nil
	}
	out, err := jsonx.Marshal(replaced)
	if err != nil {
		return nil, false, errNativeBody
	}
	return out, true, nil
}

// maxJSONNesting bounds how many levels of JSON-in-a-string are decoded.
const maxJSONNesting = 8

// minNumberDigits is the digit count from which a number literal is checked
// for structured identifiers; shorter numbers cannot be a card, IBAN, tax ID
// or phone number.
const minNumberDigits = 7

// scanJSON pseudonymizes the string values of the valid JSON document src in
// place. Values that are themselves JSON documents are decoded and scanned the
// same way, up to maxJSONNesting levels. Keys and number literals cannot be
// replaced by a pseudonym without changing the document, so a structured
// identifier in a key or in a number is rejected instead; names in keys are
// ignored. Key order and formatting are kept.
func (w *nativeWalker) scanJSON(src string, depth int) (string, bool, error) {
	return mapJSONStrings(src, func(v string, isKey bool) (string, bool, error) {
		if isKey {
			if err := w.key(v); err != nil {
				return "", false, err
			}
			return v, false, nil
		}
		if depth < maxJSONNesting && looksLikeJSON(v) {
			return w.scanJSON(v, depth+1)
		}
		replaced, hit, err := w.detect(v)
		if err != nil {
			return "", false, errNativeBody
		}
		return replaced, hit, nil
	}, func(key, lit string) error {
		if digitCount(lit) < minNumberDigits {
			return nil
		}
		if hit, err := numberHit(w.detectors, key, lit); err != nil || hit {
			return errNativeBody
		}
		return nil
	})
}

// digitCount returns the number of ASCII digits in s.
func digitCount(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			n++
		}
	}
	return n
}

// jsonText pseudonymizes a string value that may hold serialized JSON (tool
// call arguments and results). When the string is valid JSON it is scanned with
// scanJSON, so escaped spellings such as \u0061lice@example.com are seen
// decoded and key order and formatting stay as sent. Anything else is scanned
// as plain text.
func (w *nativeWalker) jsonText(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	if !isJSONString(raw) {
		return nil, false, errNativeBody
	}
	s, ok := decodeString(raw)
	if !ok {
		return nil, false, errNativeBody
	}
	if !looksLikeJSON(s) {
		return w.text(raw)
	}
	out, did, err := w.scanJSON(s, 1)
	if err != nil {
		return nil, false, errNativeBody
	}
	if !did {
		return raw, false, nil
	}
	enc, err := jsonx.Marshal(out)
	if err != nil {
		return nil, false, errNativeBody
	}
	return enc, true, nil
}

// looksLikeJSON reports whether s is a JSON object, array or string document.
// A string document also has to decode: quoted text with a raw line break in it
// is text in quotes and no document.
func looksLikeJSON(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" || (t[0] != '{' && t[0] != '[' && t[0] != '"') || !jsonx.Valid([]byte(t)) {
		return false
	}
	if t[0] != '"' {
		return true
	}
	_, ok := literalValue(t)
	return ok
}

// mapJSONStrings calls fn for every string literal of the valid JSON document
// src, decoded, and splices the result of those that fn reports as changed back
// into src. Everything else, including key order and whitespace, is kept byte
// for byte. isKey tells an object key from a value. num, when not nil, is
// called with every number literal and the most recent object key, and may
// reject the document.
func mapJSONStrings(src string, fn func(v string, isKey bool) (string, bool, error), num func(key, lit string) error) (string, bool, error) {
	// The builder is only written once a string changes: src[done:] is not yet
	// in it.
	var b strings.Builder
	done := 0
	changed := false
	lastKey := ""
	for i := 0; i < len(src); {
		c := src[i]
		if c != '"' {
			if num != nil && (c == '-' || c >= '0' && c <= '9') {
				j := i + 1
				for j < len(src) && (src[j] >= '0' && src[j] <= '9' || src[j] == '.' || src[j] == 'e' || src[j] == 'E' || src[j] == '+' || src[j] == '-') {
					j++
				}
				if err := num(lastKey, src[i:j]); err != nil {
					return "", false, err
				}
				i = j
				continue
			}
			i++
			continue
		}
		j := i + 1
		for j < len(src) && src[j] != '"' {
			if src[j] == '\\' {
				j++
			}
			j++
		}
		if j >= len(src) {
			return "", false, errNativeBody
		}
		literal := src[i : j+1]
		k := j + 1
		for k < len(src) && (src[k] == ' ' || src[k] == '\t' || src[k] == '\n' || src[k] == '\r') {
			k++
		}
		isKey := k < len(src) && src[k] == ':'
		v, ok := literalValue(literal)
		if !ok {
			return "", false, errNativeBody
		}
		if isKey {
			lastKey = v
		}
		nv, did, err := fn(v, isKey)
		if err != nil {
			return "", false, err
		}
		if did {
			enc, err := jsonx.Marshal(nv)
			if err != nil {
				return "", false, errNativeBody
			}
			if !changed {
				b.Grow(len(src))
			}
			b.WriteString(src[done:i])
			b.Write(enc)
			done = j + 1
			changed = true
		}
		i = j + 1
	}
	if !changed {
		return src, false, nil
	}
	b.WriteString(src[done:])
	return b.String(), true, nil
}

// literalValue decodes a string literal. The result never shares memory with
// literal, so a value that is kept does not keep its document alive.
func literalValue(literal string) (string, bool) {
	inner := literal[1 : len(literal)-1]
	plain := utf8.ValidString(inner)
	for i := 0; plain && i < len(inner); i++ {
		plain = inner[i] >= 0x20 && inner[i] != '\\'
	}
	if plain {
		return strings.Clone(inner), true
	}
	var v string
	if err := jsonx.Unmarshal([]byte(literal), &v); err != nil {
		return "", false
	}
	return v, true
}

// leaves pseudonymizes every string of an arbitrary JSON value with scanJSON:
// nested JSON documents are decoded, keys and numbers are checked for
// structured identifiers.
func (w *nativeWalker) leaves(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	if !jsonx.Valid(raw) {
		return nil, false, errNativeBody
	}
	out, did, err := w.scanJSON(string(raw), 1)
	if err != nil {
		return nil, false, errNativeBody
	}
	if !did {
		return raw, false, nil
	}
	return jsonx.RawMessage(out), true, nil
}

// object reads raw as a JSON object, lets fn edit it, and re-encodes it when
// fn reports a change.
func (w *nativeWalker) object(raw jsonx.RawMessage, fn func(m *jsonObject) (bool, error)) (jsonx.RawMessage, bool, error) {
	m, ok := asObject(raw)
	if !ok {
		return nil, false, errNativeBody
	}
	changed, err := fn(m)
	if err != nil {
		return nil, false, err
	}
	if !changed {
		return raw, false, nil
	}
	out, err := m.encode()
	if err != nil {
		return nil, false, errNativeBody
	}
	return out, true, nil
}

// array lets fn rewrite each element of the JSON array raw.
func (w *nativeWalker) array(raw jsonx.RawMessage, fn func(elem jsonx.RawMessage) (jsonx.RawMessage, bool, error)) (jsonx.RawMessage, bool, error) {
	if !isArray(raw) {
		return nil, false, errNativeBody
	}
	return rewriteArray(raw, fn)
}

// field applies fn to the member key of m when it is present and not JSON null.
func field(m *jsonObject, key string, fn func(jsonx.RawMessage) (jsonx.RawMessage, bool, error)) (bool, error) {
	return scanMember(m, key, func(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		if isJSONNullOrAbsent(raw) {
			return raw, false, nil
		}
		return fn(raw)
	})
}

// rest scans every string leaf of the members of m that are not listed in skip.
// They are processed in name order so the first-seen spelling recorded for a
// case-normalized value is deterministic.
func (w *nativeWalker) rest(m *jsonObject, skip ...string) (bool, error) {
	changed := false
	for i := range m.members {
		if containsString(skip, string(m.name(i))) {
			continue
		}
		raw := m.value(i)
		if isJSONNullOrAbsent(raw) {
			continue
		}
		out, did, err := w.leaves(raw)
		if err != nil {
			return false, err
		}
		if did {
			m.replace(i, out)
			changed = true
		}
	}
	return changed, nil
}

// containsString reports whether list contains s.
func containsString(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

// name applies the shared function-name policy to m[key] when present: the name
// is validated and never rewritten.
func (w *nativeWalker) name(m *jsonObject, key string) error {
	raw, ok := m.get(key)
	if !ok || isJSONNullOrAbsent(raw) {
		return nil
	}
	if err := validateFunctionName(raw, w.fns); err != nil {
		return errNativeBody
	}
	return nil
}

// stringField returns the decoded string value of m[key]. ok is false when the
// key is absent; a present value that is not a string is an error.
func stringField(m *jsonObject, key string) (value string, ok bool, err error) {
	return stringValue(m.get(key))
}

// stringValue is stringField for a member that was already looked up.
func stringValue(raw jsonx.RawMessage, present bool) (value string, ok bool, err error) {
	if !present {
		return "", false, nil
	}
	if !isJSONString(raw) {
		return "", false, errNativeBody
	}
	value, decoded := decodeString(raw)
	if !decoded {
		return "", false, errNativeBody
	}
	return value, true, nil
}

// typeOf returns the mandatory string "type" of a block or item.
func typeOf(m *jsonObject) (string, error) {
	typ, ok, err := stringField(m, "type")
	if err != nil || !ok {
		return "", errNativeBody
	}
	return typ, nil
}

// onlyKeys reports whether every key of m is listed in allowed.
func onlyKeys(m *jsonObject, allowed ...string) bool {
	for i := range m.members {
		if !containsString(allowed, string(m.name(i))) {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Anthropic Messages
// ---------------------------------------------------------------------------

// messagesRequest walks an Anthropic Messages or count_tokens request.
func (w *nativeWalker) messagesRequest(doc *jsonObject) (bool, error) {
	changed := false
	for i := range doc.members {
		k := string(doc.name(i))
		var (
			did bool
			err error
		)
		switch k {
		case "model":
			continue
		case "system":
			did, err = field(doc, k, w.messagesSystem)
		case "messages":
			did, err = field(doc, k, w.messagesList)
		case "tools":
			did, err = field(doc, k, w.messagesTools)
		case "tool_choice":
			did, err = field(doc, k, w.messagesToolChoice)
		case "context_management":
			if hasCompaction(doc.value(i), "edits") {
				return false, ErrNativeUnsupported
			}
			did, err = field(doc, k, w.leaves)
		case "mcp_servers":
			// The MCP connector runs server-side tools whose results come back
			// as provider-encrypted blocks.
			if !isEmptyArrayOrNull(doc.value(i)) {
				return false, errNativeBody
			}
		default:
			did, err = w.unknownField(doc, k)
		}
		if err != nil {
			return false, err
		}
		changed = changed || did
	}
	return changed, nil
}

// hasCompaction reports whether a context_management value enables context
// compaction. For Messages the entries sit in the array under editsKey; for
// Responses the value is the array itself (editsKey ""). A value of an unknown
// shape counts as enabling it.
func hasCompaction(raw jsonx.RawMessage, editsKey string) bool {
	if isJSONNullOrAbsent(raw) {
		return false
	}
	list := raw
	if editsKey != "" {
		obj, ok := asObject(raw)
		if !ok {
			return true
		}
		list, _ = obj.get(editsKey)
		if isJSONNullOrAbsent(list) {
			return false
		}
	}
	if !isArray(list) {
		return true
	}
	return eachElement(list, func(_ int, e jsonx.RawMessage) error {
		entry, ok := asObject(e)
		if !ok {
			return errNativeBody
		}
		rawType, _ := entry.get("type")
		typ, ok := decodeString(rawType)
		if !ok || strings.HasPrefix(typ, "compact") {
			return errNativeBody
		}
		return nil
	}) != nil
}

// isEmptyArrayOrNull reports whether raw is JSON null or an empty array.
func isEmptyArrayOrNull(raw jsonx.RawMessage) bool {
	if isJSONNullOrAbsent(raw) {
		return true
	}
	if !isArray(raw) {
		return false
	}
	i := skipSpace(raw, 1)
	return i < len(raw) && raw[i] == ']'
}

// messagesSystem walks the system prompt: a string or an array of text blocks.
func (w *nativeWalker) messagesSystem(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	if isJSONString(raw) {
		return w.text(raw)
	}
	return w.array(raw, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return w.messagesBlock(e, blockContextSystem)
	})
}

// messagesList walks messages[].
func (w *nativeWalker) messagesList(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	return w.array(raw, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return w.object(e, func(m *jsonObject) (bool, error) {
			changed, err := field(m, "content", w.messagesContent)
			if err != nil {
				return false, err
			}
			did, err := w.rest(m, "content", "role")
			return changed || did, err
		})
	})
}

// messagesContent walks a message content: a string or an array of blocks.
func (w *nativeWalker) messagesContent(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	if isJSONString(raw) {
		return w.text(raw)
	}
	return w.array(raw, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return w.messagesBlock(e, blockContextMessage)
	})
}

// blockContext selects which Messages block types are acceptable at a position.
type blockContext int

const (
	// blockContextSystem allows text blocks only.
	blockContextSystem blockContext = iota
	// blockContextMessage allows the blocks of a conversation turn.
	blockContextMessage
	// blockContextToolResult allows the blocks inside a tool_result.
	blockContextToolResult
)

// messagesBlock walks one content block. Image and document blocks, and every
// type that is not listed, are rejected: their content cannot be inspected or
// is bound to provider-side state.
func (w *nativeWalker) messagesBlock(raw jsonx.RawMessage, ctx blockContext) (jsonx.RawMessage, bool, error) {
	return w.object(raw, func(m *jsonObject) (bool, error) {
		typ, err := typeOf(m)
		if err != nil {
			return false, err
		}
		switch {
		case typ == "text":
			textFn := w.text
			if ctx == blockContextToolResult {
				textFn = w.jsonText
			}
			changed, err := field(m, "text", textFn)
			if err != nil {
				return false, err
			}
			did, err := w.rest(m, "type", "text")
			return changed || did, err
		case typ == "tool_use" && ctx == blockContextMessage:
			if err := w.name(m, "name"); err != nil {
				return false, err
			}
			did, err := w.rest(m, "type", "name")
			return did, err
		case typ == "tool_result" && ctx == blockContextMessage:
			changed, err := field(m, "content", func(c jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
				if isJSONString(c) {
					return w.jsonText(c)
				}
				return w.array(c, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
					return w.messagesBlock(e, blockContextToolResult)
				})
			})
			if err != nil {
				return false, err
			}
			did, err := w.rest(m, "type", "content")
			return changed || did, err
		case typ == "search_result" && ctx != blockContextSystem:
			changed, err := field(m, "content", func(c jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
				return w.array(c, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
					return w.messagesBlock(e, blockContextSystem)
				})
			})
			if err != nil {
				return false, err
			}
			did, err := w.rest(m, "type", "content")
			return changed || did, err
		case typ == "thinking" && ctx == blockContextMessage:
			return false, w.signedThinking(m)
		case typ == "redacted_thinking" && ctx == blockContextMessage:
			if !onlyKeys(m, "type", "data") {
				return false, errNativeBody
			}
			if data, ok, err := stringField(m, "data"); err != nil || !ok || data == "" {
				return false, errNativeBody
			}
			return false, nil
		case typ == "compaction":
			return false, ErrNativeUnsupported
		}
		return false, errNativeBody
	})
}

// signedThinking validates a thinking block. Its text is covered by a provider
// signature, so it is forwarded verbatim; a block without a signature or with
// any additional field is rejected.
func (w *nativeWalker) signedThinking(m *jsonObject) error {
	if !onlyKeys(m, "type", "thinking", "signature") {
		return errNativeBody
	}
	thinking, ok, err := stringField(m, "thinking")
	if err != nil || !ok {
		return errNativeBody
	}
	if sig, ok, err := stringField(m, "signature"); err != nil || !ok || sig == "" {
		return errNativeBody
	}
	w.verbatim = append(w.verbatim, thinking)
	return nil
}

// messagesTools walks tools[]: client tools whose names are validated and whose
// descriptions and schemas are scanned.
func (w *nativeWalker) messagesTools(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	return w.array(raw, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return w.object(e, func(m *jsonObject) (bool, error) {
			typ, ok, err := stringField(m, "type")
			if err != nil {
				return false, err
			}
			if !ok {
				typ = "custom"
			}
			if !anthropicToolTypeRe.MatchString(typ) {
				return false, errNativeBody
			}
			if err := w.name(m, "name"); err != nil {
				return false, err
			}
			changed, err := field(m, "description", w.text)
			if err != nil {
				return false, err
			}
			did, err := w.rest(m, "type", "name", "description")
			return changed || did, err
		})
	})
}

// messagesToolChoice walks tool_choice: an object whose name is validated.
func (w *nativeWalker) messagesToolChoice(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	return w.object(raw, func(m *jsonObject) (bool, error) {
		if err := w.name(m, "name"); err != nil {
			return false, err
		}
		return w.rest(m, "name")
	})
}

// ---------------------------------------------------------------------------
// OpenAI Responses
// ---------------------------------------------------------------------------

// responsesRequest walks an OpenAI Responses request.
func (w *nativeWalker) responsesRequest(doc *jsonObject) (bool, error) {
	changed := false
	for i := range doc.members {
		k := string(doc.name(i))
		var (
			did bool
			err error
		)
		switch k {
		case "model":
			continue
		case "input":
			did, err = field(doc, k, w.responsesInput)
		case "instructions":
			did, err = field(doc, k, w.text)
		case "tools":
			did, err = field(doc, k, w.responsesTools)
		case "tool_choice":
			did, err = field(doc, k, w.responsesToolChoice)
		case "context_management":
			if hasCompaction(doc.value(i), "") {
				return false, ErrNativeUnsupported
			}
			did, err = field(doc, k, w.leaves)
		case "prompt":
			// A stored prompt template is resolved server-side: its variables can
			// carry files and images and nothing of it can be inspected.
			if !isJSONNullOrAbsent(doc.value(i)) {
				return false, errNativeBody
			}
		case "previous_response_id", "conversation":
			if !isJSONNullOrAbsent(doc.value(i)) {
				return false, errNativeBody
			}
		default:
			did, err = w.unknownField(doc, k)
		}
		if err != nil {
			return false, err
		}
		changed = changed || did
	}
	return changed, nil
}

// unknownField scans a top-level field without dedicated handling. Its name is
// judged like a nested one, unless it is a documented parameter.
func (w *nativeWalker) unknownField(doc *jsonObject, k string) (bool, error) {
	if !requestParameters[k] {
		if err := w.key(k); err != nil {
			return false, err
		}
	}
	return field(doc, k, w.leaves)
}

// key refuses an object key that holds a structured identifier or a name the
// model finds in it, because a key cannot be rewritten.
func (w *nativeWalker) key(k string) error {
	structured, err := structuredHit(w.detectors, k)
	if err != nil {
		return errNativeBody
	}
	named, err := modelKeyHit(w.detectors, k)
	if err != nil {
		return errNativeBody
	}
	if structured || named {
		w.fns.refused.record(k)
		return errNativeBody
	}
	return nil
}

// responsesInput walks input: a string or an array of items.
func (w *nativeWalker) responsesInput(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	if isJSONString(raw) {
		return w.text(raw)
	}
	return w.array(raw, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return w.object(e, w.responsesItem)
	})
}

// responsesItem walks one input item. Hosted-tool items, item references and
// every unlisted type are rejected.
func (w *nativeWalker) responsesItem(m *jsonObject) (bool, error) {
	typ, ok, err := stringField(m, "type")
	if err != nil {
		return false, err
	}
	if !ok {
		typ = "message"
	}
	switch typ {
	case "message":
		changed, err := field(m, "content", func(c jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			if isJSONString(c) {
				return w.text(c)
			}
			return w.array(c, w.responsesPart(false))
		})
		if err != nil {
			return false, err
		}
		did, err := w.rest(m, "type", "role", "content")
		return changed || did, err
	case "function_call":
		if err := w.name(m, "name"); err != nil {
			return false, err
		}
		changed, err := field(m, "arguments", w.jsonText)
		if err != nil {
			return false, err
		}
		did, err := w.rest(m, "type", "name", "arguments")
		return changed || did, err
	case "function_call_output":
		changed, err := field(m, "output", func(o jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			if isJSONString(o) {
				return w.jsonText(o)
			}
			return w.array(o, w.responsesPart(true))
		})
		if err != nil {
			return false, err
		}
		did, err := w.rest(m, "type", "output")
		return changed || did, err
	case "custom_tool_call":
		if err := w.name(m, "name"); err != nil {
			return false, err
		}
		changed, err := field(m, "input", w.jsonText)
		if err != nil {
			return false, err
		}
		did, err := w.rest(m, "type", "name", "input")
		return changed || did, err
	case "custom_tool_call_output":
		changed, err := field(m, "output", func(o jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			if isJSONString(o) {
				return w.jsonText(o)
			}
			return w.array(o, w.responsesPart(true))
		})
		if err != nil {
			return false, err
		}
		did, err := w.rest(m, "type", "output")
		return changed || did, err
	case "reasoning":
		return false, w.reasoningItem(m)
	case "compaction", "compaction_summary":
		return false, ErrNativeUnsupported
	}
	return false, errNativeBody
}

// responsesPart returns the walker of one content part of a message or a tool
// output. Only text parts are accepted; images, files and audio are rejected.
// When toolOutput is set, text that holds serialized JSON is scanned as JSON.
func (w *nativeWalker) responsesPart(toolOutput bool) func(jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	textFn := w.text
	if toolOutput {
		textFn = w.jsonText
	}
	return func(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return w.object(raw, func(m *jsonObject) (bool, error) {
			typ, err := typeOf(m)
			if err != nil {
				return false, err
			}
			switch typ {
			case "input_text", "output_text":
				changed, err := field(m, "text", textFn)
				if err != nil {
					return false, err
				}
				did, err := w.rest(m, "type", "text")
				return changed || did, err
			case "refusal":
				changed, err := field(m, "refusal", w.text)
				if err != nil {
					return false, err
				}
				did, err := w.rest(m, "type", "refusal")
				return changed || did, err
			}
			return false, errNativeBody
		})
	}
}

// reasoningItem validates a reasoning item. Its encrypted content is opaque and
// its summary is produced by the provider, so the item is forwarded verbatim.
func (w *nativeWalker) reasoningItem(m *jsonObject) error {
	if !onlyKeys(m, "type", "id", "summary", "content", "encrypted_content", "status") {
		return errNativeBody
	}
	for _, key := range []string{"summary", "content"} {
		raw, ok := m.get(key)
		if !ok || isJSONNullOrAbsent(raw) {
			continue
		}
		if !isArray(raw) {
			return errNativeBody
		}
		if err := eachElement(raw, func(_ int, e jsonx.RawMessage) error {
			p, ok := asObject(e)
			if !ok || !onlyKeys(p, "type", "text") {
				return errNativeBody
			}
			txt, ok, err := stringField(p, "text")
			if err != nil || !ok {
				return errNativeBody
			}
			w.verbatim = append(w.verbatim, txt)
			return nil
		}); err != nil {
			return err
		}
	}
	if raw, ok := m.get("encrypted_content"); ok && !isJSONNullOrAbsent(raw) && !isJSONString(raw) {
		return errNativeBody
	}
	return nil
}

// responsesTools walks tools[]: function tools and custom (freeform) tools are
// supported; hosted tools are not.
func (w *nativeWalker) responsesTools(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	return w.array(raw, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return w.object(e, func(m *jsonObject) (bool, error) {
			typ, err := typeOf(m)
			if err != nil || (typ != "function" && typ != "custom") {
				return false, errNativeBody
			}
			if err := w.name(m, "name"); err != nil {
				return false, err
			}
			changed, err := field(m, "description", w.text)
			if err != nil {
				return false, err
			}
			did, err := w.rest(m, "type", "name", "description")
			return changed || did, err
		})
	})
}

// responsesToolChoice walks tool_choice: a string mode or an object that names a
// function or lists allowed tools.
func (w *nativeWalker) responsesToolChoice(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	if isJSONString(raw) {
		return w.text(raw)
	}
	return w.object(raw, func(m *jsonObject) (bool, error) {
		if err := w.name(m, "name"); err != nil {
			return false, err
		}
		changed, err := field(m, "tools", func(t jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			return w.array(t, func(e jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
				return w.object(e, func(tm *jsonObject) (bool, error) {
					if err := w.name(tm, "name"); err != nil {
						return false, err
					}
					return w.rest(tm, "name")
				})
			})
		})
		if err != nil {
			return false, err
		}
		did, err := w.rest(m, "name", "tools")
		return changed || did, err
	})
}
