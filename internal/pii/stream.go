package pii

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// toolIDCharsetRe and toolNameCharsetRe are precompiled conservative charset
// validators for tool-call id and function name respectively. Both use the
// same charset — [A-Za-z0-9_.-]+ — which covers all known provider tool-call
// id formats (e.g. "call_abc123") and valid OpenAI function names. Any
// character outside this set (including '@', spaces, ':', non-ASCII) would
// indicate an encoding anomaly and could carry PII. Such values fail-closed.
var toolIDCharsetRe = regexp.MustCompile(`^[A-Za-z0-9_.+-]+$`)
var toolNameCharsetRe = regexp.MustCompile(`^[A-Za-z0-9_.+-]+$`)

// dataLinePrefix is the SSE field prefix per RFC 6202 §4.2. A "data" field
// line MUST begin with "data:" — the space after the colon is optional.
var dataLinePrefix = []byte("data:")

// donePayload is the SSE stream termination sentinel.
var donePayload = []byte("[DONE]")

// errStreamTerminated is returned by StreamRestorer.Push when input is
// received after the stream has already emitted its terminal [DONE] line.
var errStreamTerminated = errors.New("pii: stream already terminated")

// errStreamAborted is returned when the stream encounters a fatal protocol
// violation and the restorer enters a permanent fail-closed state.
var errStreamAborted = errors.New("pii: stream aborted due to protocol violation")

// errCarryNotEmpty is returned when a lane ends in a truncated pseudonym: the
// upstream never completed the token it started.
var errCarryNotEmpty = errors.New("pii: stream ended with incomplete pseudonym in carry buffer")

// ErrUpstreamStream is returned by the stream restorers when the upstream fails
// inside the stream: it reports an error or sends an event that is not JSON.
// Unlike every other error of a restorer it is a failure of the upstream, not a
// decision of the PII filter.
var ErrUpstreamStream = fmt.Errorf("pii: upstream stream failed: %w", errStreamAborted)

// maxStreamChoices is the maximum number of distinct choice indices allowed
// across all chunks in a single streaming request. Upstreams that emit
// millions of distinct indices would otherwise grow s.choices without bound.
// 128 covers every legitimate LLM use-case with generous headroom.
const maxStreamChoices = 128

// maxToolCallsPerChoice is the maximum number of distinct tool-call indices
// allowed per choice. A tool_calls array with more distinct indices than this
// limit is a protocol violation and causes fail-closed abort. 64 covers all
// realistic LLM use cases with generous headroom.
const maxToolCallsPerChoice = 64

// maxToolCallsTotal is the global cap on distinct tool-call carries across ALL
// choices in a single streaming request. A request that emits more than this
// number of distinct (choice, tool-index) pairs is a protocol violation and
// causes fail-closed abort. 1024 is orders of magnitude above any realistic
// use-case while still bounding memory growth from adversarial inputs.
const maxToolCallsTotal = 1024

// maxToolIDLen and maxToolNameLen bound the per-key retained state to prevent
// unbounded memory growth from adversarial inputs.
const maxToolIDLen = 256
const maxToolNameLen = 256

// maxEnvelopeValueLen bounds the envelope values that are repeated in the
// events the restorer adds, so that its output stays proportional to its input.
const maxEnvelopeValueLen = 256

// heldField is a text field of a choice that arrives in pieces and is held back
// while it can still be a part of a pseudonym. Every other string is a complete
// value and is restored within its event.
type heldField int

const (
	fieldReasoning heldField = iota
	fieldReasoningContent
	fieldContent
	fieldRefusal
	fieldText
	fieldFunctionArgs
	fieldToolArgs
	fieldToolInput
)

// deltaField returns the held field of the delta member key.
func deltaField(key string) (heldField, bool) {
	switch key {
	case "reasoning":
		return fieldReasoning, true
	case "reasoning_content":
		return fieldReasoningContent, true
	case "content":
		return fieldContent, true
	case "refusal":
		return fieldRefusal, true
	}
	return 0, false
}

// laneID names one held field of a choice. tool is the index of the tool call
// for its arguments or input, and 0 otherwise.
type laneID struct {
	field heldField
	tool  int
}

// state is the initial state of the lane of a field.
func (id laneID) state() textLane {
	switch id.field {
	case fieldContent, fieldText:
		return textLane{auto: true, prose: true}
	case fieldFunctionArgs, fieldToolArgs:
		return textLane{args: true, norm: true}
	case fieldToolInput:
		return textLane{auto: true}
	}
	return textLane{}
}

// toolCallCarry holds the header of one tool call of a choice. Later fragments
// must repeat the same id, type and name or omit them.
type toolCallCarry struct {
	id   string
	name string
	// kind is "function" or "custom", the member that carries the call.
	kind string
}

// choiceFormat is the detected format of a streaming choice's content field.
type choiceFormat int

const (
	// formatUnknown means no content delta has been observed yet.
	formatUnknown choiceFormat = iota
	// formatChat means content arrives in choices[i].delta.content.
	formatChat
	// formatCompletion means content arrives in choices[i].text.
	formatCompletion
	// formatRefusal means content arrives in choices[i].delta.refusal, where
	// OpenAI models stream the text of a refusal.
	formatRefusal
)

// choiceCarry holds the state of one choice of a stream.
type choiceCarry struct {
	// lanes holds the hold-back state per held text field.
	lanes map[laneID]*textLane
	// format is set on the first delta with content and never changes.
	format choiceFormat
	// roleSent tracks whether the role has already been emitted.
	roleSent bool
	// finished is true after a finish_reason has been seen; content after this
	// point is a protocol violation (fail-closed).
	finished bool
	// toolCalls holds the header per tool-call index.
	toolCalls map[int]*toolCallCarry
	// sawToolCall is true after at least one fully-validated tool call or
	// function call has been processed for this choice.
	sawToolCall bool
}

// StreamRestorer performs incremental, content-aware PII restore over a
// line-by-line upstream SSE stream of a chat or completion request. It delivers
// restored content to the client token by token as soon as it is safe to do so,
// that is, as soon as the held bytes cannot be the start of an issued
// pseudonym.
//
// Every event is passed on with all of its fields. Text is held back only in the
// fields that arrive in pieces: content, refusal, reasoning, reasoning_content,
// the text of a completion choice, tool call arguments, custom tool input and
// the arguments of a legacy function call. What a field holds stays until the
// field continues or its choice ends. Every other string is restored as a
// complete value within its event.
//
// A pseudonym-shaped string that was not issued for this request is passed on
// unchanged. A field that ends in a truncated issued pseudonym, an event that
// cannot be read and a stream that breaks the protocol abort the stream.
//
// Concurrency: StreamRestorer is NOT safe for concurrent use. It is designed
// for single-goroutine use inside the streaming SendStreamWriter closure.
//
// Usage:
//
//	restorer := pii.NewStreamRestorer(filter, "gpt-4o")
//	for scanner.Scan() {
//	    out, terminal, err := restorer.Push(scanner.Bytes())
//	    // handle out, terminal, err
//	}
type StreamRestorer struct {
	filter    *Filter
	modelName string
	// chunkID and created complete events for which the upstream sent no id or
	// creation time.
	chunkID string
	created int64
	// envelope holds the restored id, object, created and system_fingerprint of
	// the last event with choices, for the events the restorer has to add.
	envelope map[string]jsonx.RawMessage
	// choices maps choice index to per-choice state.
	choices map[int]*choiceCarry
	// inEvent is true when we are inside an SSE event (after "data:" but before blank).
	inEvent bool
	// terminal is true after [DONE] has been processed.
	terminal bool
	// aborted is true after an unrecoverable error; all further Pushes return errStreamAborted.
	aborted bool
	// sortedPseudonyms is a sorted snapshot of all known pseudonyms, taken at
	// construction time, for the binary search of longestPseudonymPrefixSuffix.
	sortedPseudonyms []string
	// totalToolCalls is the count of distinct tool calls across all choices.
	totalToolCalls int
}

// NewStreamRestorer creates a StreamRestorer for a single proxy request.
// filter must be the per-request Filter whose rev map contains all pseudonyms
// that were injected into the upstream request. modelName is the canonical
// model name, which replaces the one of the upstream in every event.
//
// NewStreamRestorer snapshots the known pseudonyms from filter at construction
// time. Pseudonyms added to filter later are not considered; AnonymizeJSON has
// completed before the upstream response begins.
func NewStreamRestorer(filter *Filter, modelName string) *StreamRestorer {
	v7, err := uuid.NewV7()
	if err != nil {
		v7 = uuid.New()
	}
	return &StreamRestorer{
		filter:           filter,
		modelName:        modelName,
		chunkID:          "chatcmpl-" + v7.String(),
		created:          time.Now().Unix(),
		choices:          make(map[int]*choiceCarry),
		sortedPseudonyms: makeSortedPseudonyms(filter.pseudonyms()),
	}
}

// makeSortedPseudonyms returns a lexicographically sorted copy of the given
// pseudonym slice. The sorted order enables binary search in
// longestPseudonymPrefixSuffix: to test whether any pseudonym has a given
// string as a (proper) prefix, find the first pseudonym >= the candidate
// string and check whether it starts with that string.
func makeSortedPseudonyms(pseudonyms []string) []string {
	if len(pseudonyms) == 0 {
		return nil
	}
	sorted := make([]string, len(pseudonyms))
	copy(sorted, pseudonyms)
	sort.Strings(sorted)
	return sorted
}

// Push consumes one raw upstream SSE line (as returned by bufio.Scanner.Bytes,
// without trailing newline) and returns zero or more ready-to-emit SSE lines.
//
// A nil element in the returned slice represents a blank SSE event separator
// (write a bare '\n' to the wire). Non-nil elements are complete SSE lines
// without trailing newline (write the bytes then a '\n').
//
// terminal is true when the [DONE] sentinel has been processed. The caller
// must break its scan loop when terminal is true and MUST NOT call Push again.
//
// Fail-closed contract:
//   - An event that cannot be read or breaks the protocol (a second data line in
//     one event, content after finish_reason and so on) puts the restorer into
//     the aborted state and returns errStreamAborted. On error the caller must
//     stop emitting; no further content is safe.
//   - A truncated issued pseudonym at the end of a field → errCarryNotEmpty.
//   - An error of the upstream, or an event that is not JSON →
//     ErrUpstreamStream.
//   - Any Push after terminal or aborted → errStreamTerminated / errStreamAborted.
func (s *StreamRestorer) Push(line []byte) (out [][]byte, terminal bool, err error) {
	if s.aborted {
		return nil, false, errStreamAborted
	}
	if s.terminal {
		return nil, false, errStreamTerminated
	}

	// Blank line: SSE event separator. Reset inEvent.
	if len(line) == 0 {
		s.inEvent = false
		return nil, false, nil
	}

	// Non-data lines (SSE comment, event:, id:, retry:) are discarded: they are
	// not part of the response and are not restored.
	if !bytes.HasPrefix(line, dataLinePrefix) {
		return nil, false, nil
	}

	// Strip "data:" and optional single space BEFORE the multi-line check so
	// that [DONE] detection can happen independently of SSE event state.
	payload := line[len(dataLinePrefix):]
	if len(payload) > 0 && payload[0] == ' ' {
		payload = payload[1:]
	}

	// [DONE] sentinel must be checked BEFORE the inEvent/multi-line guard.
	// Some adapters (e.g. Gemini) emit the blank SSE separator AFTER the last
	// content chunk but then emit "data: [DONE]" without a preceding blank,
	// which means the restorer still has inEvent=true from the previous data
	// line when it encounters [DONE]. [DONE] is the SSE stream terminator, not a
	// content line, and is always safe to process regardless of inEvent state.
	if bytes.Equal(payload, donePayload) {
		out, err = s.handleDone()
		if err != nil {
			s.aborted = true
			return nil, false, err
		}
		s.terminal = true
		return out, true, nil
	}

	// Two JSON data: lines without an intervening blank separator are a protocol
	// violation - fail-closed.
	if s.inEvent {
		s.aborted = true
		return nil, false, errStreamAborted
	}
	s.inEvent = true

	out, err = s.handleEvent(payload)
	if err != nil {
		s.aborted = true
		return nil, false, err
	}
	return out, false, nil
}

// handleDone releases what the lanes still hold and ends the stream.
func (s *StreamRestorer) handleDone() ([][]byte, error) {
	var out [][]byte
	for _, idx := range sortedChoiceKeys(s.choices) {
		lines, err := s.flushChoice(idx, s.choices[idx])
		if err != nil {
			return nil, err
		}
		out = append(out, lines...)
	}
	// For every choice that streamed at least one validated tool call, a
	// finish_reason must have been seen before [DONE]; if it is absent the
	// stream is truncated or malformed.
	for _, cc := range s.choices {
		if cc.sawToolCall && !cc.finished {
			return nil, errStreamAborted
		}
	}
	return append(out, []byte("data: [DONE]"), nil), nil
}

// handleEvent restores one event payload and returns the lines to emit.
func (s *StreamRestorer) handleEvent(payload []byte) ([][]byte, error) {
	var doc map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(payload, &doc); err != nil || doc == nil {
		if !jsonx.Valid(payload) {
			return nil, ErrUpstreamStream
		}
		return nil, errStreamAborted
	}
	if raw, ok := doc["error"]; ok && !isEmptyValue(raw) {
		return nil, ErrUpstreamStream
	}

	var choices []jsonx.RawMessage
	rawChoices, hasChoices := doc["choices"]
	if hasChoices {
		if err := jsonx.Unmarshal(rawChoices, &choices); err != nil {
			return nil, errStreamAborted
		}
	}
	for key, raw := range doc {
		if key == "choices" {
			continue
		}
		restored, err := s.restoreValue(raw, key)
		if err != nil {
			return nil, err
		}
		doc[key] = restored
	}

	ev := streamEvent{seen: make(map[int]struct{}, len(choices))}
	out := make([]jsonx.RawMessage, len(choices))
	for i, raw := range choices {
		choice, err := s.handleChoice(&ev, raw)
		if err != nil {
			return nil, err
		}
		out[i] = choice
	}

	if len(choices) > 0 {
		s.envelope = make(map[string]jsonx.RawMessage)
		for _, key := range []string{"id", "object", "created", "system_fingerprint"} {
			if raw, ok := doc[key]; ok && len(raw) <= maxEnvelopeValueLen {
				s.envelope[key] = raw
			}
		}
	}
	// An event of which every piece of text is held back says nothing yet.
	if ev.held && !ev.other {
		if usage, ok := doc["usage"]; !ok || isNull(usage) {
			return ev.before, nil
		}
	}
	if len(choices) > 0 {
		encoded, err := jsonx.Marshal(out)
		if err != nil {
			return nil, errStreamAborted
		}
		doc["choices"] = encoded
	}
	line, err := s.encodeEvent(doc)
	if err != nil {
		return nil, err
	}
	return append(ev.before, line, nil), nil
}

// streamEvent collects what restoring the choices of one event produces.
type streamEvent struct {
	// before holds the lines that have to precede the event.
	before [][]byte
	// held is true when a piece of text was held back completely, other when the
	// event carries something besides.
	held, other bool
	seen        map[int]struct{}
}

// choiceEvent is the work on one choice of one event.
type choiceEvent struct {
	idx int
	cc  *choiceCarry
	// final is true when the event finishes the choice: nothing is held back.
	final bool
}

// handleChoice restores one choice of an event.
func (s *StreamRestorer) handleChoice(ev *streamEvent, raw jsonx.RawMessage) (jsonx.RawMessage, error) {
	var choice map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(raw, &choice); err != nil || choice == nil {
		return nil, errStreamAborted
	}
	// A missing, null or negative index, and two choices with the same index in
	// one event, are protocol violations.
	idx, err := strconv.Atoi(string(bytes.TrimSpace(choice["index"])))
	if err != nil || idx < 0 {
		return nil, errStreamAborted
	}
	if _, dup := ev.seen[idx]; dup {
		return nil, errStreamAborted
	}
	ev.seen[idx] = struct{}{}

	cc, exists := s.choices[idx]
	if !exists {
		if len(s.choices) >= maxStreamChoices {
			return nil, errStreamAborted
		}
		cc = &choiceCarry{lanes: make(map[laneID]*textLane)}
		s.choices[idx] = cc
	}

	var delta map[string]jsonx.RawMessage
	if rawDelta, ok := choice["delta"]; ok {
		if err := jsonx.Unmarshal(rawDelta, &delta); err != nil {
			return nil, errStreamAborted
		}
	}
	finish, err := optionalString(choice["finish_reason"])
	if err != nil {
		return nil, errStreamAborted
	}
	if err := s.checkDelta(cc, choice, delta, finish); err != nil {
		return nil, err
	}

	work := &choiceEvent{idx: idx, cc: cc, final: finish != ""}
	for _, key := range sortedMembers(choice) {
		switch key {
		case "index":
		case "delta":
			if delta == nil {
				continue
			}
			if err := s.restoreDelta(ev, work, delta); err != nil {
				return nil, err
			}
			if len(delta) > 0 {
				ev.other = true
			}
			encoded, err := jsonx.Marshal(delta)
			if err != nil {
				return nil, errStreamAborted
			}
			choice[key] = encoded
		case "text":
			if !isJSONString(choice[key]) {
				continue
			}
			restored, keep, err := s.pushField(ev, work, laneID{field: fieldText}, choice[key])
			if err != nil {
				return nil, err
			}
			if !keep {
				delete(choice, key)
				continue
			}
			ev.other = true
			choice[key] = restored
		default:
			restored, err := s.restoreValue(choice[key], key)
			if err != nil {
				return nil, err
			}
			choice[key] = restored
			if !isNull(restored) {
				ev.other = true
			}
		}
	}

	// What other fields of a choice still hold goes out before the event that
	// ends it.
	if work.final {
		lines, err := s.flushChoice(idx, cc)
		if err != nil {
			return nil, err
		}
		ev.before = append(ev.before, lines...)
		cc.finished = true
	}

	encoded, err := jsonx.Marshal(choice)
	if err != nil {
		return nil, errStreamAborted
	}
	return encoded, nil
}

// checkDelta rejects a choice that breaks the protocol, before anything of it is
// processed. It also locks the content format of the choice.
func (s *StreamRestorer) checkDelta(cc *choiceCarry, choice, delta map[string]jsonx.RawMessage, finish string) error {
	// A chunk carries at most one of delta.content, delta.refusal and the text
	// of a completion choice, and none of them next to tool calls. Empty
	// strings and values that are no strings carry no text.
	active := 0
	format := formatUnknown
	for _, f := range []struct {
		raw    jsonx.RawMessage
		format choiceFormat
	}{{delta["content"], formatChat}, {delta["refusal"], formatRefusal}, {choice["text"], formatCompletion}} {
		if t := bytes.TrimSpace(f.raw); len(t) > 2 && t[0] == '"' {
			active++
			format = f.format
		}
	}
	hasCalls := !isEmptyValue(delta["tool_calls"]) || !isEmptyValue(delta["function_call"])
	switch {
	case active > 1,
		hasCalls && active > 0,
		cc.finished && (active > 0 || hasCalls),
		hasCalls && cc.format != formatUnknown && cc.format != formatChat,
		active > 0 && cc.format != formatUnknown && cc.format != format:
		return errStreamAborted
	}
	if active > 0 {
		cc.format = format
	}

	// A second finish_reason is a violation, and one that holds an issued
	// pseudonym is no reason at all.
	if finish != "" && (cc.finished || s.filter.restoreText(finish) != finish) {
		return errStreamAborted
	}
	return nil
}

// restoreDelta restores delta in place.
func (s *StreamRestorer) restoreDelta(ev *streamEvent, work *choiceEvent, delta map[string]jsonx.RawMessage) error {
	for _, key := range sortedMembers(delta) {
		raw := delta[key]
		if isNull(raw) {
			continue
		}
		if field, held := deltaField(key); held && isJSONString(raw) {
			restored, keep, err := s.pushField(ev, work, laneID{field: field}, raw)
			if err != nil {
				return err
			}
			if !keep {
				delete(delta, key)
				continue
			}
			delta[key] = restored
			continue
		}
		var restored jsonx.RawMessage
		var err error
		switch {
		case key == "role":
			// The only role of a response; the upstream value is never echoed.
			restored = jsonx.RawMessage(`"assistant"`)
			work.cc.roleSent = true
		case key == "tool_calls" && !isEmptyValue(raw):
			restored, err = s.restoreToolCalls(ev, work, raw)
		case key == "function_call" && !isEmptyValue(raw):
			restored, err = s.restoreFunctionCall(ev, work, raw)
		default:
			restored, err = s.restoreValue(raw, key)
		}
		if err != nil {
			return err
		}
		delta[key] = restored
	}
	if !work.cc.roleSent && (!isEmptyValue(delta["tool_calls"]) || !isEmptyValue(delta["function_call"])) {
		delta["role"] = jsonx.RawMessage(`"assistant"`)
		work.cc.roleSent = true
	}
	return nil
}

// pushField adds a piece of text, a JSON string, to the lane of a field and
// returns what is safe to emit. keep is false when the piece is held back
// completely.
func (s *StreamRestorer) pushField(ev *streamEvent, work *choiceEvent, id laneID, raw jsonx.RawMessage) (out jsonx.RawMessage, keep bool, err error) {
	var frag string
	if err := jsonx.Unmarshal(raw, &frag); err != nil {
		return nil, false, errStreamAborted
	}
	l, ok := work.cc.lanes[id]
	if !ok {
		state := id.state()
		l = &state
		work.cc.lanes[id] = l
	}
	l.add(frag)
	var text string
	if work.final {
		if text, err = l.flush(s.filter, s.sortedPseudonyms); err != nil {
			return nil, false, err
		}
	} else {
		text = l.release(s.filter, s.longestPseudonymPrefixSuffix(l.carry))
	}
	if text == "" && frag != "" {
		ev.held = true
		return nil, false, nil
	}
	out, err = jsonx.Marshal(text)
	if err != nil {
		return nil, false, errStreamAborted
	}
	return out, true, nil
}

// restoreFunctionCall restores a legacy delta.function_call. Its arguments are
// JSON text and arrive in pieces.
func (s *StreamRestorer) restoreFunctionCall(ev *streamEvent, work *choiceEvent, raw jsonx.RawMessage) (jsonx.RawMessage, error) {
	var fn map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(raw, &fn); err != nil || fn == nil {
		return nil, errStreamAborted
	}
	if name, ok := fn["name"]; ok && !isNull(name) {
		v, err := optionalString(name)
		if err != nil || !s.validIdentifier(v, maxToolNameLen, toolNameCharsetRe) {
			return nil, errStreamAborted
		}
	}
	work.cc.sawToolCall = true
	for _, key := range sortedMembers(fn) {
		var restored jsonx.RawMessage
		var err error
		if key == "arguments" {
			if !isJSONString(fn[key]) {
				return nil, errStreamAborted
			}
			var keep bool
			restored, keep, err = s.pushField(ev, work, laneID{field: fieldFunctionArgs}, fn[key])
			if err == nil && !keep {
				restored = jsonx.RawMessage(`""`)
			}
			ev.other = ev.other || keep || fn["name"] != nil
		} else {
			restored, err = s.restoreValue(fn[key], key)
			ev.other = true
		}
		if err != nil {
			return nil, err
		}
		fn[key] = restored
	}
	out, err := jsonx.Marshal(fn)
	if err != nil {
		return nil, errStreamAborted
	}
	return out, nil
}

// restoreToolCalls validates every element of a delta.tool_calls array and then
// restores it. Function arguments and custom tool input arrive in pieces; every
// other string is a complete value.
func (s *StreamRestorer) restoreToolCalls(ev *streamEvent, work *choiceEvent, raw jsonx.RawMessage) (jsonx.RawMessage, error) {
	cc := work.cc
	var elements []map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(raw, &elements); err != nil {
		return nil, errStreamAborted
	}
	if cc.toolCalls == nil {
		cc.toolCalls = make(map[int]*toolCallCarry)
	}

	type call struct {
		index int
		// member is "function" or "custom", body its value, and piece the
		// member of body that arrives in pieces.
		member, piece string
		body          map[string]jsonx.RawMessage
		field         heldField
	}
	calls := make([]call, len(elements))
	seen := make(map[int]struct{}, len(elements))
	for i, element := range elements {
		var header rawToolCall
		encoded, err := jsonx.Marshal(element)
		if err != nil || jsonx.Unmarshal(encoded, &header) != nil || header.Index == nil {
			return nil, errStreamAborted
		}
		index := *header.Index
		if index < 0 || index >= maxToolCallsPerChoice {
			return nil, errStreamAborted
		}
		if _, dup := seen[index]; dup {
			return nil, errStreamAborted
		}
		seen[index] = struct{}{}

		tc, known := cc.toolCalls[index]
		kind := ""
		switch {
		case known:
			kind = tc.kind
		case header.Type != nil:
			kind = *header.Type
		}
		c := call{index: index, member: kind, piece: "arguments", field: fieldToolArgs}
		switch kind {
		case "function":
		case "custom":
			c.piece, c.field = "input", fieldToolInput
		default:
			return nil, errStreamAborted
		}

		var name *string
		if body, ok := element[c.member]; ok && !isNull(body) {
			var fn rawToolCallFunction
			if jsonx.Unmarshal(body, &fn) != nil || jsonx.Unmarshal(body, &c.body) != nil {
				return nil, errStreamAborted
			}
			name = fn.Name
		}
		// The piecewise member, when present, must be a string.
		if piece, ok := c.body[c.piece]; ok && !isJSONString(piece) {
			return nil, errStreamAborted
		}
		calls[i] = c

		if known {
			// A later fragment omits id, type and name or repeats them.
			if header.ID != nil && (*header.ID == "" || *header.ID != tc.id) ||
				header.Type != nil && *header.Type != tc.kind ||
				name != nil && (*name == "" || *name != tc.name) {
				return nil, errStreamAborted
			}
			continue
		}
		if s.totalToolCalls >= maxToolCallsTotal {
			return nil, errStreamAborted
		}
		if header.ID == nil || name == nil ||
			!s.validIdentifier(*header.ID, maxToolIDLen, toolIDCharsetRe) ||
			!s.validIdentifier(*name, maxToolNameLen, toolNameCharsetRe) {
			return nil, errStreamAborted
		}
		cc.toolCalls[index] = &toolCallCarry{id: *header.ID, name: *name, kind: kind}
		s.totalToolCalls++
	}

	for i, element := range elements {
		c := calls[i]
		cc.sawToolCall = true
		for _, key := range sortedMembers(element) {
			if key == c.member && c.body != nil {
				continue
			}
			restored, err := s.restoreValue(element[key], key)
			if err != nil {
				return nil, err
			}
			element[key] = restored
		}
		if c.body == nil {
			ev.other = true
			continue
		}
		for _, key := range sortedMembers(c.body) {
			if key == c.piece {
				restored, keep, err := s.pushField(ev, work, laneID{field: c.field, tool: c.index}, c.body[key])
				if err != nil {
					return nil, err
				}
				if !keep {
					// The member stays present, so a header chunk is complete.
					restored = jsonx.RawMessage(`""`)
				}
				if keep || element["id"] != nil {
					ev.other = true
				}
				c.body[key] = restored
				continue
			}
			restored, err := s.restoreValue(c.body[key], key)
			if err != nil {
				return nil, err
			}
			c.body[key] = restored
		}
		encoded, err := jsonx.Marshal(c.body)
		if err != nil {
			return nil, errStreamAborted
		}
		element[c.member] = encoded
	}
	out, err := jsonx.Marshal(elements)
	if err != nil {
		return nil, errStreamAborted
	}
	return out, nil
}

// validIdentifier checks a tool call id or function name: bounded, of the
// expected characters and free of the pseudonyms of this request. A complete
// pseudonym shape that was not issued is accepted, in either case of its hex
// digits; any other "PII_" is not.
func (s *StreamRestorer) validIdentifier(v string, maxLen int, charset *regexp.Regexp) bool {
	if v == "" || len(v) > maxLen || !charset.MatchString(v) {
		return false
	}
	if !strings.Contains(v, pseudonymMarker) {
		return true
	}
	return nativeCanonicalRe.MatchString(v) && s.filter.restoreText(v) == v
}

// restoreValue restores the strings of a complete JSON value.
func (s *StreamRestorer) restoreValue(raw jsonx.RawMessage, key string) (jsonx.RawMessage, error) {
	if len(s.filter.rev) == 0 || !bytes.Contains(raw, []byte(pseudonymMarker)) && !bytes.Contains(raw, []byte(`\u`)) {
		return raw, nil
	}
	lastKey := key
	out, changed, err := mapJSONStrings(string(raw), func(v string, isKey bool) (string, bool, error) {
		if isKey {
			lastKey = v
			restored := s.filter.restoreText(v)
			return restored, restored != v, nil
		}
		return s.filter.restoreString(v, lastKey)
	}, nil)
	if err != nil {
		return nil, errStreamAborted
	}
	if !changed {
		return raw, nil
	}
	return jsonx.RawMessage(out), nil
}

// flushedDelta and the types below are the event that carries what a choice
// still held.
type flushedDelta struct {
	Reasoning        string            `json:"reasoning,omitempty"`
	ReasoningContent string            `json:"reasoning_content,omitempty"`
	Content          string            `json:"content,omitempty"`
	Refusal          string            `json:"refusal,omitempty"`
	FunctionCall     *flushedArguments `json:"function_call,omitempty"`
	ToolCalls        []flushedToolCall `json:"tool_calls,omitempty"`
}

type flushedArguments struct {
	Arguments string `json:"arguments"`
}

type flushedInput struct {
	Input string `json:"input"`
}

type flushedToolCall struct {
	Index    int               `json:"index"`
	Function *flushedArguments `json:"function,omitempty"`
	Custom   *flushedInput     `json:"custom,omitempty"`
}

type flushedChoice struct {
	Index        int           `json:"index"`
	Delta        *flushedDelta `json:"delta,omitempty"`
	Text         string        `json:"text,omitempty"`
	FinishReason *string       `json:"finish_reason"`
}

// flushChoice releases what the lanes of choice idx hold, as one event with the
// basic envelope fields only. It returns no lines when nothing is held.
func (s *StreamRestorer) flushChoice(idx int, cc *choiceCarry) ([][]byte, error) {
	ids := make([]laneID, 0, len(cc.lanes))
	for id, l := range cc.lanes {
		if len(l.carry)+len(l.pend) > 0 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	slices.SortFunc(ids, func(a, b laneID) int {
		return cmp.Or(cmp.Compare(a.tool, b.tool), cmp.Compare(a.field, b.field))
	})

	choice := flushedChoice{Index: idx}
	var delta flushedDelta
	for _, id := range ids {
		text, err := cc.lanes[id].flush(s.filter, s.sortedPseudonyms)
		if err != nil {
			return nil, err
		}
		switch id.field {
		case fieldReasoning:
			delta.Reasoning = text
		case fieldReasoningContent:
			delta.ReasoningContent = text
		case fieldContent:
			delta.Content = text
		case fieldRefusal:
			delta.Refusal = text
		case fieldText:
			choice.Text = text
		case fieldFunctionArgs:
			delta.FunctionCall = &flushedArguments{Arguments: text}
		case fieldToolArgs:
			delta.ToolCalls = append(delta.ToolCalls, flushedToolCall{Index: id.tool, Function: &flushedArguments{Arguments: text}})
		case fieldToolInput:
			delta.ToolCalls = append(delta.ToolCalls, flushedToolCall{Index: id.tool, Custom: &flushedInput{Input: text}})
		}
	}
	if cc.format != formatCompletion {
		choice.Delta = &delta
	}
	encoded, err := jsonx.Marshal([]flushedChoice{choice})
	if err != nil {
		return nil, errStreamAborted
	}
	doc := maps.Clone(s.envelope)
	if doc == nil {
		doc = make(map[string]jsonx.RawMessage)
	}
	doc["choices"] = encoded
	line, err := s.encodeEvent(doc)
	if err != nil {
		return nil, err
	}
	return [][]byte{line, nil}, nil
}

// encodeEvent completes the envelope of an event and renders its data line.
func (s *StreamRestorer) encodeEvent(doc map[string]jsonx.RawMessage) ([]byte, error) {
	object := "chat.completion.chunk"
	for _, cc := range s.choices {
		if cc.format == formatCompletion {
			object = "text_completion"
		}
	}
	// A nil value means: keep what the upstream sent, and add nothing.
	for _, f := range []struct {
		key      string
		value    any
		override bool
	}{
		{key: "id", value: s.chunkID},
		{key: "object", value: object},
		{key: "created", value: s.created},
		{key: "model", value: s.modelName, override: true},
	} {
		if _, ok := doc[f.key]; ok && !f.override {
			continue
		}
		encoded, err := jsonx.Marshal(f.value)
		if err != nil {
			return nil, errStreamAborted
		}
		doc[f.key] = encoded
	}
	payload, err := jsonx.Marshal(doc)
	if err != nil {
		return nil, errStreamAborted
	}
	return append([]byte("data: "), payload...), nil
}

// optionalString decodes raw, which may be absent, null or a string.
func optionalString(raw jsonx.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var s *string
	if err := jsonx.Unmarshal(raw, &s); err != nil {
		return "", err
	}
	if s == nil {
		return "", nil
	}
	return *s, nil
}

// isEmptyValue reports whether raw carries nothing: it is absent, null, false,
// 0, an empty string, an empty array or an empty object.
func isEmptyValue(raw jsonx.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	if len(t) >= 2 && (t[0] == '[' || t[0] == '{') {
		return len(bytes.TrimSpace(t[1:len(t)-1])) == 0
	}
	switch string(t) {
	case "", "null", "false", "0", `""`:
		return true
	}
	return false
}

// sortedMembers returns the keys of m in order.
func sortedMembers(m map[string]jsonx.RawMessage) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// rawToolCallFunction is the typed representation of the function or custom
// member of a tool_calls delta element.
type rawToolCallFunction struct {
	Name *string `json:"name"`
}

// rawToolCall is the typed representation of the header of one element in
// delta.tool_calls.
type rawToolCall struct {
	Index *int    `json:"index"`
	ID    *string `json:"id"`
	Type  *string `json:"type"`
}

// longestPseudonymPrefixSuffix returns L: the length of the longest suffix of
// carry that is a proper prefix (i.e., shorter than pseudonymLen) of ANY known
// pseudonym. Returns 0 if no suffix matches.
//
// Since all pseudonyms share the prefix "PII_", any carry suffix that does not
// begin with some prefix of "PII_" cannot be a prefix of any pseudonym.
// couldBePseudonymPrefix is checked first as a cheap structural early-exit.
//
// Performance: sortedPseudonyms (built once in O(N log N) in NewStreamRestorer)
// allows O(log N) binary search per suffix candidate via sort.Search. The
// inner loop runs at most pseudonymLen-1 = 30 iterations, each doing an
// O(log N) binary search and an O(M) HasPrefix check (M <= 30). Total cost
// per pushContent call is O(pseudonymLen * log N) — independent of the number
// of distinct pseudonyms. This replaces the former O(N * pseudonymLen) map
// construction that allocated up to ~300 000 map entries per request.
func (s *StreamRestorer) longestPseudonymPrefixSuffix(carry []byte) int {
	return holdBackLen(s.sortedPseudonyms, carry)
}

// holdBackLen is the implementation of longestPseudonymPrefixSuffix over an
// explicit sorted pseudonym snapshot, shared with textLane.
func holdBackLen(sortedPseudonyms []string, carry []byte) int {
	if len(sortedPseudonyms) == 0 {
		return 0
	}
	n := len(carry)
	maxCheck := n
	if maxCheck >= pseudonymLen {
		maxCheck = pseudonymLen - 1
	}
	for l := maxCheck; l >= 1; l-- {
		suffix := string(carry[n-l:])
		if !couldBePseudonymPrefix(suffix) {
			continue
		}
		// Issued pseudonyms have lowercase hex; a model may write it uppercase.
		if len(suffix) > len(pseudonymMarker)+3 {
			const hexStart = len(pseudonymMarker) + 3
			suffix = suffix[:hexStart] + strings.ToLower(suffix[hexStart:])
		}
		idx := sort.SearchStrings(sortedPseudonyms, suffix)
		if idx < len(sortedPseudonyms) && strings.HasPrefix(sortedPseudonyms[idx], suffix) {
			return l
		}
	}
	return 0
}

// couldBePseudonymPrefix reports whether s could be a proper prefix of a
// pseudonym. All pseudonyms begin with "PII_", so a candidate string of
// length l can only be a prefix if it matches the first l characters of
// "PII_<..." — it must be a prefix of pseudonymMarker, or pseudonymMarker
// must be a prefix of it (i.e., it starts with "PII_").
func couldBePseudonymPrefix(s string) bool {
	marker := pseudonymMarker
	if len(s) <= len(marker) {
		// s could be the beginning of "PII_": check that marker starts with s.
		return strings.HasPrefix(marker, s)
	}
	// s is longer than "PII_": it must start with "PII_" to be a pseudonym prefix.
	return strings.HasPrefix(s, marker)
}

// sortedChoiceKeys returns the keys of m sorted in ascending order.
// Used to produce deterministic choice ordering in output SSE.
// Insertion sort is appropriate here: choice counts are always small (1-8).
func sortedChoiceKeys(m map[int]*choiceCarry) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		key := keys[i]
		j := i - 1
		for j >= 0 && keys[j] > key {
			keys[j+1] = keys[j]
			j--
		}
		keys[j+1] = key
	}
	return keys
}
