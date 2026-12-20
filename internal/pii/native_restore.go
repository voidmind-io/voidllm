package pii

import (
	"bytes"
	"errors"
	"sort"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// errNativeRestore is returned when a native response cannot be restored
// safely. It never carries response content.
var errNativeRestore = errors.New("pii: native response could not be restored safely")

// opaqueTypes lists the object types whose content is signed or encrypted by
// the provider. They are forwarded verbatim in both directions: restoring their
// text would invalidate the signature when the client sends the block back, and
// the pseudonyms in them stay pseudonyms.
var opaqueTypes = map[string]bool{
	"thinking":          true,
	"redacted_thinking": true,
	"reasoning":         true,
}

// opaqueKeys lists object keys whose string value is provider-signed or
// encrypted state and must never be rewritten.
var opaqueKeys = map[string]bool{
	"signature":         true,
	"encrypted_content": true,
}

// jsonTextKey is the key of a Responses function call whose string value is
// itself JSON text.
const jsonTextKey = "arguments"

// restoreText replaces every known pseudonym in s with its original value.
func (f *Filter) restoreText(s string) string {
	if len(f.rev) == 0 {
		return s
	}
	return string(f.Restore([]byte(s)))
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
				// Leave the pseudonym in place; the residual check rejects it.
				continue
			}
			pairs = append(pairs, pseudo, string(quoted[1:len(quoted)-1]))
		}
		f.argsReplacer = strings.NewReplacer(pairs...)
	}
	return f.argsReplacer.Replace(s)
}

// RestoreNative restores pseudonyms in a complete (non-streaming) native
// response body. JSON bodies are restored value by value and re-encoded, so an
// original value that needs JSON escaping cannot corrupt the document. Provider
// signed or encrypted reasoning content is left untouched. A body that is not
// JSON, such as an error page, is restored as plain text.
//
// Fail-closed: when a pseudonym shape that this filter did not issue remains in
// restorable content, an error is returned and the caller must withhold the
// body.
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
// anything changed. Opaque provider state is skipped, JSON text values are
// restored with escaping, and a canonical pseudonym shape that survives
// restoration is an error.
func (f *Filter) restoreTree(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
	return f.restoreTreeDepth(raw, "", 0)
}

// restoreTreeDepth is the depth-bounded implementation of restoreTree. key is
// the object key the value sits under, or "" for array elements and the root.
func (f *Filter) restoreTreeDepth(raw jsonx.RawMessage, key string, depth int) (jsonx.RawMessage, bool, error) {
	if depth > maxScanDepth {
		return nil, false, errNativeRestore
	}
	t := bytes.TrimSpace(raw)
	if len(t) == 0 {
		return raw, false, nil
	}
	switch t[0] {
	case '"':
		if opaqueKeys[key] {
			return raw, false, nil
		}
		var s string
		if err := jsonx.Unmarshal(raw, &s); err != nil {
			return nil, false, errNativeRestore
		}
		var restored string
		if key == jsonTextKey {
			restored = f.restoreArgs(s)
		} else {
			restored = f.restoreText(s)
		}
		if canonicalPseudonymRe.MatchString(restored) {
			return nil, false, errNativeRestore
		}
		if restored == s {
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
		if rawType, ok := obj["type"]; ok {
			var typ string
			if isJSONString(rawType) && jsonx.Unmarshal(rawType, &typ) == nil && opaqueTypes[typ] {
				return raw, false, nil
			}
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		changed := false
		for _, k := range keys {
			if canonicalPseudonymRe.MatchString(k) {
				return nil, false, errNativeRestore
			}
			out, did, err := f.restoreTreeDepth(obj[k], k, depth+1)
			if err != nil {
				return nil, false, err
			}
			if did {
				obj[k] = out
				changed = true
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
			out, did, err := f.restoreTreeDepth(e, key, depth+1)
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
