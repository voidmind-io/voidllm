package pii

import "strings"

// promptEmbedsField is the field and content part type vLLM takes prompt
// embeddings under, a serialized tensor in place of text.
const promptEmbedsField = "prompt_embeds"

// tokenInputFields lists the top-level request fields that carry content and
// could hold it as token ids: the embeddings "input", the completions
// "prompt", the text fields of rerank and score requests and the fields that
// are named after token ids.
var tokenInputFields = []string{
	"input", "prompt",
	"query", "queries", "documents", "texts", "text_1", "text_2", "data_1", "data_2",
	"tokens", "token_ids", "prompt_token_ids", "input_ids",
}

// nestedContentFields lists further top-level fields whose objects can hold
// token ids under one of tokenIDNames.
var nestedContentFields = []string{"items", "messages", "kv_transfer_params"}

// tokenIDNames are the member names that hold token ids wherever they appear in
// a content field.
var tokenIDNames = []string{"token_ids", "prompt_token_ids", "input_ids"}

// maxTokenInputDepth bounds the array nesting followed while looking for token
// ids. A deeper value counts as holding them.
const maxTokenInputDepth = 8

// HasTokenInput reports whether the body holds token ids or prompt embeddings:
// an array with a number in it in one of tokenInputFields, or a prompt_embeds
// field. With nested set, objects inside content fields are searched for
// tokenIDNames and prompt embeddings too, which only the OpenAI shaped formats
// accept. Field names are compared case-insensitively, because some upstreams
// decode them that way.
func (d *Document) HasTokenInput(nested bool) bool {
	root := &d.Root
	for i, key := range root.Keys {
		value := &root.Values[i]
		content := foldIn(key, tokenInputFields)
		if content && value.holdsNumber(0) {
			return true
		}
		if strings.EqualFold(key, promptEmbedsField) && !value.empty() {
			return true
		}
		if nested && (content || foldIn(key, nestedContentFields)) && value.hidesTokens() {
			return true
		}
	}
	return false
}

// foldIn reports whether name equals one of names, ignoring letter case.
func foldIn(name string, names []string) bool {
	for _, n := range names {
		if strings.EqualFold(name, n) {
			return true
		}
	}
	return false
}

// empty reports whether n is null, "" or [], which stand for an unset field.
func (n *Node) empty() bool {
	switch n.Kind {
	case NodeNull:
		return true
	case NodeString:
		return n.Text == ""
	case NodeArray:
		return len(n.Values) == 0
	}
	return false
}

// holdsNumber reports whether n is an array that holds a number, directly or in
// nested arrays. Objects are not descended into.
func (n *Node) holdsNumber(depth int) bool {
	if n.Kind != NodeArray {
		return false
	}
	if depth >= maxTokenInputDepth {
		return true
	}
	for i := range n.Values {
		if n.Values[i].Kind == NodeNumber || n.Values[i].holdsNumber(depth+1) {
			return true
		}
	}
	return false
}

// hidesTokens reports whether an object in n, at any depth, holds token ids
// under one of tokenIDNames or holds prompt embeddings.
func (n *Node) hidesTokens() bool {
	for i := range n.Values {
		value := &n.Values[i]
		if n.Kind == NodeObject {
			key := n.Keys[i]
			switch {
			case foldIn(key, tokenIDNames) && value.holdsNumber(0),
				strings.EqualFold(key, promptEmbedsField) && !value.empty(),
				strings.EqualFold(key, "type") && value.Kind == NodeString && value.Text == promptEmbedsField:
				return true
			}
		}
		if value.hidesTokens() {
			return true
		}
	}
	return false
}
