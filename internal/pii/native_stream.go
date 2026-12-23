package pii

import (
	"bytes"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// maxNativeLanes bounds the number of text and argument lanes a native stream
// may open, so a hostile upstream cannot grow the lane table without limit.
const maxNativeLanes = 4096

// maxNativeIndex bounds the block, output and content indexes a native stream
// may use.
const maxNativeIndex = 1 << 20

// nativeEventTypeRe is the shape of an SSE event type the restorer re-emits.
var nativeEventTypeRe = regexp.MustCompile(`^[a-z0-9_.]{1,64}$`)

// nativeLane carries the hold-back state of one restorable text or argument
// stream (one content block or one output part). Bytes that could be the start
// of a pseudonym are held in carry until the next fragment decides.
type nativeLane struct {
	carry []byte
	// tail is the last pseudonymLen-1 emitted bytes, for residualScan.
	tail []byte
	// pend holds the unfinished JSON escape at the end of the last argument
	// fragment, for normalizeEscapes.
	pend []byte
	// args marks a lane whose text is JSON, restored with escaping.
	args bool
	// auto marks a lane whose text is JSON only if it starts like a JSON
	// object or array (custom tool input, which may also be free text). It is
	// resolved by the first fragment with visible content.
	auto bool
	// eventType is the SSE event type of the delta events of this lane.
	eventType string
	// build renders a delta event carrying text; seq is the sequence number of
	// the event that triggered the flush (Responses only).
	build func(text string, seq jsonx.RawMessage) ([]byte, error)
}

// NativeStreamRestorer restores pseudonyms in the SSE stream of a native
// endpoint (Anthropic Messages or OpenAI Responses). Like StreamRestorer it
// never emits a partial pseudonym and aborts fail-closed on anything it cannot
// restore safely, but it keeps the event structure of the wire format: events
// are re-emitted under their own type, text and argument deltas are rebuilt
// from a field whitelist, and fields that are not restorable are dropped.
//
// Provider-signed or encrypted reasoning content (Anthropic thinking and
// signature deltas, Responses reasoning events) is forwarded verbatim and not
// restored, because a client sends it back and the provider verifies it.
//
// A NativeStreamRestorer must not be shared between requests or goroutines.
type NativeStreamRestorer struct {
	filter *Filter
	format NativeFormat

	lanes      map[string]*nativeLane
	totalCarry int

	// data holds the data payload of the SSE event being read; haveData tells
	// whether one was seen.
	data     []byte
	haveData bool

	terminal bool
	aborted  bool
}

// NewNativeStreamRestorer creates a restorer for one request. filter must be the
// per-request Filter that pseudonymized the upstream request.
func NewNativeStreamRestorer(filter *Filter, format NativeFormat) *NativeStreamRestorer {
	return &NativeStreamRestorer{
		filter: filter,
		format: format,
		lanes:  make(map[string]*nativeLane),
	}
}

// Push consumes one raw upstream SSE line (without the trailing newline) and
// returns the lines to write to the client. A nil element is a blank event
// separator. Output is produced when the blank line that ends an event is
// pushed. terminal is true once the terminal event of the stream was emitted;
// the caller must not push again.
//
// On error the restorer is aborted: the caller must stop emitting and end the
// stream with an error event.
func (s *NativeStreamRestorer) Push(line []byte) (out [][]byte, terminal bool, err error) {
	if s.aborted {
		return nil, false, errStreamAborted
	}
	if s.terminal {
		return nil, false, errStreamTerminated
	}
	if len(line) == 0 {
		if !s.haveData {
			return nil, false, nil
		}
		payload := s.data
		s.data, s.haveData = nil, false
		out, terminal, err = s.handleEvent(payload)
		if err != nil {
			s.aborted = true
			return nil, false, err
		}
		s.terminal = terminal
		return out, terminal, nil
	}
	rest, ok := bytes.CutPrefix(line, dataLinePrefix)
	if !ok {
		// Comments, event:, id: and retry: lines are dropped: the event name is
		// re-derived from the payload type and the others may echo content.
		return nil, false, nil
	}
	if s.haveData {
		s.aborted = true
		return nil, false, errStreamAborted
	}
	rest = bytes.TrimPrefix(rest, []byte(" "))
	s.data = append([]byte(nil), rest...)
	s.haveData = true
	return nil, false, nil
}

// handleEvent processes one complete event payload.
func (s *NativeStreamRestorer) handleEvent(payload []byte) ([][]byte, bool, error) {
	if bytes.Equal(payload, donePayload) {
		return [][]byte{[]byte("data: [DONE]"), nil}, false, nil
	}
	if dup, err := hasDuplicateKeys(payload); err != nil || dup {
		return nil, false, errStreamAborted
	}
	var ev map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(payload, &ev); err != nil || ev == nil {
		return nil, false, errStreamAborted
	}
	typ, ok, err := mapStringField(ev, "type")
	if err != nil || !ok || !nativeEventTypeRe.MatchString(typ) {
		return nil, false, errStreamAborted
	}
	switch s.format {
	case NativeMessages:
		return s.handleMessagesEvent(typ, payload, ev)
	case NativeResponses:
		return s.handleResponsesEvent(typ, payload, ev)
	}
	return nil, false, errStreamAborted
}

// eventLines renders one SSE event.
func eventLines(typ string, payload []byte) [][]byte {
	data := make([]byte, 0, len("data: ")+len(payload))
	data = append(data, "data: "...)
	data = append(data, payload...)
	return [][]byte{[]byte("event: " + typ), data, nil}
}

// restored re-emits an event whose strings are complete values: every string
// leaf is restored, opaque provider state is left alone.
func (s *NativeStreamRestorer) restored(typ string, payload []byte) ([][]byte, error) {
	out, _, err := s.filter.restoreTree(payload)
	if err != nil {
		return nil, errStreamAborted
	}
	return eventLines(typ, out), nil
}

// lane returns the lane for key, creating it from the builder arguments on first
// use.
func (s *NativeStreamRestorer) lane(key, eventType string, args, auto bool, build func(text string, seq jsonx.RawMessage) ([]byte, error)) (*nativeLane, error) {
	if l, ok := s.lanes[key]; ok {
		return l, nil
	}
	if len(s.lanes) >= maxNativeLanes {
		return nil, errStreamAborted
	}
	l := &nativeLane{args: args, auto: auto, eventType: eventType, build: build}
	s.lanes[key] = l
	return l, nil
}

// restoreLane restores a safe prefix of a lane.
func (s *NativeStreamRestorer) restoreLane(l *nativeLane, text string) string {
	if l.args {
		return s.filter.restoreArgs(text)
	}
	return s.filter.restoreText(text)
}

// canonicalHoldBack returns the length of the longest suffix of carry that is a
// proper prefix of the canonical pseudonym shape PII_<2 alphanumerics>_<24 hex>.
// It is not limited to the pseudonyms issued for this request: a pseudonym of an
// earlier turn that the model echoes is held back as well, so no piece of it
// reaches the client before the stream is judged. The result is bounded by the
// pseudonym length.
func canonicalHoldBack(carry []byte) int {
	n := len(carry)
	for l := min(n, pseudonymLen-1); l >= 1; l-- {
		if carry[n-l] == 'P' && isCanonicalPrefix(carry[n-l:]) {
			return l
		}
	}
	return 0
}

// isCanonicalPrefix reports whether b is a proper prefix of the canonical
// pseudonym shape.
func isCanonicalPrefix(b []byte) bool {
	if len(b) >= pseudonymLen {
		return false
	}
	for i, c := range b {
		var ok bool
		switch {
		case i < len(pseudonymMarker):
			ok = c == pseudonymMarker[i]
		case i < 6:
			ok = c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
		case i == 6:
			ok = c == '_'
		default:
			ok = c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
		}
		if !ok {
			return false
		}
	}
	return true
}

// normalizeEscapes rewrites the JSON \u00XX escapes of a letter, digit or
// underscore in an argument fragment to the plain character, which is the same
// JSON string. Without it such a spelling would hide a pseudonym from the
// hold-back and the restoration. An escape that is not complete at the end of
// the fragment stays in pend and is released with the next fragment, so nothing
// partial leaves the lane. Other escapes, including \\ pairs, are kept.
func normalizeEscapes(pend *[]byte, frag string) string {
	in := append(*pend, frag...)
	out := make([]byte, 0, len(in))
	i := 0
	for i < len(in) {
		if in[i] != '\\' {
			out = append(out, in[i])
			i++
			continue
		}
		if i+1 >= len(in) {
			break
		}
		if in[i+1] != 'u' {
			out = append(out, in[i], in[i+1])
			i += 2
			continue
		}
		if i+6 > len(in) {
			break
		}
		if v, err := strconv.ParseUint(string(in[i+2:i+6]), 16, 16); err == nil && v <= 0x7f && isPseudonymChar(v) {
			out = append(out, byte(v))
		} else {
			out = append(out, in[i:i+6]...)
		}
		i += 6
	}
	*pend = append([]byte(nil), in[i:]...)
	return string(out)
}

// isPseudonymChar reports whether code point v is a letter, digit or underscore
// of the ASCII range, the characters a pseudonym is made of.
func isPseudonymChar(v uint64) bool {
	return v == '_' || v >= '0' && v <= '9' || v >= 'A' && v <= 'Z' || v >= 'a' && v <= 'z'
}

// push appends frag to the lane and returns the text that is safe to emit. Bytes
// that could start a known pseudonym stay in the carry.
func (s *NativeStreamRestorer) push(l *nativeLane, frag string) (string, error) {
	if l.auto {
		if t := strings.TrimLeft(frag, " \t\r\n"); t != "" {
			l.args = t[0] == '{' || t[0] == '['
			l.auto = false
		}
	}
	if l.args {
		frag = normalizeEscapes(&l.pend, frag)
	}
	before := len(l.carry)
	l.carry = append(l.carry, frag...)
	s.totalCarry += len(l.carry) - before
	if s.totalCarry > maxPIIStreamBytes {
		return "", errStreamAborted
	}
	n := len(l.carry) - canonicalHoldBack(l.carry)
	if n <= 0 {
		return "", nil
	}
	restored := s.restoreLane(l, string(l.carry[:n]))
	if err := residualScan(&l.tail, restored, false); err != nil {
		return "", err
	}
	l.carry = append([]byte(nil), l.carry[n:]...)
	s.totalCarry -= n
	return restored, nil
}

// flush releases the carry of a lane that ended. A carry that is the start of a
// pseudonym ("PII_" and more) is a truncated pseudonym and aborts the stream;
// anything else (a trailing "P", for example) is ordinary text.
func (s *NativeStreamRestorer) flush(l *nativeLane) (string, error) {
	if len(l.pend) > 0 {
		s.totalCarry += len(l.pend)
		l.carry = append(l.carry, l.pend...)
		l.pend = nil
	}
	if len(l.carry) == 0 {
		return "", nil
	}
	if bytes.HasPrefix(l.carry, []byte(pseudonymMarker)) {
		return "", errCarryNotEmpty
	}
	text := string(l.carry)
	s.totalCarry -= len(l.carry)
	l.carry = nil
	if err := residualScan(&l.tail, text, false); err != nil {
		return "", err
	}
	return text, nil
}

// flushLanes flushes the lanes whose key satisfies match, in key order, and
// returns the synthesized delta events. Flushed lanes are removed. seq is the
// sequence number of the event that closes them.
func (s *NativeStreamRestorer) flushLanes(match func(key string) bool, seq jsonx.RawMessage) ([][]byte, error) {
	keys := make([]string, 0, len(s.lanes))
	for k := range s.lanes {
		if match(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out [][]byte
	for _, k := range keys {
		l := s.lanes[k]
		text, err := s.flush(l)
		if err != nil {
			return nil, err
		}
		delete(s.lanes, k)
		if text == "" {
			continue
		}
		ev, err := l.build(text, seq)
		if err != nil {
			return nil, errStreamAborted
		}
		out = append(out, eventLines(l.eventType, ev)...)
	}
	return out, nil
}

// intField reads a bounded non-negative integer field.
func intField(m map[string]jsonx.RawMessage, key string) (int, bool) {
	raw, ok := m[key]
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(string(bytes.TrimSpace(raw)))
	if err != nil || n < 0 || n > maxNativeIndex {
		return 0, false
	}
	return n, true
}

// ---------------------------------------------------------------------------
// Anthropic Messages events
// ---------------------------------------------------------------------------

// messagesDeltaEvent is the content_block_delta event the restorer synthesizes.
type messagesDeltaEvent struct {
	Type  string            `json:"type"`
	Index int               `json:"index"`
	Delta map[string]string `json:"delta"`
}

// messagesDeltaBuilder returns the event builder of a Messages lane.
func messagesDeltaBuilder(index int, deltaType, field string) func(string, jsonx.RawMessage) ([]byte, error) {
	return func(text string, _ jsonx.RawMessage) ([]byte, error) {
		payload, err := jsonx.Marshal(messagesDeltaEvent{
			Type:  "content_block_delta",
			Index: index,
			Delta: map[string]string{"type": deltaType, field: text},
		})
		if err != nil {
			return nil, err
		}
		return payload, nil
	}
}

// messagesLaneKey is the lane key of content block index.
func messagesLaneKey(index int) string { return "m:" + strconv.Itoa(index) }

// handleMessagesEvent processes one Anthropic Messages event.
func (s *NativeStreamRestorer) handleMessagesEvent(typ string, payload []byte, ev map[string]jsonx.RawMessage) ([][]byte, bool, error) {
	switch typ {
	case "ping":
		return eventLines(typ, payload), false, nil
	case "message_start", "message_delta":
		out, err := s.restored(typ, payload)
		return out, false, err
	case "content_block_start":
		if err := s.checkBlockStart(ev); err != nil {
			return nil, false, err
		}
		out, err := s.restored(typ, payload)
		return out, false, err
	case "content_block_delta":
		out, err := s.messagesDelta(typ, payload, ev)
		return out, false, err
	case "content_block_stop":
		index, ok := intField(ev, "index")
		if !ok {
			return nil, false, errStreamAborted
		}
		flushed, err := s.flushLanes(func(k string) bool { return k == messagesLaneKey(index) }, nil)
		if err != nil {
			return nil, false, err
		}
		stop, err := s.restored(typ, payload)
		return append(flushed, stop...), false, err
	case "message_stop":
		flushed, err := s.flushLanes(func(string) bool { return true }, nil)
		if err != nil {
			return nil, false, err
		}
		return append(flushed, eventLines(typ, payload)...), true, nil
	case "error":
		out, err := s.restored(typ, payload)
		return out, true, err
	}
	return nil, false, errStreamAborted
}

// checkBlockStart rejects a content_block_start whose initial text ends in what
// could be the start of a pseudonym, which the lane logic would have to hold
// back across events. Providers send an empty text here.
func (s *NativeStreamRestorer) checkBlockStart(ev map[string]jsonx.RawMessage) error {
	var block map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(ev["content_block"], &block); err != nil || block == nil {
		return errStreamAborted
	}
	text, _, err := mapStringField(block, "text")
	if err != nil {
		return errStreamAborted
	}
	if canonicalHoldBack([]byte(text)) > 0 {
		return errStreamAborted
	}
	return nil
}

// messagesDelta processes a content_block_delta event.
func (s *NativeStreamRestorer) messagesDelta(typ string, payload []byte, ev map[string]jsonx.RawMessage) ([][]byte, error) {
	index, ok := intField(ev, "index")
	if !ok {
		return nil, errStreamAborted
	}
	var delta map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(ev["delta"], &delta); err != nil || delta == nil {
		return nil, errStreamAborted
	}
	dtype, ok, err := mapStringField(delta, "type")
	if err != nil || !ok {
		return nil, errStreamAborted
	}
	switch dtype {
	case "thinking_delta", "signature_delta":
		return eventLines(typ, payload), nil
	case "citations_delta":
		return s.restored(typ, payload)
	case "text_delta":
		return s.messagesLaneDelta(index, delta, "text", dtype, false)
	case "input_json_delta":
		return s.messagesLaneDelta(index, delta, "partial_json", dtype, true)
	}
	return nil, errStreamAborted
}

// messagesLaneDelta pushes a text or partial JSON fragment through its lane and
// emits the restorable part as a rebuilt delta event.
func (s *NativeStreamRestorer) messagesLaneDelta(index int, delta map[string]jsonx.RawMessage, field, dtype string, args bool) ([][]byte, error) {
	frag, ok, err := mapStringField(delta, field)
	if err != nil || !ok {
		return nil, errStreamAborted
	}
	l, err := s.lane(messagesLaneKey(index), "content_block_delta", args, false, messagesDeltaBuilder(index, dtype, field))
	if err != nil {
		return nil, err
	}
	text, err := s.push(l, frag)
	if err != nil {
		return nil, err
	}
	if text == "" {
		return nil, nil
	}
	payload, err := l.build(text, nil)
	if err != nil {
		return nil, errStreamAborted
	}
	return eventLines("content_block_delta", payload), nil
}

// ---------------------------------------------------------------------------
// OpenAI Responses events
// ---------------------------------------------------------------------------

// responsesIdentityKeys are the fields copied from an upstream delta event into
// the rebuilt event. Everything else, such as logprobs and obfuscation padding,
// is dropped.
var responsesIdentityKeys = []string{"item_id", "output_index", "content_index"}

// responsesDeltaBuilder returns the event builder of a Responses lane. ident
// holds the identity fields of the lane.
func responsesDeltaBuilder(typ string, ident map[string]jsonx.RawMessage) func(string, jsonx.RawMessage) ([]byte, error) {
	return func(text string, seq jsonx.RawMessage) ([]byte, error) {
		ev := make(map[string]jsonx.RawMessage, len(ident)+3)
		for k, v := range ident {
			ev[k] = v
		}
		quoted, err := jsonx.Marshal(text)
		if err != nil {
			return nil, err
		}
		// The SDK schema carries logprobs on text deltas. The upstream tokens are
		// never forwarded (they can hold pseudonym fragments), so it is empty.
		if typ == "response.output_text.delta" {
			ev["logprobs"] = jsonx.RawMessage("[]")
		}
		ev["type"], err = jsonx.Marshal(typ)
		if err != nil {
			return nil, err
		}
		ev["delta"] = quoted
		if len(seq) > 0 {
			ev["sequence_number"] = seq
		}
		return jsonx.Marshal(ev)
	}
}

// responsesLaneKey is the lane key for a Responses output part. kind is "o"
// (output text), "r" (refusal) or "a" (function call arguments, content < 0).
func responsesLaneKey(kind string, output, content int) string {
	if content < 0 {
		return kind + ":" + strconv.Itoa(output)
	}
	return kind + ":" + strconv.Itoa(output) + ":" + strconv.Itoa(content)
}

// responsesLaneSpec maps a delta event type to its lane kind, whether the lane
// holds JSON text, and whether it is addressed by content index.
var responsesLaneSpec = map[string]struct {
	kind    string
	args    bool
	content bool
}{
	"response.output_text.delta":             {"o", false, true},
	"response.refusal.delta":                 {"r", false, true},
	"response.function_call_arguments.delta": {"a", true, false},
	"response.custom_tool_call_input.delta":  {"c", false, false},
}

// responsesDoneLane maps a closing event type to the lane kind it ends and
// whether the lane is addressed by content index.
var responsesDoneLane = map[string]struct {
	kind    string
	content bool
}{
	"response.output_text.done":             {"o", true},
	"response.refusal.done":                 {"r", true},
	"response.function_call_arguments.done": {"a", false},
	"response.custom_tool_call_input.done":  {"c", false},
}

// handleResponsesEvent processes one OpenAI Responses event.
func (s *NativeStreamRestorer) handleResponsesEvent(typ string, payload []byte, ev map[string]jsonx.RawMessage) ([][]byte, bool, error) {
	if spec, ok := responsesLaneSpec[typ]; ok {
		out, err := s.responsesLaneDelta(typ, spec.kind, spec.args, spec.content, ev)
		return out, false, err
	}
	switch {
	case strings.HasPrefix(typ, "response.reasoning"):
		return eventLines(typ, payload), false, nil
	case typ == "response.completed" || typ == "response.incomplete" || typ == "response.failed":
		flushed, err := s.flushLanes(func(string) bool { return true }, ev["sequence_number"])
		if err != nil {
			return nil, false, err
		}
		out, err := s.restored(typ, payload)
		return append(flushed, out...), true, err
	case typ == "error":
		out, err := s.restored(typ, payload)
		return out, true, err
	case typ == "response.output_item.done":
		oi, ok := intField(ev, "output_index")
		if !ok {
			return nil, false, errStreamAborted
		}
		return s.closeThenRestore(typ, payload, ev, func(k string) bool { return laneOutputIndex(k) == oi })
	case typ == "response.content_part.done":
		oi, okO := intField(ev, "output_index")
		ci, okC := intField(ev, "content_index")
		if !okO || !okC {
			return nil, false, errStreamAborted
		}
		return s.closeThenRestore(typ, payload, ev, func(k string) bool {
			return k == responsesLaneKey("o", oi, ci) || k == responsesLaneKey("r", oi, ci)
		})
	case strings.HasSuffix(typ, ".delta"):
		// A delta of a kind this restorer does not track could split a
		// pseudonym across events.
		return nil, false, errStreamAborted
	}
	if spec, ok := responsesDoneLane[typ]; ok {
		oi, okO := intField(ev, "output_index")
		if !okO {
			return nil, false, errStreamAborted
		}
		ci := -1
		if spec.content {
			c, okC := intField(ev, "content_index")
			if !okC {
				return nil, false, errStreamAborted
			}
			ci = c
		}
		key := responsesLaneKey(spec.kind, oi, ci)
		return s.closeThenRestore(typ, payload, ev, func(k string) bool { return k == key })
	}
	out, err := s.restored(typ, payload)
	return out, false, err
}

// laneOutputIndex returns the output index encoded in a Responses lane key, or
// -1 when the key is not one.
func laneOutputIndex(key string) int {
	parts := strings.Split(key, ":")
	if len(parts) < 2 {
		return -1
	}
	n, err := strconv.Atoi(parts[1])
	if err != nil {
		return -1
	}
	return n
}

// closeThenRestore flushes the matching lanes, then re-emits the closing event
// with its complete strings restored.
func (s *NativeStreamRestorer) closeThenRestore(typ string, payload []byte, ev map[string]jsonx.RawMessage, match func(string) bool) ([][]byte, bool, error) {
	flushed, err := s.flushLanes(match, ev["sequence_number"])
	if err != nil {
		return nil, false, err
	}
	if typ == "response.output_text.done" {
		// The schema carries logprobs here as well; restoreTree empties any
		// upstream value, and an absent one is added empty.
		if _, ok := ev["logprobs"]; !ok {
			ev["logprobs"] = jsonx.RawMessage("[]")
			rebuilt, merr := jsonx.Marshal(ev)
			if merr != nil {
				return nil, false, errStreamAborted
			}
			payload = rebuilt
		}
	}
	out, err := s.restored(typ, payload)
	return append(flushed, out...), false, err
}

// responsesLaneDelta pushes the delta of a Responses text or argument event
// through its lane and emits the restorable part as a rebuilt event.
func (s *NativeStreamRestorer) responsesLaneDelta(typ, kind string, args, hasContent bool, ev map[string]jsonx.RawMessage) ([][]byte, error) {
	oi, ok := intField(ev, "output_index")
	if !ok {
		return nil, errStreamAborted
	}
	ci := -1
	if hasContent {
		c, okC := intField(ev, "content_index")
		if !okC {
			return nil, errStreamAborted
		}
		ci = c
	}
	frag, ok, err := mapStringField(ev, "delta")
	if err != nil || !ok {
		return nil, errStreamAborted
	}
	ident := make(map[string]jsonx.RawMessage, len(responsesIdentityKeys))
	for _, k := range responsesIdentityKeys {
		if v, present := ev[k]; present {
			ident[k] = v
		}
	}
	l, err := s.lane(responsesLaneKey(kind, oi, ci), typ, args, kind == "c", responsesDeltaBuilder(typ, ident))
	if err != nil {
		return nil, err
	}
	text, err := s.push(l, frag)
	if err != nil {
		return nil, err
	}
	if text == "" {
		return nil, nil
	}
	payload, err := l.build(text, ev["sequence_number"])
	if err != nil {
		return nil, errStreamAborted
	}
	return eventLines(typ, payload), nil
}

// mapStringField is stringField for a decoded event object.
func mapStringField(m map[string]jsonx.RawMessage, key string) (value string, ok bool, err error) {
	raw, present := m[key]
	return stringValue(raw, present)
}
