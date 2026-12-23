package pii

import (
	"errors"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// hintCode is one row of the type code table of the system hint: the PII type
// name whose pseudonym code is explained, and the plain wording for the model.
type hintCode struct {
	typ     string
	meaning string
}

// hintCodes is the single ordered source of the type code table in
// SystemHint. The codes themselves come from typeAbbrev, so the table cannot
// drift from the pseudonyms the filter emits. The order is part of the fixed
// text: changing it changes the hint bytes and invalidates provider prompt
// caches.
var hintCodes = []hintCode{
	{"NAME", "name"},
	{"PERSON", "person"},
	{"EMAIL", "email"},
	{"PHONE", "phone"},
	{"IBAN", "IBAN"},
	{"CREDIT_CARD", "card number"},
	{"TAX_ID", "tax ID"},
	{"CITY", "city"},
	{"LOCATION", "location"},
	{"ORG", "organization"},
	{"COMPANY", "company"},
	{"IP_ADDRESS", "IP address"},
	{"DE_TAX_NUMBER", "tax number"},
	{"DE_SOCIAL_SECURITY", "social security number"},
	{"DE_KFZ", "license plate"},
	{"DE_ID_CARD", "ID card"},
	{"DE_PASSPORT", "passport"},
	{"DE_PLZ", "postal code"},
	{"DE_HANDELSREGISTER", "commercial register"},
	{"DE_VAT_ID", "VAT ID"},
	{"DE_LANR", "physician number"},
	{"DE_BSNR", "practice number"},
	{"DE_HEALTH_INSURANCE", "health insurance number"},
	{"DE_FUEHRERSCHEIN", "driving license"},
	{"CH_AHV", "Swiss social security number"},
	{"CH_UID", "Swiss company ID"},
	{"AT_SVNR", "Austrian social security number"},
	{"ADDRESS", "address"},
}

// SystemHint is the fixed text inserted into the system prompt of an
// anonymized request so the model treats placeholders as the values they stand
// for. It is identical for every request and every organization: any variation
// would change the prompt prefix and invalidate provider side prompt caches.
// It must be treated as read-only.
var SystemHint = buildSystemHint()

func buildSystemHint() string {
	var b strings.Builder
	b.WriteString("Privacy note: personal data in this conversation has been replaced by placeholders of the form PII_<type>_<id>. ")
	b.WriteString("Treat each placeholder as the real value it stands for, copy it exactly as written (same case, never shorten, translate or reformat it), and do not ask for the original value. ")
	b.WriteString("Type codes: ")
	for i, c := range hintCodes {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(typeAbbrev(c.typ))
		b.WriteByte(' ')
		b.WriteString(c.meaning)
	}
	b.WriteString("; other codes: other personal data.")
	return b.String()
}

// HintFormat selects the request wire format AddSystemHint operates on.
type HintFormat int

const (
	// HintChat is the OpenAI chat completions format.
	HintChat HintFormat = iota + 1
	// HintMessages is the Anthropic Messages format, including count_tokens.
	HintMessages
	// HintResponses is the OpenAI Responses format.
	HintResponses
)

// ErrHintShape is returned by AddSystemHint when the body has a shape the hint
// cannot be inserted into. It carries no content; the caller forwards the body
// without the hint.
var ErrHintShape = errors.New("pii: system hint cannot be inserted into this request shape")

// AddSystemHint returns body with SystemHint added to the system prompt of the
// given format, at a fixed position and with fixed bytes:
//
//   - chat: a new message with the hint inserted directly after the leading
//     run of system and developer messages, with the role of the last of them;
//     a new system message at position 0 when there is none.
//   - messages: appended to a string system, added as a trailing text block
//     without cache_control to an array system, or set when absent.
//   - responses: appended to instructions, or set when absent.
//
// The input is never modified. It must be called on an already anonymized body
// so the hint itself is never scanned. On an unexpected shape it returns
// ErrHintShape.
func AddSystemHint(format HintFormat, body []byte) ([]byte, error) {
	root, valid := requestDocument(body)
	doc, ok := asObject(root)
	if !valid || !ok {
		return nil, ErrHintShape
	}
	var err error
	switch format {
	case HintChat:
		err = hintChat(doc)
	case HintMessages:
		err = hintTextField(doc, "system", true)
	case HintResponses:
		err = hintTextField(doc, "instructions", false)
	default:
		err = ErrHintShape
	}
	if err != nil {
		return nil, err
	}
	out, err := doc.encode()
	if err != nil {
		return nil, ErrHintShape
	}
	return out, nil
}

// appendHintText appends the hint to a JSON string value.
func appendHintText(raw jsonx.RawMessage) (jsonx.RawMessage, bool) {
	var s string
	if jsonx.Unmarshal(raw, &s) != nil {
		return nil, false
	}
	out, err := jsonx.Marshal(s + "\n\n" + SystemHint)
	if err != nil {
		return nil, false
	}
	return out, true
}

// appendHintPart appends a text part carrying the hint to a JSON array of
// content parts.
func appendHintPart(raw jsonx.RawMessage) (jsonx.RawMessage, bool) {
	part, err := jsonx.Marshal(map[string]string{"type": "text", "text": SystemHint})
	if err != nil {
		return nil, false
	}
	return insertElement(raw, len(raw)-1, part), true
}

// insertElement returns the array raw with elem inserted at position at, which
// is either the closing bracket or the start of an element.
func insertElement(raw jsonx.RawMessage, at int, elem []byte) jsonx.RawMessage {
	out := appendCompact(make([]byte, 0, len(raw)+len(elem)+1), raw[:at])
	if at == len(raw)-1 {
		if out[len(out)-1] != '[' {
			out = append(out, ',')
		}
		out = append(out, elem...)
	} else {
		out = append(append(out, elem...), ',')
	}
	return appendCompact(out, raw[at:])
}

// hintTextField inserts the hint into a top-level field that is either a
// string or, when allowArray is set, an array of text blocks.
func hintTextField(doc *jsonObject, key string, allowArray bool) error {
	raw, present := doc.get(key)
	if !present || isJSONNullOrAbsent(raw) {
		out, err := jsonx.Marshal(SystemHint)
		if err != nil {
			return ErrHintShape
		}
		doc.set(key, out)
		return nil
	}
	switch {
	case isJSONString(raw):
		out, ok := appendHintText(raw)
		if !ok {
			return ErrHintShape
		}
		doc.set(key, out)
	case allowArray && isArray(raw):
		out, ok := appendHintPart(raw)
		if !ok {
			return ErrHintShape
		}
		doc.set(key, out)
	default:
		return ErrHintShape
	}
	return nil
}

// instructionRole returns the role of msg when it is a system or developer
// message. Like decoding into a struct it matches the member name "role"
// without regard to case, lets the last one that is not null count, and fails
// on one that is not a string. It does not decode the other members: the
// decoder of some architectures rejects values there, such as a number beyond
// float64, and the hint would then be placed differently on them.
func instructionRole(msg jsonx.RawMessage) (string, bool) {
	if msg[0] != '{' {
		return "", false
	}
	role, readable := "", true
	eachMember(msg, func(key, keyEnd, val, valEnd int) {
		name, ok := decodeString(msg[key:keyEnd])
		if !ok || !strings.EqualFold(name, "role") || isNull(msg[val:valEnd]) {
			return
		}
		role, ok = decodeString(msg[val:valEnd])
		readable = readable && ok
	})
	return role, readable && (role == "system" || role == "developer")
}

// hintChat inserts the hint into the messages array of a chat request as a new
// message. It finds the leading run of instruction messages (role system or
// developer) and inserts the hint directly after it with the role of the last
// message of the run, so an upstream that only accepts one of the two roles
// never sees the other and the user's own messages, including any cache
// markers on them, are never modified and stay ahead of the hint. Without a
// leading instruction message the hint becomes a system message at position 0.
//
// Provider adapters merge system and developer messages in order into their
// system prompt, so the hint ends up last there.
func hintChat(doc *jsonObject) error {
	msgs, present := doc.get("messages")
	// null reads as no messages.
	if present && isNull(msgs) {
		msgs = jsonx.RawMessage("[]")
	}
	if !present || !isArray(msgs) {
		return ErrHintShape
	}
	role := "system"
	// The hint goes before the first message that is not an instruction, or at
	// the end when there is none.
	at := len(msgs) - 1
	runEnded := errors.New("pii: end of the leading instructions")
	err := eachElement(msgs, func(start int, elem jsonx.RawMessage) error {
		found, ok := instructionRole(elem)
		if !ok {
			at = start
			return runEnded
		}
		role = found
		return nil
	})
	if err != nil && !errors.Is(err, runEnded) {
		return ErrHintShape
	}
	hint, err := jsonx.Marshal(map[string]string{"role": role, "content": SystemHint})
	if err != nil {
		return ErrHintShape
	}
	doc.set("messages", insertElement(msgs, at, hint))
	return nil
}
