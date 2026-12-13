package mcp

import (
	"bytes"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// toolResultShape is the part of an MCP tool result Code Mode reads.
type toolResultShape struct {
	Content           []toolContentBlock `json:"content"`
	StructuredContent jsonx.RawMessage   `json:"structuredContent"`
	IsError           bool               `json:"isError"`
}

// toolContentBlock is one entry of a tool result's content array.
type toolContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// parseToolResult decodes raw as an MCP tool result. ok is false when raw is
// not one: every top-level key must be a known result field, and content or
// structuredContent must be present. Any extra key means raw is payload data,
// not a wrapper.
func parseToolResult(raw jsonx.RawMessage) (toolResultShape, bool) {
	var tr toolResultShape
	var topLevel map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(raw, &topLevel); err != nil {
		return tr, false
	}
	for k := range topLevel {
		switch k {
		case "content", "isError", "structuredContent", "_meta", "resultType", "ttlMs", "cacheScope":
		default:
			return tr, false
		}
	}
	_, hasContent := topLevel["content"]
	_, hasStructured := topLevel["structuredContent"]
	if !hasContent && !hasStructured {
		return tr, false
	}
	if err := jsonx.Unmarshal(raw, &tr); err != nil {
		return tr, false
	}
	return tr, true
}

// toolResultError reports whether raw is a tool result flagged isError and, if
// so, the text to use as the error message: its text blocks joined by
// newlines, else its structuredContent as JSON text, else a fixed message.
// The text is bounded. The flag is read before any shape check, so a result
// carrying only the flag, or other fields besides it, is still an error, and
// it outranks structuredContent.
func toolResultError(raw jsonx.RawMessage) (string, bool) {
	// The flag is decoded on its own, so a malformed content or
	// structuredContent member cannot hide it.
	var flag struct {
		IsError bool `json:"isError"`
	}
	if err := jsonx.Unmarshal(raw, &flag); err != nil || !flag.IsError {
		return "", false
	}
	var body struct {
		Content           []toolContentBlock `json:"content"`
		StructuredContent jsonx.RawMessage   `json:"structuredContent"`
	}
	if err := jsonx.Unmarshal(raw, &body); err != nil {
		// Content that is not the expected shape: fall back to the pieces
		// that do decode on their own.
		var content struct {
			Content []toolContentBlock `json:"content"`
		}
		if jsonx.Unmarshal(raw, &content) == nil {
			body.Content = content.Content
		}
		var structured struct {
			StructuredContent jsonx.RawMessage `json:"structuredContent"`
		}
		if jsonx.Unmarshal(raw, &structured) == nil {
			body.StructuredContent = structured.StructuredContent
		}
	}
	texts := make([]string, 0, len(body.Content))
	for _, c := range body.Content {
		if c.Type == "text" && c.Text != "" {
			texts = append(texts, c.Text)
		}
	}
	if len(texts) > 0 {
		return boundErrorText(strings.Join(texts, "\n")), true
	}
	if sc := bytes.TrimSpace(body.StructuredContent); len(sc) > 0 && !bytes.Equal(sc, []byte("null")) {
		return boundErrorText(string(sc)), true
	}
	return "tool returned an error", true
}

// ToolResultIsError reports whether raw is an MCP tool result flagged isError.
func ToolResultIsError(raw jsonx.RawMessage) bool {
	_, isErr := toolResultError(raw)
	return isErr
}

// jsonContainer reports whether s is a JSON object or array.
func jsonContainer(s string) bool {
	t := strings.TrimSpace(s)
	return (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) && jsonx.Valid([]byte(t))
}

// unwrapToolResult strips the MCP tool result wrapper (including the
// 2026-07-28 resultType, ttlMs and cacheScope fields) and returns the payload:
// an object structuredContent when present, otherwise the text blocks. A
// single text block holding a JSON object or array is parsed; any other text
// stays a string, so "123" is never turned into a number. Multiple text blocks
// become an array of strings. raw is returned unchanged when it is not a tool
// result or carries no payload. Content without any text block (for example
// images) resolves to the content array itself. The
// isError flag is handled by toolResultError before this is called.
func unwrapToolResult(raw jsonx.RawMessage) jsonx.RawMessage {
	tr, ok := parseToolResult(raw)
	if !ok {
		return raw
	}

	if sc := bytes.TrimSpace(tr.StructuredContent); len(sc) > 0 && sc[0] == '{' && jsonx.Valid(sc) {
		return jsonx.RawMessage(sc)
	}

	texts := make([]string, 0, len(tr.Content))
	for _, c := range tr.Content {
		if c.Type == "text" {
			texts = append(texts, c.Text)
		}
	}
	if len(texts) == 0 {
		// No text to unwrap (image or other blocks only): the content blocks
		// themselves are the result.
		if len(tr.Content) > 0 {
			var blocks struct {
				Content jsonx.RawMessage `json:"content"`
			}
			if err := jsonx.Unmarshal(raw, &blocks); err == nil && jsonx.Valid(blocks.Content) {
				return blocks.Content
			}
		}
		return raw
	}
	if len(tr.Content) == 1 {
		if jsonContainer(texts[0]) {
			return jsonx.RawMessage(strings.TrimSpace(texts[0]))
		}
		quoted, err := jsonx.Marshal(texts[0])
		if err != nil {
			return raw
		}
		return jsonx.RawMessage(quoted)
	}
	out, err := jsonx.Marshal(texts)
	if err != nil {
		return raw
	}
	return jsonx.RawMessage(out)
}
