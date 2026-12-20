package proxy

import (
	"bytes"
	stdjson "encoding/json"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// nativeMediaTypes lists the content block, part and item types of the native
// formats that carry media the PII anonymizer cannot inspect: images, documents,
// audio, files and computer-use screenshots.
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

// maxAttachmentScanDepth bounds the nesting followed while looking for media in
// tool results.
const maxAttachmentScanDepth = 8

// bodyHasAttachments reports whether a request body of format f holds media
// that cannot be anonymized. Chat bodies are checked by chatBodyHasAttachments,
// the native formats by the block walkers below. Like chatBodyHasAttachments it
// fails closed: a body that cannot be parsed counts as carrying attachments.
func bodyHasAttachments(f apiFormat, body []byte) bool {
	switch f {
	case formatMessages:
		return messagesBodyHasAttachments(body)
	case formatResponses:
		return responsesBodyHasAttachments(body)
	}
	return chatBodyHasAttachments(body)
}

// messagesBodyHasAttachments reports whether an Anthropic Messages request holds
// an image or document block in its system prompt or messages, including blocks
// nested in tool results.
func messagesBodyHasAttachments(body []byte) bool {
	doc, suspicious, err := scanObject(body, "messages", "system")
	if err != nil || suspicious {
		return true
	}
	if raw, ok := doc["system"]; ok && contentHasMedia(raw, 0) {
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
		if contentHasMedia(msg["content"], 0) {
			return true
		}
	}
	return false
}

// responsesBodyHasAttachments reports whether an OpenAI Responses request holds
// an image, file, audio or screenshot item or part in its input.
func responsesBodyHasAttachments(body []byte) bool {
	doc, suspicious, err := scanObject(body, "input")
	if err != nil || suspicious {
		return true
	}
	raw := bytes.TrimSpace(doc["input"])
	if len(raw) == 0 || raw[0] != '[' {
		return false
	}
	var items []stdjson.RawMessage
	if jsonx.Unmarshal(raw, &items) != nil {
		return true
	}
	for _, rawItem := range items {
		item, suspicious, err := scanObject(rawItem, "type", "content", "output")
		if err != nil || suspicious {
			return true
		}
		if rawType, ok := item["type"]; ok {
			var typ string
			if jsonx.Unmarshal(rawType, &typ) != nil || nativeMediaTypes[typ] {
				return true
			}
		}
		if contentHasMedia(item["content"], 0) || contentHasMedia(item["output"], 0) {
			return true
		}
	}
	return false
}

// contentHasMedia reports whether raw, a content value that is a string, absent
// or an array of blocks, holds a media block at any depth up to
// maxAttachmentScanDepth. A value that cannot be parsed counts as media.
func contentHasMedia(raw stdjson.RawMessage, depth int) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return false
	}
	if depth >= maxAttachmentScanDepth {
		return true
	}
	var blocks []stdjson.RawMessage
	if jsonx.Unmarshal(trimmed, &blocks) != nil {
		return true
	}
	for _, rawBlock := range blocks {
		block, suspicious, err := scanObject(rawBlock, "type", "content")
		if err != nil || suspicious {
			return true
		}
		var typ string
		if jsonx.Unmarshal(block["type"], &typ) != nil || nativeMediaTypes[typ] {
			return true
		}
		if contentHasMedia(block["content"], depth+1) {
			return true
		}
	}
	return false
}
