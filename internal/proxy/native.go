package proxy

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/pii"
)

// apiFormat identifies the wire format of a proxied endpoint. It is derived
// once from the request path and decides whether a request is translated by a
// provider adapter (chat) or forwarded natively (messages, responses).
type apiFormat int

const (
	// formatOther covers every endpoint that is neither chat nor native, such as
	// embeddings, models, rerank, score, images and audio.
	formatOther apiFormat = iota
	// formatChat covers the OpenAI chat/completions and completions endpoints.
	formatChat
	// formatMessages covers the Anthropic Messages endpoints (messages and
	// messages/count_tokens), forwarded natively to Anthropic.
	formatMessages
	// formatResponses covers the OpenAI Responses endpoint, forwarded natively to
	// OpenAI-compatible providers.
	formatResponses
)

// messagesCountTokensPath is the upstream path of the Anthropic token counting
// endpoint. It carries no generation and produces no usage event.
const messagesCountTokensPath = "messages/count_tokens"

// formatForPath derives the apiFormat from a cleaned upstream path (the request
// path without the /v1/ prefix).
func formatForPath(upstreamPath string) apiFormat {
	switch upstreamPath {
	case "chat/completions", "completions":
		return formatChat
	case "messages", messagesCountTokensPath:
		return formatMessages
	case "responses":
		return formatResponses
	}
	return formatOther
}

// native reports whether f is forwarded without adapter translation.
func (f apiFormat) native() bool {
	return f == formatMessages || f == formatResponses
}

// isUnsupportedNativeSubpath reports whether upstreamPath addresses a
// sub-resource of a native endpoint that VoidLLM does not proxy (for example
// GET or DELETE /v1/responses/{id}).
func isUnsupportedNativeSubpath(upstreamPath string) bool {
	return strings.HasPrefix(upstreamPath, "responses/") ||
		(strings.HasPrefix(upstreamPath, "messages/") && upstreamPath != messagesCountTokensPath)
}

// providerSupportsFormat reports whether a deployment with the given provider
// can serve format. Non-native formats are always supported here; their
// per-provider handling lives in the adapters.
func providerSupportsFormat(providerName string, f apiFormat) bool {
	switch f {
	case formatMessages:
		return providerName == "anthropic"
	case formatResponses:
		switch providerName {
		case "openai", "custom", "vllm", "ollama":
			return true
		}
		return false
	}
	return true
}

// errNativeIncompatible is returned by buildUpstreamRequest when a native
// endpoint is requested for a deployment whose provider cannot serve it. No
// response has been written; tryModel skips the deployment.
var errNativeIncompatible = errors.New("endpoint not supported for provider")

// errEndpointUnsupported is returned by buildUpstreamRequest when a translating
// adapter (Anthropic, Gemini, Vertex, Bedrock) is asked for an endpoint it
// cannot translate. No response has been written; tryModel skips the
// deployment so a fallback to a capable model still works.
var errEndpointUnsupported = errors.New("endpoint not supported by adapter")

// providerServesPath reports whether a deployment with the given provider can
// serve the non-native endpoint upstreamPath. Anthropic, Gemini, Vertex and
// Bedrock adapters only translate chat completions; every other provider
// (OpenAI-compatible passthrough, Azure) accepts the path as-is.
func providerServesPath(providerName, upstreamPath string) bool {
	switch providerName {
	case "anthropic", "gemini", "vertex", "bedrock":
		return upstreamPath == "chat/completions"
	}
	return true
}

// endpointUsableModel narrows m to the deployments that can serve the endpoint
// upstreamPath of format f. Native formats follow nativeUsableModel. For other
// formats, deployments whose adapter cannot translate upstreamPath are dropped
// (see providerServesPath); when none remain the reason is
// nativeProviderBlocked and m is returned unchanged. The returned model is a
// copy; the registry's own state is never modified.
func (p *ProxyHandler) endpointUsableModel(m Model, f apiFormat, upstreamPath string) (Model, nativeBlock) {
	if f.native() {
		return p.nativeUsableModel(m, f)
	}
	if p.Router == nil || len(m.Deployments) == 0 {
		if providerServesPath(m.Provider, upstreamPath) {
			return m, nativeUsable
		}
		return m, nativeProviderBlocked
	}
	// Fast path: when every deployment can serve the endpoint, the original
	// slice is passed on untouched (no copy on the chat hot path).
	all := true
	for _, d := range m.Deployments {
		if !providerServesPath(d.Provider, upstreamPath) {
			all = false
			break
		}
	}
	if all {
		return m, nativeUsable
	}
	kept := make([]Deployment, 0, len(m.Deployments))
	for _, d := range m.Deployments {
		if providerServesPath(d.Provider, upstreamPath) {
			kept = append(kept, d)
		}
	}
	if len(kept) == 0 {
		return m, nativeProviderBlocked
	}
	m.Deployments = kept
	m.RoutingClass = "non-chat"
	return m, nativeUsable
}

// fallbackServes reports whether the fallback chain behind m reaches a model
// that can serve the endpoint, using the same skip, access and depth rules as
// the request loop: incompatible hops are skipped without consuming depth, a
// target denied to keyInfo ends the chain, and no hop is possible when
// maxDepth is zero.
func (p *ProxyHandler) fallbackServes(m Model, f apiFormat, upstreamPath string, keyInfo *auth.KeyInfo, maxDepth int) bool {
	if maxDepth <= 0 {
		return false
	}
	visited := map[string]bool{m.Name: true}
	next, ok := p.nextFallback(m.Name, visited, f, upstreamPath, keyInfo)
	if !ok {
		return false
	}
	if p.AccessCache != nil && keyInfo != nil && !p.AccessCache.Check(keyInfo.OrgID, keyInfo.TeamID, keyInfo.ID, next.ConcreteID(), next.Name) {
		return false
	}
	return true
}

// nativeBlock explains why a model cannot serve a native endpoint.
type nativeBlock int

const (
	// nativeUsable means the model has at least one deployment that can serve the
	// native endpoint.
	nativeUsable nativeBlock = iota
	// nativeProviderBlocked means no deployment has a compatible provider.
	nativeProviderBlocked
)

// piiAppliesTo reports whether PII anonymization must be applied for the given
// deployment, assuming the PII engine is active. The decision follows this
// priority order:
//
//  1. dep.PIIFilter != nil  -> use *dep.PIIFilter (explicit per-deployment)
//  2. m.PIIFilter != nil    -> use *m.PIIFilter (explicit per-model)
//  3. default               -> anonymize when the destination is NOT private
//
// An explicit pii_filter: true on a private destination forces anonymization;
// an explicit pii_filter: false on a public destination suppresses it.
func piiAppliesTo(dep Deployment, m Model) bool {
	if dep.PIIFilter != nil {
		return *dep.PIIFilter
	}
	if m.PIIFilter != nil {
		return *m.PIIFilter
	}
	return !dep.destPrivate
}

// nativeUsableModel narrows m to the deployments that can serve the native
// endpoint f: deployments with an incompatible provider are dropped. PII
// anonymization does not take part in this decision, because native requests
// are pseudonymized per hop like chat requests (see pickBody in Handle). The
// returned model is a copy; the registry's own state is never modified. When
// nothing is usable the model is returned unchanged.
func (p *ProxyHandler) nativeUsableModel(m Model, f apiFormat) (Model, nativeBlock) {
	if p.Router == nil || len(m.Deployments) == 0 {
		// tryModel synthesizes one candidate from the model's own fields here.
		if !providerSupportsFormat(m.Provider, f) {
			return m, nativeProviderBlocked
		}
		return m, nativeUsable
	}

	kept := make([]Deployment, 0, len(m.Deployments))
	for _, d := range m.Deployments {
		if providerSupportsFormat(d.Provider, f) {
			kept = append(kept, d)
		}
	}
	if len(kept) == 0 {
		return m, nativeProviderBlocked
	}
	if len(kept) < len(m.Deployments) {
		m.RoutingClass = "native-" + strconv.Itoa(int(f))
	}
	m.Deployments = kept
	return m, nativeUsable
}

// nextFallback returns the next fallback model for currentName. Fallback
// targets without a deployment that can serve the endpoint are skipped (and
// marked visited) rather than ending the chain, and the returned model is
// narrowed to its usable deployments. Access is checked before skipping: a
// target denied to keyInfo is returned as-is so the chain stops there.
func (p *ProxyHandler) nextFallback(currentName string, visited map[string]bool, f apiFormat, upstreamPath string, keyInfo *auth.KeyInfo) (Model, bool) {
	for {
		next, ok := p.Registry.FallbackFor(currentName, visited)
		if !ok {
			return Model{}, false
		}
		// A target the key may not use ends the chain exactly like in the chat
		// loop: it is returned unchanged so the caller's access check stops
		// there. Only provider-incompatible targets the key may use are skipped.
		if p.AccessCache != nil && keyInfo != nil && !p.AccessCache.Check(keyInfo.OrgID, keyInfo.TeamID, keyInfo.ID, next.ConcreteID(), next.Name) {
			return next, true
		}
		usable, block := p.endpointUsableModel(next, f, upstreamPath)
		if block == nativeUsable {
			return usable, true
		}
		visited[next.Name] = true
		currentName = next.Name
	}
}

// nativeUpstreamURL builds the upstream URL of a native endpoint. Anthropic
// Messages live under {base}/v1/; Responses under {base}/ like every other
// OpenAI-compatible endpoint.
func nativeUpstreamURL(baseURL, upstreamPath string, f apiFormat) string {
	base := strings.TrimRight(baseURL, "/")
	if f == formatMessages {
		return base + "/v1/" + upstreamPath
	}
	return base + "/" + upstreamPath
}

// writeFormatAbortEvent writes the content-free abort event matching the wire
// format of f and flushes. Chat and other formats use the OpenAI-shaped event
// of writeStreamAbortEvent. Messages streams get an Anthropic "error" event and
// Responses streams a Responses "error" event. code must be a static string
// constant. It returns whether the event was fully written and flushed.
func writeFormatAbortEvent(w *bufio.Writer, f apiFormat, code string) bool {
	var err error
	switch f {
	case formatMessages:
		_, err = w.WriteString("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"stream aborted\"}}\n\n")
	case formatResponses:
		// code is a static identifier made of lowercase letters and
		// underscores, so it needs no JSON escaping.
		_, err = w.WriteString("event: error\ndata: {\"type\":\"error\",\"code\":\"" + code + "\",\"message\":\"stream aborted\"}\n\n")
	default:
		return writeStreamAbortEvent(w, code)
	}
	if err != nil {
		return false
	}
	return w.Flush() == nil
}

// nativeDisconnectDrain bounds how long a native stream keeps being read after
// the client disconnected, so the usage reported with the terminal event is
// still captured.
const nativeDisconnectDrain = 30 * time.Second

// warnNoNativeUsage logs one metadata-only warning for a native response that
// completed successfully without any usage figures. It never carries content.
func (p *ProxyHandler) warnNoNativeUsage(model, requestID string, f apiFormat) {
	format := "messages"
	if f == formatResponses {
		format = "responses"
	}
	p.Log.LogAttrs(context.Background(), slog.LevelWarn, "native response completed without usage",
		slog.String("model", model),
		slog.String("request_id", requestID),
		slog.String("format", format),
	)
}

// hasStatefulResponsesParam reports whether a Responses request body uses a
// server-side state feature VoidLLM does not proxy: a non-null
// previous_response_id or conversation (which would let a request read another
// tenant's stored context) or background: true (an unbilled asynchronous job).
// A body that is not a JSON object is left to the upstream to reject.
func hasStatefulResponsesParam(body []byte) bool {
	var doc map[string]jsonx.RawMessage
	if jsonx.Unmarshal(body, &doc) != nil {
		return false
	}
	nonNull := func(key string) bool {
		raw, ok := doc[key]
		return ok && !isJSONNull(raw)
	}
	if nonNull("previous_response_id") || nonNull("conversation") {
		return true
	}
	var background bool
	if raw, ok := doc["background"]; ok && jsonx.Unmarshal(raw, &background) == nil && background {
		return true
	}
	return false
}

// defaultResponsesStore sets store:false on a Responses request body that does
// not carry a store field, so responses are not persisted upstream by default
// (privacy). A store value sent by the client, whatever it is, is kept. A body
// that is not a JSON object is returned unchanged.
func defaultResponsesStore(body []byte) []byte {
	var doc map[string]jsonx.RawMessage
	if jsonx.Unmarshal(body, &doc) != nil {
		return body
	}
	if _, ok := doc["store"]; ok {
		return body
	}
	doc["store"] = jsonx.RawMessage(`false`)
	out, err := jsonx.Marshal(doc)
	if err != nil {
		return body
	}
	return out
}

// nativePIIFormat maps a native apiFormat to the format of the PII package.
// It must only be called for native formats.
func nativePIIFormat(f apiFormat) pii.NativeFormat {
	if f == formatMessages {
		return pii.NativeMessages
	}
	return pii.NativeResponses
}

// anonymizeBody pseudonymizes a request body that uncheckableContent has
// read, without reading it for the same facts again, and logs a refusal over a
// field name.
func (p *ProxyHandler) anonymizeBody(c fiber.Ctx, f *pii.Filter, found pii.Inspection, body []byte) ([]byte, error) {
	out, err := f.AnonymizeInspected(c.Context(), found, body)
	var refused *pii.FieldNameError
	if errors.As(err, &refused) {
		// The name can be personal data itself, so only its place is logged.
		p.Log.LogAttrs(c.Context(), slog.LevelWarn, "pii: request refused",
			slog.String("reason", "a field name holds personal data"),
			slog.String("position", refused.Location()),
			slog.String("request_id", apierror.RequestIDFromCtx(c)),
		)
	}
	return out, err
}

// bodyShape returns how a request on upstreamPath of format f is read for
// content that cannot be anonymized.
func bodyShape(f apiFormat, upstreamPath string) pii.Shape {
	switch {
	case f == formatMessages:
		return pii.ShapeMessages
	case f == formatResponses:
		return pii.ShapeResponses
	case upstreamPath == "rerank" || upstreamPath == "score":
		return pii.ShapeScore
	}
	return pii.ShapeOpenAI
}

// hintFormat maps an apiFormat to the format of the system hint. The second
// result is false for endpoints that carry no system prompt.
func hintFormat(f apiFormat) (pii.HintFormat, bool) {
	switch f {
	case formatChat:
		return pii.HintChat, true
	case formatMessages:
		return pii.HintMessages, true
	case formatResponses:
		return pii.HintResponses, true
	}
	return 0, false
}

// withSystemHint adds the fixed PII system hint to an already anonymized body.
// The hint is an aid, not a protection: when the body has a shape it cannot be
// inserted into, the anonymized body is returned unchanged. Nothing about the
// body is logged.
func (p *ProxyHandler) withSystemHint(ctx context.Context, format apiFormat, anon []byte) []byte {
	hf, ok := hintFormat(format)
	if !ok {
		return anon
	}
	out, err := pii.AddSystemHint(hf, anon)
	if err != nil {
		p.Log.LogAttrs(ctx, slog.LevelDebug, "pii system hint not inserted")
		return anon
	}
	return out
}

// writeNativeLines writes the SSE lines produced by the native stream restorer
// and flushes after every event. A nil element is a blank event separator. It
// returns false when the client is gone.
func writeNativeLines(w *bufio.Writer, lines [][]byte) bool {
	for _, l := range lines {
		if _, err := w.Write(l); err != nil {
			return false
		}
		if err := w.WriteByte('\n'); err != nil {
			return false
		}
		if len(l) == 0 {
			if err := w.Flush(); err != nil {
				return false
			}
		}
	}
	return true
}

// writeFormatPIIAbortEvent writes the content-free event that ends a native
// stream the PII restorer refused to forward, in the wire format of f, and
// flushes. It returns whether the event was fully written.
func writeFormatPIIAbortEvent(w *bufio.Writer, f apiFormat) bool {
	var err error
	if f == formatMessages {
		_, err = w.WriteString("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"response withheld by PII policy\"}}\n\n")
	} else {
		_, err = w.WriteString("event: error\ndata: {\"type\":\"error\",\"code\":\"pii_restore_aborted\",\"message\":\"response withheld by PII policy\"}\n\n")
	}
	if err != nil {
		return false
	}
	return w.Flush() == nil
}
