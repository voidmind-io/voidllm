package pii

import (
	"bytes"
	"errors"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// ErrTokenInput is returned when a request holds token ids where text is
// expected. Token ids can be turned back into the text they encode, and the
// detectors cannot read them, so such a request is never anonymized.
var ErrTokenInput = errors.New("pii: token ids cannot be anonymized")

// tokenInputFields lists the top-level request fields that carry content and
// could hold it as token ids: the embeddings "input", the completions
// "prompt", the text fields of rerank and score requests and the fields that
// are named after token ids.
var tokenInputFields = []string{
	"input", "prompt",
	"query", "queries", "documents", "texts", "text_1", "text_2", "data_1", "data_2",
	"tokens", "token_ids", "prompt_token_ids", "input_ids",
}

// maxTokenInputDepth bounds the array nesting followed while looking for token
// ids. A deeper value counts as holding them.
const maxTokenInputDepth = 8

// HasTokenInput reports whether a request body holds token ids in a field of
// tokenInputFields: an array with a number in it, at any array depth. It
// reports false for a body that is not a JSON object, which the anonymizer
// rejects itself.
func HasTokenInput(body []byte) bool {
	var doc map[string]jsonx.RawMessage
	if jsonx.Unmarshal(body, &doc) != nil {
		return false
	}
	return docHasTokenInput(doc)
}

// docHasTokenInput is HasTokenInput on a parsed body. Field names are compared
// case-insensitively, because some upstreams decode them that way.
func docHasTokenInput(doc map[string]jsonx.RawMessage) bool {
	for key, value := range doc {
		for _, field := range tokenInputFields {
			if strings.EqualFold(key, field) && arrayHoldsNumber(value, 0) {
				return true
			}
		}
	}
	return false
}

// arrayHoldsNumber reports whether raw is an array that holds a number,
// directly or in nested arrays. Objects are not descended into. A value that
// cannot be checked counts as holding one.
func arrayHoldsNumber(raw jsonx.RawMessage, depth int) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return false
	}
	if depth >= maxTokenInputDepth {
		return true
	}
	var elements []jsonx.RawMessage
	if jsonx.Unmarshal(trimmed, &elements) != nil {
		return true
	}
	for _, element := range elements {
		e := bytes.TrimSpace(element)
		if len(e) == 0 {
			continue
		}
		if e[0] == '-' || (e[0] >= '0' && e[0] <= '9') || arrayHoldsNumber(e, depth+1) {
			return true
		}
	}
	return false
}
