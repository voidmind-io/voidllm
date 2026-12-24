package pii

import (
	"bytes"
	"errors"
	"regexp"
	"sort"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// errNativeRestore is returned when a native response cannot be restored
// safely. It never carries response content.
var errNativeRestore = errors.New("pii: native response could not be restored safely")

// opaqueTypes lists the block and item types whose content is signed or
// encrypted by the provider. They are forwarded verbatim in both directions:
// restoring their text would invalidate the signature when the client sends the
// block back, and the pseudonyms in them stay pseudonyms.
var opaqueTypes = map[string]bool{
	"thinking":          true,
	"redacted_thinking": true,
	"reasoning":         true,
}

// blockKeys lists the keys under which response content blocks and output items
// sit: Messages content, Responses output and the item or block of a stream
// event. An opaque type is only recognized there, never inside tool input or
// arguments, where the model controls every key.
var blockKeys = map[string]bool{
	"content":       true,
	"output":        true,
	"item":          true,
	"content_block": true,
}

// dataKeys lists the keys whose subtree is model-generated data (tool input,
// arguments). Opaque types are not recognized below them.
var dataKeys = map[string]bool{
	"input":     true,
	"arguments": true,
}

// nativeCanonicalRe matches the canonical pseudonym shape with the hex part in
// either case. Issued pseudonyms use lowercase hex, but a model may write them
// in uppercase; such a spelling must be restored when known and rejected when
// not, never passed on.
var nativeCanonicalRe = regexp.MustCompile(`PII_[A-Za-z0-9]{2}_[0-9A-Fa-f]{24}`)

// normalizePseudonymCase lowercases the hex part of every pseudonym in s that
// this filter issued, so one spelled in uppercase hex is found by the
// restoration. Every other text, a pseudonym shape that was not issued
// included, is left as it is.
func (f *Filter) normalizePseudonymCase(s string) string {
	if !strings.Contains(s, pseudonymMarker) {
		return s
	}
	return nativeCanonicalRe.ReplaceAllStringFunc(s, func(m string) string {
		lower := m[:7] + strings.ToLower(m[7:])
		if _, issued := f.rev[lower]; issued {
			return lower
		}
		return m
	})
}

// restoreText replaces every known pseudonym in s with its original value.
func (f *Filter) restoreText(s string) string {
	if len(f.rev) == 0 {
		return s
	}
	return string(f.Restore([]byte(f.normalizePseudonymCase(s))))
}

// restoreArgs replaces every known pseudonym in s, which is JSON text, with its
// JSON-string-escaped original value, so the result is still valid JSON when
// the original contains quotes, backslashes or control characters.
func (f *Filter) restoreArgs(s string) string {
	if len(f.rev) == 0 {
		return s
	}
	if f.argsReplacer == nil {
		pairs := make([]string, 0, len(f.rev)*2)
		for pseudo, orig := range f.rev {
			quoted, err := jsonx.Marshal(orig)
			if err != nil || len(quoted) < 2 {
				// Leave the pseudonym in place.
				continue
			}
			pairs = append(pairs, pseudo, string(quoted[1:len(quoted)-1]))
		}
		f.argsReplacer = strings.NewReplacer(pairs...)
	}
	return f.argsReplacer.Replace(f.normalizePseudonymCase(s))
}

// RestoreNative restores pseudonyms in a complete (non-streaming) native
// response body. JSON bodies are restored value by value and re-encoded, so an
// original value that needs JSON escaping cannot corrupt the document. Provider
// signed or encrypted reasoning content is left untouched. A body that is not
// JSON, such as an error page, is restored as plain text.
//
// A pseudonym shape that this filter did not issue is passed on unchanged.
//
// Fail-closed: when the document cannot be read unambiguously (repeated keys,
// nesting beyond maxScanDepth), an error is returned and the caller must
// withhold the body.
func (f *Filter) RestoreNative(body []byte) ([]byte, error) {
	if len(f.rev) == 0 {
		return body, nil
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return f.Restore(body), nil
	}
	if dup, err := hasDuplicateKeys(body); err != nil || dup {
		return nil, errNativeRestore
	}
	out, changed, err := f.restoreTree(body)
	if err != nil {
		return nil, err
	}
	if !changed {
		return body, nil
	}
	return out, nil
}

// restoreTree restores the pseudonyms in a JSON value and reports whether
// anything changed. Opaque provider blocks are skipped and serialized JSON in
// strings is restored at the JSON level.
func (f *Filter) restoreTree(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	return f.restoreTreeDepth(raw, treePos{}, 0)
}

// treePos describes where a value sits in the document.
type treePos struct {
	// key is the object key of the value; array elements have none.
	key string
	// blockKey is the nearest enclosing object key, inherited by array elements.
	blockKey string
	// data is true below a tool input or arguments key.
	data bool
}

// RestoreChat restores the pseudonyms in a complete chat or completion response
// body. Each string value is restored on its own and written back escaped for
// the place where it stands; everything else is kept byte for byte. A body that
// is not JSON, such as an error page, is restored as plain text.
func (f *Filter) RestoreChat(body []byte) []byte {
	// Without the marker, or a \u escape that could spell it, there is nothing
	// to restore.
	if len(f.rev) == 0 || (!bytes.Contains(body, []byte(pseudonymMarker)) && !bytes.Contains(body, []byte(`\u`))) {
		return body
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') || !jsonx.Valid(trimmed) {
		return f.Restore(body)
	}
	lastKey := ""
	out, changed, err := mapJSONStrings(string(body), func(v string, isKey bool) (string, bool, error) {
		if isKey {
			lastKey = v
			restored := f.restoreText(v)
			return restored, restored != v, nil
		}
		return f.restoreString(v, lastKey)
	}, nil)
	if err != nil {
		// A string that cannot be decoded: restore with escaping over the raw
		// bytes, which keeps a JSON document intact.
		return []byte(f.restoreArgs(string(body)))
	}
	if !changed {
		return body
	}
	return []byte(out)
}

// isArgumentsKey reports whether the string under key holds tool arguments or
// tool input.
func isArgumentsKey(key string) bool { return key == "arguments" || key == "input" }

// startsJSON reports whether s, the value under key, starts like JSON text: tool
// arguments that start like an object or array, and any other string that starts
// like an object, such as a structured output. Streams, which cannot see the end
// of a text, escape what they restore into either.
func startsJSON(s, key string) bool {
	t := strings.TrimLeft(s, " \t\r\n")
	return t != "" && (t[0] == '{' || (t[0] == '[' && isArgumentsKey(key)))
}

// restoreString restores one decoded string value. A string that holds a JSON
// document is restored on the decoded string values of that document, so the
// originals are escaped for that level too and escaped spellings of a pseudonym
// are found. Tool arguments are JSON by contract and escaped even when they are
// cut off; other text that is no JSON document is restored as it is.
func (f *Filter) restoreString(s, key string) (string, bool, error) {
	args := isArgumentsKey(key)
	// A complete object or array is restored as the document it is. A quoted
	// string is one only as tool arguments; elsewhere it is text in quotes.
	if looksLikeJSON(s) && (args || !strings.HasPrefix(strings.TrimSpace(s), `"`)) {
		return f.restoreJSON(s, 1)
	}
	var restored string
	if args && startsJSON(s, key) {
		restored = f.restoreArgs(s)
	} else {
		restored = f.restoreText(s)
	}
	return restored, restored != s, nil
}

// restoreJSON restores the strings of the JSON document src in place,
// descending into values that are JSON documents themselves up to
// maxJSONNesting levels.
func (f *Filter) restoreJSON(src string, depth int) (string, bool, error) {
	return mapJSONStrings(src, func(v string, isKey bool) (string, bool, error) {
		if !isKey && depth < maxJSONNesting && looksLikeJSON(v) {
			return f.restoreJSON(v, depth+1)
		}
		restored := f.restoreText(v)
		return restored, restored != v, nil
	}, nil)
}

// restoreTreeDepth is the depth-bounded implementation of restoreTree.
func (f *Filter) restoreTreeDepth(raw jsonx.RawMessage, pos treePos, depth int) (jsonx.RawMessage, bool, error) {
	if depth > maxScanDepth {
		return nil, false, errNativeRestore
	}
	t := bytes.TrimSpace(raw)
	if len(t) == 0 {
		return raw, false, nil
	}
	switch t[0] {
	case '"':
		var s string
		if err := jsonx.Unmarshal(raw, &s); err != nil {
			return nil, false, errNativeRestore
		}
		restored, changed, err := f.restoreString(s, pos.key)
		if err != nil {
			return nil, false, err
		}
		if !changed {
			return raw, false, nil
		}
		out, err := jsonx.Marshal(restored)
		if err != nil {
			return nil, false, errNativeRestore
		}
		return out, true, nil
	case '{':
		var obj map[string]jsonx.RawMessage
		if err := jsonx.Unmarshal(raw, &obj); err != nil || obj == nil {
			return nil, false, errNativeRestore
		}
		if !pos.data && blockKeys[pos.blockKey] {
			if rawType, ok := obj["type"]; ok {
				var typ string
				if isJSONString(rawType) && jsonx.Unmarshal(rawType, &typ) == nil && opaqueTypes[typ] {
					return raw, false, nil
				}
			}
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		changed := false
		for _, k := range keys {
			if k == "logprobs" {
				// Token texts can hold fragments of pseudonyms and are not
				// restorable: never forward them.
				if v := bytes.TrimSpace(obj[k]); !bytes.Equal(v, []byte("[]")) && !bytes.Equal(v, []byte("null")) {
					obj[k] = jsonx.RawMessage("[]")
					changed = true
				}
				continue
			}
			child := treePos{key: k, blockKey: k, data: pos.data || dataKeys[k]}
			out, did, err := f.restoreTreeDepth(obj[k], child, depth+1)
			if err != nil {
				return nil, false, err
			}
			if did {
				obj[k] = out
				changed = true
			}
			if restored := f.restoreText(k); restored != k {
				if _, taken := obj[restored]; !taken {
					obj[restored] = obj[k]
					delete(obj, k)
					changed = true
				}
			}
		}
		if !changed {
			return raw, false, nil
		}
		out, err := jsonx.Marshal(obj)
		if err != nil {
			return nil, false, errNativeRestore
		}
		return out, true, nil
	case '[':
		var arr []jsonx.RawMessage
		if err := jsonx.Unmarshal(raw, &arr); err != nil {
			return nil, false, errNativeRestore
		}
		changed := false
		for i, e := range arr {
			out, did, err := f.restoreTreeDepth(e, treePos{blockKey: pos.blockKey, data: pos.data}, depth+1)
			if err != nil {
				return nil, false, err
			}
			if did {
				arr[i] = out
				changed = true
			}
		}
		if !changed {
			return raw, false, nil
		}
		out, err := jsonx.Marshal(arr)
		if err != nil {
			return nil, false, errNativeRestore
		}
		return out, true, nil
	}
	return raw, false, nil
}
