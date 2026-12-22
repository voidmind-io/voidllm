package proxy

import (
	"bytes"
	stdjson "encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/pii"
)

// attachmentKind classifies a validated multimodal content part.
type attachmentKind uint8

const (
	// attachmentImage is a PNG, JPEG, GIF or WebP image.
	attachmentImage attachmentKind = iota + 1
	// attachmentPDF is a PDF document.
	attachmentPDF
)

const (
	mimePDF = "application/pdf"

	// maxAttachmentURLLen bounds an https attachment URL. Signed object-store
	// URLs are long, but never legitimately beyond this.
	maxAttachmentURLLen = 8192
)

// Client-safe attachment errors. The messages are static: they never echo the
// URL, filename, MIME type or data supplied by the caller.
var (
	errAttachmentMalformed      = newClientRequestError("attachment content part is malformed")
	errAttachmentFileID         = newClientRequestError("file_id attachments are not supported; send the file as a base64 data URL")
	errAttachmentType           = newClientRequestError("unsupported attachment type; supported are PNG, JPEG, GIF and WebP images and PDF documents")
	errAttachmentURLScheme      = newClientRequestError("attachment URLs must use https")
	errAttachmentURLUnsupported = newClientRequestError("this model does not accept attachment URLs; send the attachment as a base64 data URL")
	errAttachmentToolResult     = newClientRequestError("attachments are not supported in tool results for this model")
)

// errAttachmentsNotAnonymizable marks a deployment skipped because PII
// anonymization applies to it while the request carries attachments. The
// anonymizer cannot inspect image or document content, so the request must not
// reach such a destination. No response has been written when it is returned.
var errAttachmentsNotAnonymizable = errors.New("attachments cannot be anonymized")

// errTokenInputNotAnonymizable marks a deployment skipped because PII
// anonymization applies to it while the request holds token ids. They can be
// turned back into text the anonymizer never saw, so the request must not
// reach such a destination. No response has been written when it is returned.
var errTokenInputNotAnonymizable = errors.New("token input cannot be anonymized")

// tokenInputNotAnonymizableMessage is the static client message for
// errTokenInputNotAnonymizable.
const tokenInputNotAnonymizableMessage = "token id input cannot be anonymized; send text instead of token ids"

// uncheckableContent returns why a request body of format f cannot be
// anonymized, errAttachmentsNotAnonymizable or errTokenInputNotAnonymizable,
// and nil when all of its content is text.
func uncheckableContent(f apiFormat, body []byte) error {
	if bodyHasAttachments(f, body) {
		return errAttachmentsNotAnonymizable
	}
	if pii.HasTokenInput(body) {
		return errTokenInputNotAnonymizable
	}
	return nil
}

// attachment is a validated image or PDF content part in provider neutral form.
// Exactly one of data and url is set.
type attachment struct {
	kind     attachmentKind
	mime     string
	data     string
	url      string
	filename string
}

// imageURLPart is the object form of an OpenAI image_url content part. The
// detail hint is ignored for translated providers.
type imageURLPart struct {
	URL string `json:"url"`
}

// filePart is the object form of an OpenAI file content part.
type filePart struct {
	FileData string `json:"file_data"`
	FileID   string `json:"file_id"`
	Filename string `json:"filename"`
}

// isAllowedImageMIME reports whether mime is a supported image media type.
func isAllowedImageMIME(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return true
	}
	return false
}

// parseImageURLAttachment validates the value of an image_url content part.
// The URL must be a base64 data URL with an allowed image MIME type or an
// https URL.
func parseImageURLAttachment(raw jsonx.RawMessage) (attachment, error) {
	var part imageURLPart
	if len(raw) == 0 || jsonx.Unmarshal(raw, &part) != nil || part.URL == "" {
		return attachment{}, errAttachmentMalformed
	}
	if hasDataURLPrefix(part.URL) {
		mime, data, ok := splitDataURL(part.URL)
		if !ok {
			return attachment{}, errAttachmentMalformed
		}
		if !isAllowedImageMIME(mime) {
			return attachment{}, errAttachmentType
		}
		return attachment{kind: attachmentImage, mime: mime, data: data}, nil
	}
	if err := validateHTTPSURL(part.URL); err != nil {
		return attachment{}, err
	}
	return attachment{kind: attachmentImage, url: part.URL}, nil
}

// parseFileAttachment validates the value of a file content part. Only a
// base64 PDF data URL in file_data is accepted; file_id is rejected because
// there is no file store.
func parseFileAttachment(raw jsonx.RawMessage) (attachment, error) {
	var part filePart
	if len(raw) == 0 || jsonx.Unmarshal(raw, &part) != nil {
		return attachment{}, errAttachmentMalformed
	}
	if part.FileID != "" {
		return attachment{}, errAttachmentFileID
	}
	if part.FileData == "" {
		return attachment{}, errAttachmentMalformed
	}
	mime, data, ok := splitDataURL(part.FileData)
	if !ok {
		return attachment{}, errAttachmentMalformed
	}
	if mime != mimePDF {
		return attachment{}, errAttachmentType
	}
	return attachment{kind: attachmentPDF, mime: mime, data: data, filename: part.Filename}, nil
}

// hasDataURLPrefix reports whether s starts with the data: scheme.
func hasDataURLPrefix(s string) bool {
	return len(s) >= 5 && strings.EqualFold(s[:5], "data:")
}

// splitDataURL splits "data:<mime>;base64,<payload>" into the lowercased MIME
// type and the payload. ok is false when the shape is not a base64 data URL or
// the payload is not well formed standard base64. The payload is validated in
// a single pass and never decoded.
func splitDataURL(s string) (mime, data string, ok bool) {
	if !hasDataURLPrefix(s) {
		return "", "", false
	}
	rest := s[5:]
	comma := strings.IndexByte(rest, ',')
	if comma < 0 {
		return "", "", false
	}
	header, payload := rest[:comma], rest[comma+1:]
	semi := strings.IndexByte(header, ';')
	if semi < 0 || !strings.EqualFold(header[semi+1:], "base64") {
		return "", "", false
	}
	mime = strings.ToLower(strings.TrimSpace(header[:semi]))
	if mime == "" || !isValidBase64(payload) {
		return "", "", false
	}
	return mime, payload, true
}

// isValidBase64 reports whether s is non-empty, padded standard base64 (RFC
// 4648 section 4) without whitespace.
func isValidBase64(s string) bool {
	n := len(s)
	if n == 0 || n%4 != 0 {
		return false
	}
	body := n
	if s[n-1] == '=' {
		body--
		if s[n-2] == '=' {
			body--
		}
	}
	for i := 0; i < body; i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/':
		default:
			return false
		}
	}
	return true
}

// validateHTTPSURL checks that s is a bounded, well formed https URL with a
// host. The error is always one of the static attachment errors.
func validateHTTPSURL(s string) error {
	if len(s) > maxAttachmentURLLen {
		return errAttachmentMalformed
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] == 0x7f {
			return errAttachmentMalformed
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return errAttachmentMalformed
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return errAttachmentURLScheme
	}
	return nil
}

// toAnthropicBlock converts a validated attachment into an Anthropic image or
// document content block.
func (a attachment) toAnthropicBlock() anthropicContentBlock {
	var src *anthropicSource
	if a.url != "" {
		src = &anthropicSource{Type: "url", URL: a.url}
	} else {
		src = &anthropicSource{Type: "base64", MediaType: a.mime, Data: a.data}
	}
	blockType := "image"
	if a.kind == attachmentPDF {
		blockType = "document"
	}
	return anthropicContentBlock{Type: blockType, Source: src, docName: a.filename}
}

// chatBodyHasAttachments reports whether a chat completions request body holds
// a non-text content part (image_url, input_image, file, audio or any other
// media type) in any message. The body is always parsed, because a byte scan
// for type names is bypassed by JSON unicode escapes. Keys are read with the
// same exact-match semantics as the PII anonymizer, never with case-insensitive
// struct decoding. It fails closed: a body, message or part that cannot be
// parsed, an object holding a duplicate or case-variant spelling of a key that
// matters ("messages", "content", "type"), or a "type" that is not a string
// counts as carrying attachments. Callers only run it for hops where
// anonymization applies.
func chatBodyHasAttachments(body []byte) bool {
	doc, suspicious, err := scanObject(body, "messages")
	if err != nil || suspicious {
		return true
	}
	rawMessages, ok := doc["messages"]
	if !ok {
		return false
	}
	var messages []stdjson.RawMessage
	if jsonx.Unmarshal(rawMessages, &messages) != nil {
		return true
	}
	for _, rawMsg := range messages {
		msg, suspicious, err := scanObject(rawMsg, "content")
		if err != nil || suspicious {
			return true
		}
		content := bytes.TrimSpace(msg["content"])
		if len(content) == 0 || content[0] != '[' {
			continue
		}
		var parts []stdjson.RawMessage
		if jsonx.Unmarshal(content, &parts) != nil {
			return true
		}
		for _, rawPart := range parts {
			part, suspicious, err := scanObject(rawPart, "type")
			if err != nil || suspicious {
				return true
			}
			var typ string
			if jsonx.Unmarshal(part["type"], &typ) != nil || typ != "text" {
				return true
			}
		}
	}
	return false
}

// errMalformedObject is the fixed error scanObject returns for malformed JSON;
// decoder errors can quote input bytes and are never propagated.
var errMalformedObject = errors.New("malformed JSON object")

// scanObject reads the members of the JSON object raw with exact key matching.
// suspicious is true when a key listed in watch occurs more than once, or when
// any key equals a watched key case-insensitively without being identical to
// it. err is non-nil when raw is not a JSON object.
func scanObject(raw []byte, watch ...string) (fields map[string]stdjson.RawMessage, suspicious bool, err error) {
	dec := stdjson.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, false, io.EOF
		}
		return nil, false, errMalformedObject
	}
	if d, ok := tok.(stdjson.Delim); !ok || d != '{' {
		return nil, false, errors.New("not an object")
	}
	fields = make(map[string]stdjson.RawMessage)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false, errMalformedObject
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, false, errors.New("bad key")
		}
		var val stdjson.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, false, errMalformedObject
		}
		for _, w := range watch {
			if strings.EqualFold(key, w) && key != w {
				suspicious = true
			}
		}
		if _, dup := fields[key]; dup {
			for _, w := range watch {
				if key == w {
					suspicious = true
				}
			}
		}
		fields[key] = val
	}
	if _, err := dec.Token(); err != nil {
		return nil, false, errMalformedObject
	}
	return fields, suspicious, nil
}

// bedrockDocNamer assigns Converse document names. Bedrock restricts names to
// alphanumerics, single spaces, hyphens, parentheses and square brackets, so
// the caller supplied filename is reduced to that set; an unusable name falls
// back to "document-N".
type bedrockDocNamer struct {
	count int
	seen  map[string]bool
}

// name returns a Bedrock safe, request-unique document name for filename.
func (n *bedrockDocNamer) name(filename string) string {
	n.count++
	candidate := sanitizeBedrockDocName(filename)
	if candidate == "" {
		candidate = "document-" + strconv.Itoa(n.count)
	}
	if n.seen == nil {
		n.seen = make(map[string]bool)
	}
	unique := candidate
	for i := 2; n.seen[unique]; i++ {
		unique = candidate + " (" + strconv.Itoa(i) + ")"
	}
	n.seen[unique] = true
	return unique
}

// sanitizeBedrockDocName strips a trailing .pdf extension and reduces name to
// ASCII alphanumerics, spaces, hyphens, parentheses and square brackets with
// no run of whitespace, capped at 100 characters. It returns "" when nothing
// usable remains.
func sanitizeBedrockDocName(name string) string {
	if len(name) >= 4 && strings.EqualFold(name[len(name)-4:], ".pdf") {
		name = name[:len(name)-4]
	}
	var b strings.Builder
	lastSpace := true
	for _, r := range name {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9',
			r == '-', r == '(', r == ')', r == '[', r == ']':
			b.WriteRune(r)
			lastSpace = false
		default:
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		}
		if b.Len() >= 100 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}
