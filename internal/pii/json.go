package pii

import (
	"bytes"
	"errors"
	"regexp"
	"sort"
	"strings"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// knownContentPartTypes is the set of non-text content-part type values that
// carry no textual content and should be skipped (not scanned, not rejected).
// Any type value NOT in this set and NOT "text" triggers fail-closed.
var knownContentPartTypes = map[string]bool{
	"image_url":   true,
	"input_audio": true,
	"input_image": true,
	"file":        true,
	"image":       true,
	"audio":       true,
	"document":    true,
	"video":       true,
}

// coveredTopLevelFields lists the top-level request-body fields that
// anonymizeWithDetectors handles with dedicated shape validation above (user,
// stop, prompt, input, tools, messages, logit_bias, tool_choice, and the
// legacy pre-"tools" fields functions, function_call). They are excluded
// from the default unknown-field scan to avoid processing them twice.
var coveredTopLevelFields = map[string]bool{
	"user":          true,
	"stop":          true,
	"prompt":        true,
	"input":         true,
	"tools":         true,
	"messages":      true,
	"logit_bias":    true,
	"tool_choice":   true,
	"functions":     true,
	"function_call": true,
}

// exemptTopLevelFields lists structural top-level request-body fields whose
// value must remain byte-identical for routing semantics to keep working —
// a pseudonymized "model" would break routing to the correct upstream — and
// which are skipped entirely, with no shape validation, because their value
// is never free text. Every top-level field NOT in this set and NOT in
// coveredTopLevelFields is treated as potential content and scanned by
// default. Fields whose exemption depends on their value having a specific
// shape (logit_bias, tool_choice) are handled with dedicated shape
// validation above instead of living in this set — see
// coveredTopLevelFields.
var exemptTopLevelFields = map[string]bool{
	"model": true,
}

// requestParameters are the documented top-level parameter names of the request
// shapes that have no dedicated handling. Their values are scanned like any
// other field.
var requestParameters = map[string]bool{
	"best_of": true, "context_management": true, "dimensions": true, "echo": true,
	"encoding_format": true, "frequency_penalty": true, "include": true, "instructions": true,
	"logprobs": true, "max_completion_tokens": true, "max_output_tokens": true, "max_tokens": true,
	"metadata": true, "modalities": true, "n": true, "parallel_tool_calls": true, "prediction": true,
	"presence_penalty": true, "reasoning": true, "reasoning_effort": true, "response_format": true,
	"return_documents": true, "seed": true, "service_tier": true, "stop_sequences": true,
	"store": true, "stream": true, "stream_options": true, "suffix": true, "temperature": true,
	"text": true, "thinking": true, "top_k": true, "top_logprobs": true, "top_n": true, "top_p": true,
	"truncation": true, "verbosity": true, "web_search_options": true,
	"audio": true, "background": true, "cache_control": true, "container": true,
	"max_tool_calls": true, "output_config": true, "prompt_cache_key": true,
	"prompt_cache_retention": true, "safety_identifier": true,
	// Content fields. Their values are scanned or checked like any other.
	"input": true, "prompt": true, "instruction": true, "query": true, "queries": true,
	"documents": true, "texts": true, "text_1": true, "text_2": true, "data_1": true,
	"data_2": true, "items": true,
}

// hasDuplicateKeys reports whether body holds a JSON object, at any depth,
// that repeats a key. Decoders that keep the first value and decoders that keep
// the last disagree about such a body, so PII could sit in the value the
// scanner does not see while the upstream reads it. A malformed body is an
// error, which the caller treats as fail-closed as well.
func hasDuplicateKeys(body []byte) (bool, error) {
	found, err := Inspect(ShapeOpenAI, body)
	if err != nil {
		return false, err
	}
	return found.DuplicateKeys, nil
}

// anonymizeWithDetectors replaces PII in all PII-bearing string fields of an
// OpenAI-shaped request body. It handles chat completion, legacy completion,
// embeddings, and rerank/score request shapes. Explicitly covered fields (each
// with dedicated shape validation):
//
// Chat completions:
//   - messages[].content (string or array-of-parts "text" field)
//   - messages[].name
//   - messages[].tool_calls[].function.arguments (JSON string, scanned as text)
//   - messages[].tool_calls[].function.name (function-name policy, see below)
//   - messages[].function_call.arguments (legacy, JSON string, scanned as text)
//   - messages[].function_call.name (legacy, function-name policy, see below)
//   - tools[].function.name (function-name policy, see below)
//   - tools[].function.description
//   - tools[].function.parameters: string leaf values only (description, default,
//     enum strings, title, etc.); object structure and keys are never modified.
//   - top-level "user"
//
// Completions (legacy):
//   - top-level "prompt" (string or array-of-strings)
//
// Embeddings:
//   - top-level "input" (string or array-of-strings)
//
// A body with token ids in a field that carries content (see Document.HasTokenInput) is
// rejected with ErrTokenInput.
//
// All request shapes:
//   - top-level "stop" (string or array-of-strings; each string is
//     pseudonymized independently, never concatenated)
//   - top-level "logit_bias": exempt (untouched) only when it is a JSON
//     object whose keys are all 1-to-7-digit ASCII-digit strings (token
//     IDs — tokenizer vocabularies stay below 10 million entries) and whose
//     values are all JSON numbers, or is JSON null. Any other shape,
//     including a longer digit string that could carry a card or phone
//     number, is rejected fail-closed — the value is never scanned, because
//     a pseudonymized token-ID key would corrupt the bias map.
//   - top-level "tool_choice": a JSON string is scanned like any other
//     string field; JSON null is a no-op; a JSON object's
//     "function.name" gets the function-name policy (see below) — every
//     other string leaf in the object is scanned normally via
//     scanStringLeaves. Any other shape is rejected fail-closed.
//   - top-level "functions" (legacy, deprecated in favor of "tools"): each
//     element is {"name", "description", "parameters"} with "name" getting
//     the function-name policy and "description"/"parameters" scanned
//     exactly like their tools[].function counterparts. Present but not an
//     array (or JSON null) is rejected fail-closed.
//   - top-level "function_call" (legacy, deprecated in favor of
//     "tool_choice"): a JSON string is scanned like tool_choice's string
//     form; JSON null is a no-op; an object selects a function by "name"
//     directly (no nested "function" key) — "name" gets the function-name
//     policy and every other string leaf is scanned normally. Any other
//     shape is rejected fail-closed.
//
// Function-name policy (tools[].function.name, tool_choice.function.name,
// messages[].tool_calls[].function.name, messages[].function_call.name, and
// the legacy top-level functions[].name / function_call.name): the name is
// validated against functionNamePattern and, only if it matches, run through
// the same detectors used for free text. A declared function/tool name must
// reach the upstream byte-identical to the name a later tool_choice or
// tool_call selects it by, so it is never pseudonymized — if the charset
// check fails, or the charset check passes but a detector still flags the
// name as PII, the request is rejected fail-closed rather than rewriting the
// name. See validateFunctionName. Each location's handling of a JSON null or
// absent name preserves that location's prior behavior; see the comment at
// each call site for specifics.
//
// Every other top-level key — anything not listed above — is scanned by
// default: it is treated as potential free-text content and passed through
// scanStringLeaves, which pseudonymizes every string leaf independently
// (never concatenating array elements or object fields), leaves numbers,
// booleans, and null untouched, rejects PII found in an object key
// fail-closed, and bounds recursion at maxScanDepth. This covers rerank and
// score request fields (e.g. "query", "documents", "texts", "text_1",
// "text_2", "queries", "items", "instruction"), sampling and shape knobs
// that carry no routing semantics (e.g. "reasoning_effort", "service_tier",
// "modalities", "stream_options"), and any current or future
// provider-specific field (e.g. vLLM's "chat_template_kwargs") without
// endpoint-specific code — no client-supplied text reaches an upstream
// unscanned through any top-level field. Only "model" (see
// exemptTopLevelFields) is exempt from this default scan unconditionally,
// because its value must stay byte-identical for routing.
//
// detectors are called for each string value to locate PII spans. replace
// is called once per unique (type, originalValue) to obtain the pseudonym;
// it returns an error if the per-request mapping cap is exceeded.
//
// Fail-closed: returns an error when the body cannot be parsed, any covered
// field is present but has an unexpected type/shape, any field cannot be
// re-serialized, or replace returns an error. Error messages never contain
// body content or PII values.
func anonymizeWithDetectors(body []byte, detectors []Detector, replace func(typ, value string) (string, error)) ([]byte, error) {
	var refused refusedName
	out, err := anonymizeFields(body, detectors, replace, &refused)
	if err != nil && refused.set {
		return nil, refused.locate(body)
	}
	return out, err
}

// anonymizeFields is anonymizeWithDetectors, which also tells a refusal over a
// field name apart from the others through refused.
func anonymizeFields(body []byte, detectors []Detector, replace func(typ, value string) (string, error), refused *refusedName) ([]byte, error) {
	fns := newScanFns(detectors, replace, refused)
	detect := fns.text

	// Fix #3: reject any body that contains duplicate JSON object keys anywhere
	// in the document (recursive, all nesting levels). A body with duplicate keys
	// can be parsed differently by different JSON implementations: the
	// scan below reads only the last value for each key, while some upstream servers
	// retain the first. This creates a smuggling window where PII appears in an
	// earlier duplicate that the scanner does not see. Fail-closed here eliminates
	// the window; the !touched original-return path is also safe because dup-key
	// bodies are rejected before reaching it.
	root, valid := requestDocument(body)
	doc, ok := asObject(root)
	if !valid || !ok {
		// A JSON null body or a non-object body cannot be scanned: fail-closed.
		return nil, errors.New("pii: request body could not be processed for anonymization")
	}

	touched := false

	// ── top-level "user" field ──────────────────────────────────────────────
	// Fail-closed: when "user" is present but is not a string, reject rather
	// than silently forwarding unscanned content (e.g. an object or array).
	if rawUser, ok := doc.get("user"); ok {
		userStr, ok := decodeString(rawUser)
		if !ok {
			return nil, errors.New("pii: request body could not be processed for anonymization")
		}
		replaced, did, err := detect(userStr)
		if err != nil {
			return nil, errors.New("pii: request body could not be processed for anonymization")
		}
		if did {
			newJSON, err := jsonx.Marshal(replaced)
			if err != nil {
				return nil, errors.New("pii: request body could not be processed for anonymization")
			}
			doc.set("user", newJSON)
			touched = true
		}
	}

	// ── top-level "stop" field ───────────────────────────────────────────────
	// Applies to every provider: "stop" is part of the OpenAI request surface
	// regardless of endpoint. It may be a plain string, an array of strings,
	// or JSON null (OpenAI's default, meaning "no stop sequences"); null is a
	// no-op, not a covered-field violation. Unlike "prompt" and "input", an
	// array element that is not a string (e.g. a token ID) is unsupported —
	// "stop" has no token-array variant — and is rejected fail-closed. Each
	// string is pseudonymized independently; array elements are never
	// concatenated.
	if rawStop, ok := doc.get("stop"); ok {
		if !isNull(rawStop) {
			var (
				scanned jsonx.RawMessage
				did     bool
				err     error
			)
			if isArray(rawStop) {
				scanned, did, err = rewriteArray(rawStop, func(elem jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
					// "stop" has no token-ID array variant like "prompt" and
					// "input", and null does not count as a string: every
					// element that is not a string is rejected fail-closed.
					if elem[0] != '"' {
						return nil, false, errNotScannable
					}
					text, ok := decodeString(elem)
					if !ok {
						return nil, false, errNotScannable
					}
					return scanText(elem, text, detect)
				})
			} else {
				// Neither a string, an array, nor null is an unsupported shape.
				stopStr, ok := decodeString(rawStop)
				if !ok {
					return nil, errors.New("pii: request body could not be processed for anonymization")
				}
				scanned, did, err = scanText(rawStop, stopStr, detect)
			}
			if err != nil {
				return nil, errors.New("pii: request body could not be processed for anonymization")
			}
			if did {
				doc.set("stop", scanned)
				touched = true
			}
		}
	}

	// ── top-level "logit_bias" field ─────────────────────────────────────────
	// logit_bias maps token IDs (numeric-string object keys) to a bias value
	// applied by the upstream sampler. The keys are structural (a token ID,
	// not text) and must remain byte-identical for the bias to apply to the
	// intended token; rewriting a key would silently corrupt sampling. JSON
	// null is OpenAI's "no bias" default and is a no-op. A key must be 1 to
	// maxLogitBiasKeyDigits ASCII digits — tokenizer vocabularies stay below
	// 10 million entries, so a legitimate token ID never needs more digits
	// than that, and a longer digit string could be smuggling a card or
	// phone number through this field instead. Any shape that is not an
	// object of such keys mapped to JSON numbers is rejected fail-closed
	// rather than scanned or forwarded.
	if rawLogitBias, ok := doc.get("logit_bias"); ok {
		if !isNull(rawLogitBias) {
			logitBias, ok := asObject(rawLogitBias)
			if !ok {
				return nil, errors.New("pii: request body could not be processed for anonymization")
			}
			for i := range logitBias.members {
				if !isLogitBiasTokenIDKey(string(logitBias.name(i))) || !isJSONNumberLiteral(logitBias.value(i)) {
					return nil, errors.New("pii: request body could not be processed for anonymization")
				}
			}
			// Valid shape: left untouched, byte-identical — never scanned.
		}
	}

	// ── top-level "tool_choice" field ────────────────────────────────────────
	// tool_choice selects how the model should call tools. A plain JSON
	// string ("auto", "none", "required", or any other value) carries no
	// routing semantics beyond its literal value and is scanned like any
	// other string field. JSON null is OpenAI's "unset" default and is a
	// no-op. An object selects a specific function: its "function.name" is a
	// structural identifier the upstream must receive byte-identical to
	// route the call correctly, so it is validated against the charset
	// OpenAI restricts function names to and left untouched — never passed
	// to detect — while every other string leaf in the object (including
	// "type" and any sibling of "function") is potential free text and is
	// scanned normally via scanStringLeaves. Any other shape (number, bool,
	// array) is rejected fail-closed.
	if rawToolChoice, ok := doc.get("tool_choice"); ok {
		if !isNull(rawToolChoice) {
			if toolChoiceStr, ok := decodeString(rawToolChoice); ok {
				scanned, did, err := scanText(rawToolChoice, toolChoiceStr, detect)
				if err != nil {
					return nil, errors.New("pii: request body could not be processed for anonymization")
				}
				if did {
					doc.set("tool_choice", scanned)
					touched = true
				}
			} else {
				toolChoice, ok := asObject(rawToolChoice)
				if !ok {
					// Neither a string, an object, nor null: unsupported shape → fail-closed.
					return nil, errors.New("pii: request body could not be processed for anonymization")
				}

				tcTouched, err := scanLeavesExcept(toolChoice, fns, "function")
				if err != nil {
					return nil, errors.New("pii: request body could not be processed for anonymization")
				}

				if rawFn, hasFn := toolChoice.get("function"); hasFn {
					fn, ok := asObject(rawFn)
					if !ok {
						// tool_choice.function present but not an object (or is JSON null): unsupported shape.
						return nil, errors.New("pii: request body could not be processed for anonymization")
					}

					if rawName, hasName := fn.get("name"); hasName {
						// "name" present but not a string, or a valid-charset name
						// that a detector flags as PII, is rejected fail-closed by
						// validateFunctionName. JSON null unmarshals into an empty
						// string, which fails functionNamePattern's 1-character
						// minimum, so a null "name" is rejected here exactly as
						// before this policy was shared across locations.
						if err := validateFunctionName(rawName, fns); err != nil {
							return nil, err
						}
						// Valid name: left untouched, never passed to detect.
					}

					fnTouched, err := scanLeavesExcept(fn, fns, "name")
					if err != nil {
						return nil, errors.New("pii: request body could not be processed for anonymization")
					}

					if fnTouched {
						newFnJSON, err := fn.encode()
						if err != nil {
							return nil, errors.New("pii: request body could not be processed for anonymization")
						}
						toolChoice.set("function", newFnJSON)
						tcTouched = true
					}
				}

				if tcTouched {
					newTCJSON, err := toolChoice.encode()
					if err != nil {
						return nil, errors.New("pii: request body could not be processed for anonymization")
					}
					doc.set("tool_choice", newTCJSON)
					touched = true
				}
			}
		}
	}

	// ── completions "prompt" and embeddings "input" ─────────────────────────
	// Each is a string or an array of strings. Token ids are rejected above
	// (see Document.HasTokenInput), and every other shape is rejected here, so nothing
	// is forwarded unscanned.
	for _, field := range []string{"prompt", "input"} {
		raw, ok := doc.get(field)
		if !ok {
			continue
		}
		scanned, did, err := scanTextOrTexts(raw, detect)
		if err != nil {
			return nil, errors.New("pii: request body could not be processed for anonymization")
		}
		if did {
			doc.set(field, scanned)
			touched = true
		}
	}

	// ── tools[] ───────────────────────────────────────────────────────────────
	// tools[].function.name is validated against the shared function-name
	// policy; tools[].function.description is scanned as a string;
	// tools[].function.parameters scans string LEAF values only (object keys
	// and structure are never modified). Every other key on tools[].function
	// (e.g. a "strict" flag is left alone since it is not a string, but any
	// free-text sibling key) is potential free text and is scanned with
	// scanStringLeaves. Every key on the tools[] element itself other than
	// "type" (the structural type discriminator, e.g. "function") and
	// "function" (handled above) — such as "metadata", "custom", or any
	// sibling carried by a non-function tool type — is likewise scanned with
	// scanStringLeaves. "tools" present but not an array → fail-closed.
	if rawTools, ok := doc.get("tools"); ok {
		if !isArray(rawTools) {
			// "tools" is present but not an array (or is JSON null): unsupported shape.
			return nil, errors.New("pii: request body could not be processed for anonymization")
		}
		newTools, toolsTouched, err := rewriteArray(rawTools, func(rawTool jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			return scanTool(rawTool, fns)
		})
		if err != nil {
			return nil, err
		}
		if toolsTouched {
			doc.set("tools", newTools)
			touched = true
		}
	}

	// ── legacy top-level "functions" field (deprecated in favor of "tools") ──
	// functions[] predates tools[] and mirrors tools[].function directly: each
	// element is {"name", "description", "parameters"} with no nested
	// "function" wrapper. "name" gets the shared function-name policy
	// (validated and left untouched, never scanned) for the same reason as
	// tools[].function.name; "description" and "parameters" get the same
	// shape-validated scanning as their tools[].function counterparts. Every
	// other key on the element is potential free text and is scanned with
	// scanStringLeaves, exactly like tools[].function's sibling keys.
	// "functions" present but not an array (or JSON null): unsupported shape
	// → fail-closed.
	if rawFunctions, ok := doc.get("functions"); ok {
		if !isArray(rawFunctions) {
			return nil, errors.New("pii: request body could not be processed for anonymization")
		}
		newFunctions, functionsTouched, err := rewriteArray(rawFunctions, func(rawFn jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			// functions[] element that is not a JSON object (or is JSON null):
			// unsupported shape → fail-closed.
			fn, ok := asObject(rawFn)
			if !ok {
				return nil, false, errNotScannable
			}
			// A null "name" keeps this location's prior behavior: before this
			// field was moved out of the default unknown-field scan, a null
			// "name" was a scalar leaf left untouched by scanStringLeaves.
			fnTouched, err := scanFunctionDeclaration(fn, fns)
			if err != nil || !fnTouched {
				return rawFn, false, err
			}
			out, err := fn.encode()
			return out, true, err
		})
		if err != nil {
			return nil, err
		}
		if functionsTouched {
			doc.set("functions", newFunctions)
			touched = true
		}
	}

	// ── legacy top-level "function_call" field (deprecated in favor of
	// "tool_choice") ─────────────────────────────────────────────────────────
	// function_call predates tool_choice and mirrors it directly, minus the
	// nested "function" wrapper: a JSON string ("auto", "none", or any other
	// value) carries no routing semantics beyond its literal value and is
	// scanned like any other string field; JSON null is a no-op; an object
	// selects a specific function by "name" directly (no "function" key), so
	// "name" gets the shared function-name policy and every other string
	// leaf in the object is scanned normally via scanStringLeaves. Any other
	// shape is rejected fail-closed.
	if rawFunctionCall, ok := doc.get("function_call"); ok {
		if !isNull(rawFunctionCall) {
			if fcStr, ok := decodeString(rawFunctionCall); ok {
				scanned, did, err := scanText(rawFunctionCall, fcStr, detect)
				if err != nil {
					return nil, errors.New("pii: request body could not be processed for anonymization")
				}
				if did {
					doc.set("function_call", scanned)
					touched = true
				}
			} else {
				fc, ok := asObject(rawFunctionCall)
				if !ok {
					// Neither a string, an object, nor null: unsupported shape → fail-closed.
					return nil, errors.New("pii: request body could not be processed for anonymization")
				}

				fcTouched, err := scanLeavesExcept(fc, fns, "name")
				if err != nil {
					return nil, errors.New("pii: request body could not be processed for anonymization")
				}

				// function_call.name
				// JSON null keeps this location's prior behavior: before this
				// field was moved out of the default unknown-field scan, a
				// null "name" was a scalar leaf left untouched by
				// scanStringLeaves.
				if rawName, hasName := fc.get("name"); hasName {
					if !isNull(rawName) {
						if err := validateFunctionName(rawName, fns); err != nil {
							return nil, err
						}
					}
				}

				if fcTouched {
					newFCJSON, err := fc.encode()
					if err != nil {
						return nil, errors.New("pii: request body could not be processed for anonymization")
					}
					doc.set("function_call", newFCJSON)
					touched = true
				}
			}
		}
	}

	// ── messages array ───────────────────────────────────────────────────────
	if rawMessages, hasMessages := doc.get("messages"); hasMessages {
		if !isArray(rawMessages) {
			// "messages" is present but not an array (or is JSON null): unsupported shape.
			return nil, errors.New("pii: request body could not be processed for anonymization")
		}
		newMessages, messagesTouched, err := rewriteArray(rawMessages, func(rawMsg jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			return scanMessage(rawMsg, fns)
		})
		if err != nil {
			return nil, err
		}
		if messagesTouched {
			doc.set("messages", newMessages)
			touched = true
		}
	}

	// ── every other top-level field: scanned by default ─────────────────────
	// Any top-level key that is neither explicitly covered above nor in the
	// structural exempt set is potential free-text content. Scan it with
	// scanStringLeaves: every string leaf is pseudonymized independently
	// (never concatenated), object keys are checked for PII and rejected
	// fail-closed, recursion is bounded by maxScanDepth, and numbers, booleans,
	// and null are left untouched. This is what covers rerank/score fields
	// (query, documents, texts, text_1, text_2, ...) and any other current or
	// future field without endpoint-specific code.
	//
	// The members of a jsonObject are sorted by name, so processing order is
	// deterministic across runs. pseudonymFor records the first-seen spelling
	// of a case-normalized value (e.g. "User@Example.com" vs.
	// "user@example.com") for Restore, and without a fixed order which spelling
	// wins would vary run to run.
	for i := range doc.members {
		key := string(doc.name(i))
		if coveredTopLevelFields[key] || exemptTopLevelFields[key] {
			continue
		}
		// A key cannot be rewritten: PII in one refuses the request, as it
		// does for nested keys. The parameter names every client sends are
		// not judged, so that a word list cannot refuse all requests.
		if !requestParameters[key] {
			hit, err := fns.fieldName(key)
			if err != nil || hit {
				return nil, errors.New("pii: request body could not be processed for anonymization")
			}
		}
		scanned, did, err := scanStringLeaves(doc.value(i), fns)
		if err != nil {
			return nil, errors.New("pii: request body could not be processed for anonymization")
		}
		if did {
			doc.replace(i, scanned)
			touched = true
		}
	}

	if !touched {
		// No modifications: a copy of the original, not the re-serialized
		// doc, keeps a valid body byte-identical.
		return unchanged(body), nil
	}

	out, err := doc.encode()
	if err != nil {
		return nil, errors.New("pii: request body could not be processed for anonymization")
	}
	return out, nil
}

// unchanged returns a copy of a body in which nothing was replaced, as the
// filter read it: invalid UTF-8 is corrected like it was for reading, so that
// the upstream gets the text that was scanned. A valid body is copied as it is.
func unchanged(body []byte) []byte {
	return bytes.Clone(jsonx.ValidUTF8(body))
}

// errNotScannable is the error of the chat request walkers below. It never
// carries body content or PII values.
var errNotScannable = errors.New("pii: request body could not be processed for anonymization")

// scanMember scans the member called name of obj with scan, when present, and
// reports whether it changed.
func scanMember(obj *jsonObject, name string, scan func(jsonx.RawMessage) (jsonx.RawMessage, bool, error)) (bool, error) {
	i, ok := obj.find(name)
	if !ok {
		return false, nil
	}
	scanned, did, err := scan(obj.value(i))
	if err != nil {
		return false, err
	}
	if did {
		obj.replace(i, scanned)
	}
	return did, nil
}

// scanStringMember scans the member called name of obj, when present. A value
// that is neither a string nor null is an error.
func scanStringMember(obj *jsonObject, name string, fns scanFns) (bool, error) {
	return scanMember(obj, name, func(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		text, ok := decodeString(raw)
		if !ok {
			return nil, false, errNotScannable
		}
		return scanText(raw, text, fns.text)
	})
}

// checkNameMember applies the function-name policy to the member "name" of obj
// when it is present and not null.
func checkNameMember(obj *jsonObject, fns scanFns) error {
	raw, ok := obj.get("name")
	if !ok || isNull(raw) {
		return nil
	}
	return validateFunctionName(raw, fns)
}

// scanLeavesExcept scans every member of obj that is not listed in skip with
// scanStringLeaves, in name order, and reports whether anything changed. Names
// are not judged.
func scanLeavesExcept(obj *jsonObject, fns scanFns, skip ...string) (bool, error) {
	changed := false
	for i := range obj.members {
		if containsString(skip, string(obj.name(i))) {
			continue
		}
		scanned, did, err := scanStringLeaves(obj.value(i), fns)
		if err != nil {
			return false, err
		}
		if did {
			obj.replace(i, scanned)
			changed = true
		}
	}
	return changed, nil
}

// scanFunctionDeclaration scans a declared function: "name" is checked and
// never rewritten, "description" must be a string, and the string values of
// "parameters" and of every other member are scanned. It reports whether fn
// changed. The error of a refused name is the one of validateFunctionName.
func scanFunctionDeclaration(fn *jsonObject, fns scanFns) (bool, error) {
	if err := checkNameMember(fn, fns); err != nil {
		return false, err
	}
	descTouched, err := scanStringMember(fn, "description", fns)
	if err != nil {
		return false, errNotScannable
	}
	paramsTouched, err := scanMember(fn, "parameters", func(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return scanStringLeaves(raw, fns)
	})
	if err != nil {
		return false, errNotScannable
	}
	restTouched, err := scanLeavesExcept(fn, fns, "name", "description", "parameters")
	if err != nil {
		return false, errNotScannable
	}
	return descTouched || paramsTouched || restTouched, nil
}

// scanTool scans one element of tools[].
func scanTool(rawTool jsonx.RawMessage, fns scanFns) (jsonx.RawMessage, bool, error) {
	// An element that is not a JSON object (or is JSON null) is an unsupported
	// shape → fail-closed. The same holds for its "function".
	tool, ok := asObject(rawTool)
	if !ok {
		return nil, false, errNotScannable
	}
	touched := false

	if rawFn, hasFn := tool.get("function"); hasFn {
		fn, ok := asObject(rawFn)
		if !ok {
			return nil, false, errNotScannable
		}
		// A null "name" keeps this location's prior behavior (this field was
		// previously unvalidated and passed through unchanged).
		fnTouched, err := scanFunctionDeclaration(fn, fns)
		if err != nil {
			return nil, false, err
		}
		if fnTouched {
			newFn, err := fn.encode()
			if err != nil {
				return nil, false, errNotScannable
			}
			tool.set("function", newFn)
			touched = true
		}
	}

	// tools[]: every key other than "type" and "function" is potential free
	// text (e.g. "metadata", "custom", or a sibling carried by a non-function
	// tool type) and is scanned with scanStringLeaves.
	restTouched, err := scanLeavesExcept(tool, fns, "type", "function")
	if err != nil {
		return nil, false, errNotScannable
	}
	if !touched && !restTouched {
		return rawTool, false, nil
	}
	out, err := tool.encode()
	if err != nil {
		return nil, false, errNotScannable
	}
	return out, true, nil
}

// scanMessage scans one element of messages[].
func scanMessage(rawMsg jsonx.RawMessage, fns scanFns) (jsonx.RawMessage, bool, error) {
	// An element that is not a JSON object (or is JSON null) is an unsupported
	// shape → fail-closed.
	msg, ok := asObject(rawMsg)
	if !ok {
		return nil, false, errNotScannable
	}

	// messages[].name
	// Fail-closed: when "name" is present but is not a string, reject rather
	// than silently forwarding unscanned content.
	nameTouched, err := scanStringMember(msg, "name", fns)
	if err != nil {
		return nil, false, errNotScannable
	}

	// messages[].content (string or array-of-parts).
	// JSON null is the legitimate "no text content" shape used by assistant
	// messages that carry only tool_calls (OpenAI spec). There is nothing to
	// scan; tool_calls on the same message are handled separately below.
	contentTouched, err := scanMember(msg, "content", func(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		if isNull(raw) {
			return raw, false, nil
		}
		if text, ok := decodeString(raw); ok {
			return scanText(raw, text, fns.text)
		}
		// Array content (multi-modal parts). Any other shape is unsupported
		// for a covered field → fail-closed.
		if !isArray(raw) {
			return nil, false, errNotScannable
		}
		return rewriteArray(raw, func(rawPart jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			return scanContentPart(rawPart, fns)
		})
	})
	if err != nil {
		return nil, false, errNotScannable
	}

	callTouched, err := scanMember(msg, "function_call", func(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return scanLegacyCall(raw, fns)
	})
	if err != nil {
		return nil, false, err
	}

	toolCallsTouched, err := scanMember(msg, "tool_calls", func(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		return scanToolCalls(raw, fns)
	})
	if err != nil {
		return nil, false, err
	}

	// Every other message field (refusal, reasoning_content, audio,
	// annotations, and any field a provider adds) is scanned like an unknown
	// top-level field instead of being skipped.
	extrasTouched, err := scanRemainingFields(msg, messageHandledKeys, fns)
	if err != nil {
		return nil, false, errNotScannable
	}

	if !nameTouched && !contentTouched && !callTouched && !toolCallsTouched && !extrasTouched {
		return rawMsg, false, nil
	}
	out, err := msg.encode()
	if err != nil {
		return nil, false, errNotScannable
	}
	return out, true, nil
}

// scanContentPart scans one element of an array message content.
func scanContentPart(rawPart jsonx.RawMessage, fns scanFns) (jsonx.RawMessage, bool, error) {
	// A part that is not a JSON object (or is JSON null) is fail-closed, as is
	// one without a string "type": whether it carries text is then unknown.
	part, ok := asObject(rawPart)
	if !ok {
		return nil, false, errNotScannable
	}
	rawType, hasType := part.get("type")
	if !hasType {
		return nil, false, errNotScannable
	}
	partType, ok := decodeString(rawType)
	if !ok {
		return nil, false, errNotScannable
	}
	if partType != "text" {
		// A known non-text part (image_url, input_audio, file, etc.) carries
		// no scannable text. An unknown type is rejected (conservative).
		if knownContentPartTypes[partType] {
			return rawPart, false, nil
		}
		return nil, false, errNotScannable
	}
	// Every other member and key of the text part.
	extrasTouched, err := scanRemainingFields(part, map[string]bool{"type": true, "text": true}, fns)
	if err != nil {
		return nil, false, errNotScannable
	}
	// A text part without a "text" field has nothing more to scan; a "text"
	// that is not a string is fail-closed.
	textTouched, err := scanStringMember(part, "text", fns)
	if err != nil {
		return nil, false, errNotScannable
	}
	if !extrasTouched && !textTouched {
		return rawPart, false, nil
	}
	out, err := part.encode()
	if err != nil {
		return nil, false, errNotScannable
	}
	return out, true, nil
}

// scanLegacyCall scans messages[].function_call.
func scanLegacyCall(rawFC jsonx.RawMessage, fns scanFns) (jsonx.RawMessage, bool, error) {
	// "function_call" present but not an object (or is JSON null) is an
	// unsupported shape.
	fc, ok := asObject(rawFC)
	if !ok {
		return nil, false, errNotScannable
	}
	// Same shared function-name policy as the other three locations: validated
	// and left untouched when valid. JSON null keeps this location's prior
	// behavior (previously unvalidated and passed through unchanged).
	if err := checkNameMember(fc, fns); err != nil {
		return nil, false, err
	}
	// Every other member and key of the legacy function call.
	extrasTouched, err := scanRemainingFields(fc, map[string]bool{"name": true, "arguments": true}, fns)
	if err != nil {
		return nil, false, errNotScannable
	}
	argsTouched, err := scanStringMember(fc, "arguments", fns)
	if err != nil {
		return nil, false, errNotScannable
	}
	if !extrasTouched && !argsTouched {
		return rawFC, false, nil
	}
	out, err := fc.encode()
	if err != nil {
		return nil, false, errNotScannable
	}
	return out, true, nil
}

// scanToolCalls scans messages[].tool_calls: first the function of every call,
// then the custom tool payload and every other key of every call.
func scanToolCalls(rawCalls jsonx.RawMessage, fns scanFns) (jsonx.RawMessage, bool, error) {
	if !isArray(rawCalls) {
		return nil, false, errNotScannable
	}
	calls, functionsTouched, err := rewriteArray(rawCalls, func(rawCall jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		call, ok := asObject(rawCall)
		if !ok {
			return nil, false, errNotScannable
		}
		touched, err := scanMember(call, "function", func(raw jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			return scanCalledFunction(raw, fns)
		})
		if err != nil || !touched {
			return rawCall, false, err
		}
		out, err := call.encode()
		return out, true, err
	})
	if err != nil {
		return nil, false, err
	}
	calls, customTouched, err := rewriteArray(calls, func(rawCall jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		call, ok := asObject(rawCall)
		if !ok {
			return nil, false, errNotScannable
		}
		touched, err := scanCustomToolCall(call, fns)
		if err != nil {
			return nil, false, errNotScannable
		}
		if !touched {
			return rawCall, false, nil
		}
		out, err := call.encode()
		return out, true, err
	})
	if err != nil {
		return nil, false, err
	}
	return calls, functionsTouched || customTouched, nil
}

// scanCalledFunction scans tool_calls[].function.
func scanCalledFunction(rawFn jsonx.RawMessage, fns scanFns) (jsonx.RawMessage, bool, error) {
	fn, ok := asObject(rawFn)
	if !ok {
		return nil, false, errNotScannable
	}
	// Same shared function-name policy as tools[].function.name: validated and
	// left untouched when valid, because the model's declared call must match a
	// tool name byte-identical. JSON null keeps this location's prior behavior
	// (previously unvalidated and passed through unchanged).
	if err := checkNameMember(fn, fns); err != nil {
		return nil, false, err
	}
	// Every other member and key of the function object.
	extrasTouched, err := scanRemainingFields(fn, map[string]bool{"name": true, "arguments": true}, fns)
	if err != nil {
		return nil, false, errNotScannable
	}
	argsTouched, err := scanStringMember(fn, "arguments", fns)
	if err != nil {
		return nil, false, errNotScannable
	}
	if !extrasTouched && !argsTouched {
		return rawFn, false, nil
	}
	out, err := fn.encode()
	if err != nil {
		return nil, false, errNotScannable
	}
	return out, true, nil
}

// newDetectFunc returns the shared text scanner used by every request walker.
// For a text it runs all detectors, sorts and de-overlaps the merged spans and
// replaces them with the pseudonyms returned by replace. Text that holds escape
// sequences is also searched in its decoded views, see replaceEscaped. It
// reports the rewritten text and whether anything was replaced.
func newDetectFunc(detectors []Detector, replace func(typ, value string) (string, error)) func(string) (string, bool, error) {
	return func(text string) (string, bool, error) {
		if strings.IndexByte(text, '\\') >= 0 {
			views, err := textViews(text)
			if err != nil {
				return "", false, err
			}
			if len(views) > 1 {
				return replaceEscaped(views, detectors, replace)
			}
		}
		var spans []Span
		for _, d := range detectors {
			found, err := d.Find(text)
			if err != nil {
				return "", false, err
			}
			spans = append(spans, found...)
		}
		if len(spans) == 0 {
			return text, false, nil
		}
		// Sort and de-overlap merged spans from all detectors.
		// Primary: Start ascending. Secondary: End descending (longest first).
		// Tertiary: Type ascending — ensures fully-identical intervals (same
		// Start and End, different Type) always produce the same winner in
		// deOverlap regardless of detector ordering or input order, making
		// multi-turn pseudonym assignment fully deterministic.
		sort.Slice(spans, func(i, j int) bool {
			if spans[i].Start != spans[j].Start {
				return spans[i].Start < spans[j].Start
			}
			if spans[i].End != spans[j].End {
				return spans[i].End > spans[j].End // longest first on tie
			}
			return spans[i].Type < spans[j].Type // stable type tie-break
		})
		spans = deOverlap(spans)
		out, touched, err := replaceSpansInText(text, spans, replace)
		return out, touched, err
	}
}

// replaceSpansInText substitutes the given non-overlapping, Start-sorted
// spans in text with pseudonyms returned by replace. A single left-to-right
// pass over the sorted spans builds the result with a strings.Builder,
// copying the unchanged gap between consecutive spans directly. This is O(n)
// in the length of text with at most one allocation for the Builder's buffer.
// Returns an error if replace returns an error for any span.
func replaceSpansInText(text string, spans []Span, replace func(typ, value string) (string, error)) (string, bool, error) {
	if len(spans) == 0 {
		return text, false, nil
	}
	var b strings.Builder
	// Room for every span to grow into a pseudonym, so the result is not
	// copied into a larger buffer.
	b.Grow(len(text) + len(spans)*pseudonymLen)
	cursor := 0
	for _, s := range spans {
		// Copy the unchanged prefix between the previous span's end and this
		// span's start. Spans are Start-sorted and non-overlapping, so cursor
		// is always <= s.Start.
		b.WriteString(text[cursor:s.Start])
		orig := text[s.Start:s.End]
		pseudo, err := replace(s.Type, orig)
		if err != nil {
			return "", false, err
		}
		b.WriteString(pseudo)
		cursor = s.End
	}
	// Append any trailing text after the last span.
	b.WriteString(text[cursor:])
	return b.String(), true, nil
}

// deOverlap merges overlapping spans from a Start-ascending sorted slice
// into their union intervals, guaranteeing that no byte flagged by any
// detector is left unmasked.
//
// Algorithm: maintain an accumulated interval [curStart, curEnd) and the
// "dominant" span for that interval (the one whose matched text covers the
// most bytes; ties broken by the span seen first, i.e. leftmost). For each
// subsequent span, if it overlaps or is adjacent to the accumulated interval,
// extend the interval to max(curEnd, span.End) and update the dominant type
// to the longest contributing span. When a span is strictly disjoint, flush
// the accumulated interval as a single Span and start a new one.
//
// The Type of a merged span is taken from the longest contributing span
// (largest End−Start); on a tie the first-seen (leftmost) span's type is
// kept. The original text covered by the union is text[curStart:curEnd],
// which is passed as a single value to replace() so that pseudonymization
// treats the union as one PII entity and Restore always round-trips the
// exact union substring.
//
// Privacy invariant: every byte in any input Span appears in exactly one
// output Span — no byte is dropped. The merged output may over-mask the
// gap bytes between two overlapping spans, which is acceptable: the
// worst case is slight over-anonymization, never under-anonymization.
func deOverlap(spans []Span) []Span {
	if len(spans) == 0 {
		return spans
	}
	result := make([]Span, 0, len(spans))

	cur := spans[0]
	curLen := cur.End - cur.Start

	for _, s := range spans[1:] {
		if s.Start < cur.End {
			// Overlapping or contained: merge into union.
			// (s.Start == cur.End would be adjacent but is intentionally left
			// disjoint; the condition is strictly less-than, not less-or-equal.)
			if s.End > cur.End {
				cur.End = s.End
			}
			// Prefer the type of the longest contributing span; ties keep cur.
			sLen := s.End - s.Start
			if sLen > curLen {
				cur.Type = s.Type
				curLen = sLen
			}
			continue
		}
		// Disjoint: flush the accumulated span.
		result = append(result, cur)
		cur = s
		curLen = cur.End - cur.Start
	}
	result = append(result, cur)
	return result
}

// functionNamePattern is the shared charset for every function/tool name
// that appears in a request: 1 to 128 characters drawn from letters, digits,
// underscore, period, plus, and hyphen. This mirrors the charset the
// provider adapters already enforce on tool/function identifiers (see
// anthropicToolIDRe in internal/proxy/anthropic.go), bounded to a maximum
// length so a name cannot be used to smuggle an arbitrarily long string
// through this policy. It is applied wherever a function/tool name appears
// in the request: tools[].function.name, tool_choice.function.name,
// messages[].tool_calls[].function.name, messages[].function_call.name, and
// the legacy top-level functions[].name and function_call.name.
var functionNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.+\-]{1,128}$`)

// validateFunctionName applies the shared function-name policy to raw, which
// must decode as a JSON string. The name is validated against
// functionNamePattern and then run through detect: because a declared
// function/tool name and its later selection (by tool_choice or a model's
// tool call) must stay byte-identical, a name is never pseudonymized — if it
// matches functionNamePattern but detect finds PII in it anyway, or if raw is
// not a JSON string at all, the request is rejected fail-closed rather than
// silently forwarding or rewriting the name.
func validateFunctionName(raw jsonx.RawMessage, fns scanFns) error {
	name, ok := decodeString(raw)
	if !ok {
		return errors.New("pii: request body could not be processed for anonymization")
	}
	if !functionNamePattern.MatchString(name) {
		return errors.New("pii: request body could not be processed for anonymization")
	}
	matched, err := fns.key(name)
	if err != nil {
		return errors.New("pii: request body could not be processed for anonymization")
	}
	if matched {
		return errors.New("pii: request body could not be processed for anonymization")
	}
	return nil
}

// maxLogitBiasKeyDigits is the maximum length of a logit_bias object key
// that isLogitBiasTokenIDKey accepts as a token ID. Tokenizer vocabularies
// are well below 10 million entries (7 digits), so a legitimate token ID
// never needs more than maxLogitBiasKeyDigits digits. Longer digit strings
// could carry a card number, phone number, or similar unscanned free-text
// value smuggled through a structurally-exempt field, so they are rejected
// fail-closed rather than treated as a token ID.
const maxLogitBiasKeyDigits = 7

// isLogitBiasTokenIDKey reports whether s is a valid logit_bias object key:
// 1 to maxLogitBiasKeyDigits ASCII digit characters ('0'-'9'), with no other
// characters allowed. It is used to validate logit_bias object keys, which
// must be token IDs (numeric strings within the tokenizer's vocabulary
// range) for the field to be exempt from scanning.
func isLogitBiasTokenIDKey(s string) bool {
	if len(s) == 0 || len(s) > maxLogitBiasKeyDigits {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// isJSONNumberLiteral reports whether raw is a JSON number literal — not a
// string, boolean, null, object, or array. It is used to validate
// logit_bias object values, which must be bias numbers for the field to be
// exempt from scanning.
func isJSONNumberLiteral(raw jsonx.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	switch raw[0] {
	case '"', '{', '[', 't', 'f', 'n':
		return false
	}
	var n float64
	return jsonx.Unmarshal(raw, &n) == nil
}

// scanTextOrTexts anonymizes a value that is a string or an array of strings.
// Each string is scanned on its own. It returns the rewritten value and whether
// anything changed, and an error for every other shape.
func scanTextOrTexts(raw jsonx.RawMessage, detect func(string) (string, bool, error)) (jsonx.RawMessage, bool, error) {
	if text, ok := decodeString(raw); ok {
		return scanText(raw, text, detect)
	}
	if !isArray(raw) {
		return nil, false, errNotScannable
	}
	return rewriteArray(raw, func(element jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
		text, ok := decodeString(element)
		if !ok {
			return nil, false, errNotScannable
		}
		return scanText(element, text, detect)
	})
}

// scanText anonymizes text, which raw encodes, and returns raw itself when
// nothing was replaced.
func scanText(raw jsonx.RawMessage, text string, detect func(string) (string, bool, error)) (jsonx.RawMessage, bool, error) {
	replaced, did, err := detect(text)
	if err != nil {
		return nil, false, err
	}
	if !did {
		return raw, false, nil
	}
	out, err := jsonx.Marshal(replaced)
	if err != nil {
		return nil, false, err
	}
	return out, true, nil
}

// maxScanDepth is the maximum recursion depth for scanStringLeavesDepth. A tools[].function.parameters JSON Schema is unlikely to
// exceed a handful of nesting levels; 128 is a generous upper bound that still
// prevents a malicious or pathologically nested document from causing a
// goroutine stack overflow.
const maxScanDepth = 128

// scanStringLeaves recursively traverses a JSON value encoded as RawMessage
// and applies detect to every string leaf it finds. Object keys are never
// modified; only string values are scanned. Arrays of non-strings are
// traversed recursively but non-string leaves are left untouched.
//
// This is used to scan tools[].function.parameters, which is a JSON Schema
// object that may contain PII in string-valued fields (description, default,
// enum strings, title, etc.) while its structure (object shape, key names)
// must be preserved exactly.
//
// Recursion is bounded by maxScanDepth. A body whose parameters object is
// nested beyond that limit is rejected (fail-closed) rather than traversed.
//
// Returns the (possibly modified) RawMessage, a bool indicating whether any
// replacement was made, and any error from detect or re-serialization.
func scanStringLeaves(raw jsonx.RawMessage, fns scanFns) (jsonx.RawMessage, bool, error) {
	return scanStringLeavesDepth(raw, fns, 0)
}

// scanStringLeavesDepth is the depth-bounded implementation of scanStringLeaves.
// depth is the current recursion depth; the initial caller passes 0.
func scanStringLeavesDepth(raw jsonx.RawMessage, fns scanFns, depth int) (jsonx.RawMessage, bool, error) {
	if depth > maxScanDepth {
		return nil, false, errors.New("pii: parameters schema exceeds maximum nesting depth")
	}

	// Try string first. null reads as the empty string.
	if text, ok := decodeString(raw); ok {
		return scanText(raw, text, fns.text)
	}

	// Try object: scan each key and each value recursively.
	//
	// Key scanning: object keys in a JSON Schema (tools[].function.parameters)
	// are structural identifiers. Pseudonymizing a key would corrupt the schema
	// (the upstream model expects the original field names). Therefore, if any
	// key matches a PII pattern we fail-closed rather than forwarding unscanned
	// or corrupted content.
	//
	// The members are sorted by name, so that nested traversal order is
	// deterministic across runs, see the identical rationale on the top-level
	// unknown-field scan loop in anonymizeWithDetectors.
	if obj, ok := asObject(raw); ok {
		objTouched := false
		for i := range obj.members {
			// Scan the key for PII. If the key contains PII, fail-closed:
			// rewriting a structural key would corrupt the schema.
			keyHasPII, err := fns.fieldName(string(obj.name(i)))
			if err != nil {
				return nil, false, err
			}
			if keyHasPII {
				return nil, false, errors.New("pii: parameters schema contains PII in an object key")
			}
			scanned, did, err := scanStringLeavesDepth(obj.value(i), fns, depth+1)
			if err != nil {
				return nil, false, err
			}
			if did {
				obj.replace(i, scanned)
				objTouched = true
			}
		}
		if !objTouched {
			return raw, false, nil
		}
		newJSON, err := obj.encode()
		if err != nil {
			return nil, false, err
		}
		return newJSON, true, nil
	}

	// Try array: scan each element recursively.
	if isArray(raw) {
		return rewriteArray(raw, func(elem jsonx.RawMessage) (jsonx.RawMessage, bool, error) {
			return scanStringLeavesDepth(elem, fns, depth+1)
		})
	}

	// Scalar (number, bool): leave unchanged.
	return raw, false, nil
}

// messageHandledKeys are the chat message keys with their own handling in
// anonymizeWithDetectors or that are structural: role and tool_call_id are
// identifiers that must reach the upstream unchanged.
var messageHandledKeys = map[string]bool{
	"role": true, "tool_call_id": true, "name": true, "content": true,
	"function_call": true, "tool_calls": true,
}

// toolCallHandledKeys are the tool call keys with their own handling.
var toolCallHandledKeys = map[string]bool{"id": true, "type": true, "function": true, "custom": true}

// scanRemainingFields scans every key of obj that is not in handled with
// scanStringLeaves and reports whether anything changed. Keys are visited in
// sorted order, so the result is deterministic.
func scanRemainingFields(obj *jsonObject, handled map[string]bool, fns scanFns) (bool, error) {
	changed := false
	for i := range obj.members {
		k := string(obj.name(i))
		if handled[k] {
			continue
		}
		// The key itself cannot be rewritten: a hit rejects the request.
		keyHit, err := fns.fieldName(k)
		if err != nil {
			return false, err
		}
		if keyHit {
			return false, errors.New("pii: object key contains PII")
		}
		scanned, did, err := scanStringLeaves(obj.value(i), fns)
		if err != nil {
			return false, err
		}
		if did {
			obj.replace(i, scanned)
			changed = true
		}
	}
	return changed, nil
}

// scanCustomToolCall scans the parts of one chat tool call that the function
// call handling does not: the custom tool payload (name under the function
// name policy, input as text) and any other key. It reports whether call
// changed.
func scanCustomToolCall(call *jsonObject, fns scanFns) (bool, error) {
	changed := false
	if rawCustom, ok := call.get("custom"); ok && !isNull(rawCustom) {
		custom, ok := asObject(rawCustom)
		if !ok {
			return false, errors.New("pii: custom tool call is not an object")
		}
		if err := checkNameMember(custom, fns); err != nil {
			return false, err
		}
		inputChanged, err := scanStringMember(custom, "input", fns)
		if err != nil {
			return false, err
		}
		did, err := scanRemainingFields(custom, map[string]bool{"name": true, "input": true}, fns)
		if err != nil {
			return false, err
		}
		if inputChanged || did {
			newCustom, err := custom.encode()
			if err != nil {
				return false, err
			}
			call.set("custom", newCustom)
			changed = true
		}
	}
	did, err := scanRemainingFields(call, toolCallHandledKeys, fns)
	if err != nil {
		return false, err
	}
	return changed || did, nil
}

// scanFns are the scanners the request walkers share. text finds and replaces
// PII in a string value. key checks an object key or a function name, which
// cannot be rewritten: it reports whether any detector found something in it.
// For keys the model detector reports only what it found in the key itself,
// never a name propagated from other texts.
type scanFns struct {
	text func(string) (string, bool, error)
	key  func(string) (bool, error)
	// refused records the field names that fieldName finds PII in.
	refused *refusedName
}

// fieldName is key for the name of a field, which it records when refused.
func (f scanFns) fieldName(k string) (bool, error) {
	hit, err := f.key(k)
	if hit {
		f.refused.record(k)
	}
	return hit, err
}

// keyFinder is implemented by detectors that treat object keys differently
// from values (the model detector: no propagated names, no rewrite-only
// rules). Other detectors find in a key what they find in any text.
type keyFinder interface {
	// FindKey returns the spans found in the key text itself.
	FindKey(text string) ([]Span, error)
}

// newScanFns returns the scanners for one request.
func newScanFns(detectors []Detector, replace func(typ, value string) (string, error), refused *refusedName) scanFns {
	return scanFns{
		refused: refused,
		text:    newDetectFunc(detectors, replace),
		key: func(k string) (bool, error) {
			views, err := textViews(k)
			if err != nil {
				return false, err
			}
			for _, d := range detectors {
				find, first := d.Find, 0
				if kf, ok := d.(keyFinder); ok {
					find = kf.FindKey
				}
				if _, only := d.(decodedOnly); only {
					first = len(views) - 1
				}
				for _, view := range views[first:] {
					found, err := find(view.text)
					if err != nil {
						return false, err
					}
					if len(found) > 0 {
						return true, nil
					}
				}
			}
			return false, nil
		},
	}
}
