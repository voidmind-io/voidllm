package proxy

import (
	"bytes"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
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
	errAttachmentToolPDF        = newClientRequestError("PDF attachments are not supported in tool results for this model")
	errAttachmentToolResult     = newClientRequestError("attachments are not supported in tool results for this model")
)

// errAttachmentsNotAnonymizable marks a deployment skipped because PII
// anonymization applies to it while the request carries attachments. The
// anonymizer cannot inspect image or document content, so the request must not
// reach such a destination. No response has been written when it is returned.
var errAttachmentsNotAnonymizable = errors.New("attachments cannot be anonymized")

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
	src := &anthropicSource{Type: "base64", MediaType: a.mime, Data: a.data}
	if a.url != "" {
		src = &anthropicSource{Type: "url", URL: a.url}
	}
	blockType := "image"
	if a.kind == attachmentPDF {
		blockType = "document"
	}
	return anthropicContentBlock{Type: blockType, Source: src, docName: a.filename}
}

// attachmentPartTypes are the OpenAI chat content part types that carry an
// attachment.
var attachmentPartTypes = [][]byte{
	[]byte(`"image_url"`),
	[]byte(`"input_image"`),
	[]byte(`"file"`),
}

// chatBodyHasAttachments reports whether a chat completions request body holds
// an image_url, input_image or file content part in any message. A cheap byte
// scan rules out most bodies; only candidates are parsed, so the type names
// appearing in text never produce a false positive.
func chatBodyHasAttachments(body []byte) bool {
	candidate := false
	for _, marker := range attachmentPartTypes {
		if bytes.Contains(body, marker) {
			candidate = true
			break
		}
	}
	if !candidate {
		return false
	}
	var doc struct {
		Messages []struct {
			Content jsonx.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if jsonx.Unmarshal(body, &doc) != nil {
		// An unparseable body with attachment markers is treated as carrying
		// attachments: fail closed.
		return true
	}
	for _, m := range doc.Messages {
		trimmed := bytes.TrimSpace(m.Content)
		if len(trimmed) == 0 || trimmed[0] != '[' {
			continue
		}
		var parts []struct {
			Type string `json:"type"`
		}
		if jsonx.Unmarshal(trimmed, &parts) != nil {
			return true
		}
		for _, p := range parts {
			switch p.Type {
			case "image_url", "input_image", "file":
				return true
			}
		}
	}
	return false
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
