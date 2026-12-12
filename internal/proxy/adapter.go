package proxy

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
)

// errStreamTransformAborted is returned by TransformStreamLine when the
// adapter detects a protocol violation that requires the stream to be torn
// down fail-closed. It carries no content or caller values; the handler
// converts it into a content-free SSE error event for the client.
var errStreamTransformAborted = errors.New("stream transform aborted")

// clientRequestError is returned by an Adapter's TransformRequest when the
// request itself — not an internal adapter bug — is invalid in a way the
// client can fix, and the message is safe to return verbatim: msg is always
// a fixed string literal supplied by the adapter, never built from
// caller-supplied content. buildUpstreamRequest (handler.go) uses errors.As
// to detect this type and, when found, sends msg to the client as the 400
// response body instead of the generic "failed to transform request for
// provider" message used for every other TransformRequest error.
type clientRequestError struct {
	msg string
}

// Error returns the static, caller-content-free message.
func (e *clientRequestError) Error() string {
	return e.msg
}

// newClientRequestError wraps a fixed message string as a client-safe
// TransformRequest error. Callers must only pass string literals (or
// constants built from them) — never a value derived from request content —
// so that the message can always be sent to the client unfiltered.
func newClientRequestError(msg string) error {
	return &clientRequestError{msg: msg}
}

// forwardedPseudonymRe matches the canonical PII pseudonym shape produced by
// the PII pipeline: PII_ followed by exactly 2 alphanumeric characters, then
// _, then exactly 24 lowercase hex characters. This is an intentional local
// copy of the pii package's canonicalPseudonymRe; importing that unexported
// symbol would create a cross-package dependency from the hot proxy path into
// the PII pipeline.
var forwardedPseudonymRe = regexp.MustCompile(`PII_[A-Za-z0-9]{2}_[0-9a-f]{24}`)

// forwardedPseudonymMarker is the fixed 4-byte prefix shared by every PII
// pseudonym. Its presence as a substring in any forwarded field value is
// sufficient to reject the value fail-closed.
const forwardedPseudonymMarker = "PII_"

// isForwardedPseudonym reports whether s could carry a PII pseudonym: either
// it contains the pseudonym marker as a substring, or it matches the canonical
// pseudonym shape. Either condition is sufficient to trigger fail-closed
// rejection on the non-streaming response path.
//
// WHY this check exists: on the non-streaming response path the PII layer's
// filter.Restore performs a global string replacement over the entire response
// body. Tool-call id and function name fields are not field-aware-restored;
// they are replaced as plain substrings. If a malicious or compromised upstream
// returns a function name or tool id that happens to match a pseudonym in the
// current request's reverse map, Restore would substitute the real PII value
// into that field and the client would receive PII in tool_calls[].id or
// tool_calls[].function.name. Rejecting pseudonym-shaped values fail-closed
// prevents this substitution from reaching the client.
func isForwardedPseudonym(s string) bool {
	return strings.Contains(s, forwardedPseudonymMarker) || forwardedPseudonymRe.MatchString(s)
}

// UsageInfo holds token counts extracted from a completed upstream response.
// For non-streaming responses the counts come from the response JSON; for
// streaming responses they are accumulated by the adapter during
// TransformStreamLine calls.
//
// PromptTokens always means ALL prompt tokens, inclusive of any cached ones,
// for every provider — this is the one normalized meaning the proxy exposes
// regardless of how the upstream itself counts. Providers do not agree on
// how cached tokens relate to their own prompt-token total, and adapters are
// responsible for reconciling that before returning UsageInfo:
//
//   - OpenAI: usage.prompt_tokens_details.cached_tokens is already a SUBSET
//     of prompt_tokens. PromptTokens is used as reported; CachedReadTokens is
//     the subset within it.
//   - Gemini: usageMetadata.cachedContentTokenCount is likewise a SUBSET of
//     promptTokenCount. Same handling as OpenAI.
//   - Anthropic: cache_read_input_tokens and cache_creation_input_tokens are
//     reported IN ADDITION TO input_tokens (not a subset). The Anthropic
//     adapter adds both into PromptTokens (and TotalTokens) so that
//     PromptTokens carries the same all-inclusive meaning as every other
//     provider; CachedReadTokens and CacheWriteTokens still report the
//     individual buckets for pricing.
//   - Bedrock: Converse inputTokens counts only the non-cached input;
//     cacheReadInputTokens and cacheWriteInputTokens are reported in addition.
//     The Bedrock adapter sums all three into PromptTokens, like Anthropic.
type UsageInfo struct {
	// PromptTokens is the number of input tokens consumed, inclusive of any
	// cached-read or cache-write tokens. See the type-level doc for the
	// per-provider reconciliation this field represents.
	PromptTokens int
	// CompletionTokens is the number of output tokens produced.
	CompletionTokens int
	// TotalTokens is the sum of prompt and completion tokens.
	TotalTokens int
	// CachedReadTokens is the subset of PromptTokens that were served from an
	// upstream prompt cache rather than freshly processed. Billed below the
	// normal input rate. Zero when the provider reports no cache read or the
	// adapter cannot extract it.
	CachedReadTokens int
	// CacheWriteTokens is the subset of PromptTokens that were written to an
	// upstream prompt cache (Anthropic's cache_creation_input_tokens). Billed
	// above the normal input rate. Always zero for providers without a
	// cache-write concept (OpenAI, Gemini).
	CacheWriteTokens int
	// TotalOnly is true when the upstream usage object carried a positive
	// total_tokens but omitted both prompt_tokens and completion_tokens (as
	// opposed to reporting them as explicit zeros). Set by the OpenAI-format
	// usage parsers only; it does not affect cost or token accounting except
	// through normalizeRerankScoreUsage.
	TotalOnly bool
}

// Adapter transforms requests and responses between the client's OpenAI-compatible
// format and a provider's native API format. Every method must be safe for
// concurrent use. GetAdapter returns a new instance per call, so stateful
// adapters (e.g. AnthropicAdapter tracking a stream message ID) are safe.
type Adapter interface {
	// TransformRequest rewrites an OpenAI-format request body into the form
	// expected by the upstream provider. The model argument supplies provider-
	// specific configuration (e.g. deployment name for Azure).
	TransformRequest(body []byte, model Model) ([]byte, error)

	// TransformURL builds the full upstream URL from a base URL, the
	// upstreamPath (e.g. "chat/completions"), and model metadata.
	TransformURL(baseURL string, upstreamPath string, model Model) string

	// SetHeaders mutates req's headers to match the upstream provider's auth
	// scheme. It must remove the Authorization header when the provider uses a
	// different header (e.g. x-api-key for Anthropic, api-key for Azure).
	SetHeaders(req *http.Request, model Model)

	// TransformResponse rewrites a complete (non-streaming) upstream response
	// body into OpenAI format.
	TransformResponse(body []byte) ([]byte, error)

	// TransformStreamLine processes a single line from an upstream SSE stream.
	// It returns zero or more OpenAI-shaped SSE output lines and an error:
	//
	//   - (lines, nil): emit the returned lines to the client. A nil or empty
	//     slice means the upstream line is silently dropped (e.g. a Anthropic
	//     ping or SSE event-type line that has no OpenAI equivalent).
	//   - (nil, err): the stream must be aborted fail-closed. The error is a
	//     sentinel (errStreamTransformAborted) that carries no content or PII;
	//     it signals that the upstream produced a malformed or protocol-violating
	//     line that cannot be safely forwarded. The handler tears the stream down
	//     and emits a content-free error event to the client.
	//
	// A single-line result is the common case (one upstream line → one output
	// line). Multiple output lines arise when a single upstream line must produce
	// more than one downstream SSE event (e.g. a Gemini chunk that contains both
	// text content and a functionCall part).
	TransformStreamLine(line []byte) ([][]byte, error)

	// StreamUsage returns the token counts accumulated during streaming.
	// It is only meaningful after all TransformStreamLine calls have completed.
	// Adapters that cannot extract usage from the stream return a zero UsageInfo.
	StreamUsage() UsageInfo
}

// binaryStreamAdapter is implemented by adapters whose upstream streams in a
// non-SSE wire format. The handler recognises the stream by content type and
// wraps the response body so the line scanner sees "data: ...\n\n" SSE lines.
type binaryStreamAdapter interface {
	// StreamContentType returns the lower-case media type of the upstream
	// stream, matched as a prefix of the response Content-Type.
	StreamContentType() string
	// WrapStreamBody returns a reader that decodes the upstream wire format
	// into SSE lines. Closing the returned reader closes body.
	WrapStreamBody(body io.ReadCloser) io.ReadCloser
}

// usageAnomalyReporter is implemented by adapters that can tell when the
// upstream reported zero input tokens for a completed call.
type usageAnomalyReporter interface {
	// ZeroInputUsageReported reports whether a completed upstream call reported
	// zero input tokens (including cache buckets). present is false when the
	// upstream sent no usage block at all.
	ZeroInputUsageReported() (zero bool, present bool)
}

// upstreamErrorMapper is implemented by adapters whose upstream non-2xx
// bodies are not OpenAI or apierror shaped. The handler replaces such a body
// with the proxy's error envelope but keeps the upstream status code.
type upstreamErrorMapper interface {
	// MapUpstreamError returns the client-facing error code and message for an
	// upstream error response. The message is client-facing only and must
	// never be logged.
	MapUpstreamError(statusCode int, header http.Header, body []byte) (code, message string)
}

// GetAdapter returns the Adapter for the named provider, or nil for providers
// that speak the OpenAI wire format natively (passthrough). A fresh instance
// is returned on every call so that stateful streaming adapters (e.g.
// AnthropicAdapter) do not share state across concurrent requests.
func GetAdapter(provider string) Adapter {
	switch provider {
	case "anthropic":
		return &AnthropicAdapter{}
	case "azure":
		return &AzureAdapter{}
	case "gemini", "vertex":
		return &GeminiAdapter{}
	case "bedrock":
		return &BedrockAdapter{}
	default:
		return nil
	}
}

// transformErrCategory maps a TransformRequest or TransformResponse error to a
// fixed, content-free category that is safe to log. Adapter errors may wrap
// JSON-library or upstream errors whose text can contain payload bytes, so
// err.Error() is never logged directly.
func transformErrCategory(err error) string {
	var clientErr *clientRequestError
	if errors.As(err, &clientErr) {
		return clientErr.Error()
	}
	return "transform_failed"
}

// ioErrCategory maps a body read or stream scan error to a fixed, content-free
// category that is safe to log. The error text itself is never used.
func ioErrCategory(err error) string {
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, bufio.ErrTooLong):
		return "size_limit"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	}
	return "read_failed"
}
