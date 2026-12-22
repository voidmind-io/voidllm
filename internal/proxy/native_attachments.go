package proxy

import (
	"slices"
	"strings"

	"github.com/voidmind-io/voidllm/internal/pii"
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

// scoreContentFields are the rerank and score request fields that take text or,
// for vLLM, an object with a "content" list of parts.
var scoreContentFields = []string{"query", "queries", "documents", "data_1", "data_2", "text_1", "text_2", "items"}

// scoreMediaParts are the part types, and the member names that stand for one,
// that carry media in such a list.
var scoreMediaParts = []string{
	"image_url", "video_url", "audio_url", "input_audio", "file",
	"image_embeds", "audio_embeds", "video_embeds",
}

// maxAttachmentScanDepth bounds the nesting followed while looking for media in
// tool results.
const maxAttachmentScanDepth = 8

// hasMedia reports whether a request body of format f holds media that cannot
// be anonymized. Keys are read with the same exact-match semantics as the PII
// anonymizer. It fails closed: a message, block or part of an unexpected shape,
// an ambiguous key that matters, or a "type" that is not a string counts as
// media.
func hasMedia(f apiFormat, root *pii.Node) bool {
	if root.Kind != pii.NodeObject {
		return true
	}
	switch f {
	case formatMessages:
		return messagesHaveMedia(root)
	case formatResponses:
		return responsesHaveMedia(root)
	}
	return chatHasMedia(root) || scoreHasMedia(root)
}

// messageList returns the elements of the "messages" member. ok is false when
// the member is neither a list nor unset.
func messageList(root *pii.Node) (messages []pii.Node, ok bool) {
	m := root.Member("messages")
	if m == nil || m.Kind == pii.NodeNull {
		return nil, true
	}
	if m.Kind != pii.NodeArray {
		return nil, false
	}
	return m.Values, true
}

// chatHasMedia reports whether an OpenAI shaped request holds a content part
// other than text in any message.
func chatHasMedia(root *pii.Node) bool {
	messages, ok := messageList(root)
	if !ok || root.Ambiguous("messages") {
		return true
	}
	for i := range messages {
		msg := &messages[i]
		if msg.Kind != pii.NodeObject || msg.Ambiguous("content") {
			return true
		}
		content := msg.Member("content")
		if content == nil || content.Kind != pii.NodeArray {
			continue
		}
		for j := range content.Values {
			part := &content.Values[j]
			if part.Kind != pii.NodeObject || part.Ambiguous("type") {
				return true
			}
			typ := part.Member("type")
			if typ == nil || typ.Kind != pii.NodeString || typ.Text != "text" {
				return true
			}
		}
	}
	return false
}

// scoreHasMedia reports whether a rerank or score request holds a media part.
// Other objects, such as documents with metadata, do not count.
func scoreHasMedia(root *pii.Node) bool {
	for i, key := range root.Keys {
		if slices.ContainsFunc(scoreContentFields, func(f string) bool { return strings.EqualFold(f, key) }) &&
			holdsMediaPart(&root.Values[i]) {
			return true
		}
	}
	return false
}

// holdsMediaPart reports whether v, one input of a rerank or score request or a
// list of them, has a "content" list with a media part.
func holdsMediaPart(v *pii.Node) bool {
	if v.Kind == pii.NodeArray {
		for i := range v.Values {
			if holdsMediaPart(&v.Values[i]) {
				return true
			}
		}
		return false
	}
	for i, key := range v.Keys {
		content := &v.Values[i]
		if !strings.EqualFold(key, "content") || content.Kind != pii.NodeArray {
			continue
		}
		for j := range content.Values {
			part := &content.Values[j]
			for k, name := range part.Keys {
				if slices.Contains(scoreMediaParts, strings.ToLower(name)) {
					return true
				}
				typ := &part.Values[k]
				if strings.EqualFold(name, "type") && slices.Contains(scoreMediaParts, typ.Text) {
					return true
				}
			}
		}
	}
	return false
}

// messagesHaveMedia reports whether an Anthropic Messages request holds an
// image or document block in its system prompt or messages, including blocks
// nested in tool results.
func messagesHaveMedia(root *pii.Node) bool {
	messages, ok := messageList(root)
	if !ok || root.Ambiguous("messages", "system") || contentHasMedia(root.Member("system"), 0) {
		return true
	}
	for i := range messages {
		msg := &messages[i]
		if msg.Kind != pii.NodeObject || msg.Ambiguous("content") || contentHasMedia(msg.Member("content"), 0) {
			return true
		}
	}
	return false
}

// responsesHaveMedia reports whether an OpenAI Responses request holds an
// image, file, audio or screenshot item or part in its input.
func responsesHaveMedia(root *pii.Node) bool {
	if root.Ambiguous("input") {
		return true
	}
	input := root.Member("input")
	if input == nil || input.Kind != pii.NodeArray {
		return false
	}
	for i := range input.Values {
		item := &input.Values[i]
		if item.Kind != pii.NodeObject || item.Ambiguous("type", "content", "output") {
			return true
		}
		if typ := item.Member("type"); typ != nil && isMediaType(typ) {
			return true
		}
		if contentHasMedia(item.Member("content"), 0) || contentHasMedia(item.Member("output"), 0) {
			return true
		}
	}
	return false
}

// isMediaType reports whether the "type" value typ names media or is not a
// string at all. null stands for no type.
func isMediaType(typ *pii.Node) bool {
	switch typ.Kind {
	case pii.NodeNull:
		return false
	case pii.NodeString:
		return nativeMediaTypes[typ.Text]
	}
	return true
}

// contentHasMedia reports whether v, a content value that is a string, unset
// (nil) or a list of blocks, holds a media block at any depth up to
// maxAttachmentScanDepth.
func contentHasMedia(v *pii.Node, depth int) bool {
	if v == nil || v.Kind != pii.NodeArray {
		return false
	}
	if depth >= maxAttachmentScanDepth {
		return true
	}
	for i := range v.Values {
		block := &v.Values[i]
		if block.Kind != pii.NodeObject || block.Ambiguous("type", "content") {
			return true
		}
		if typ := block.Member("type"); typ == nil || isMediaType(typ) {
			return true
		}
		if contentHasMedia(block.Member("content"), depth+1) {
			return true
		}
	}
	return false
}
