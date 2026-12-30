package proxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v3"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/voidmind-io/voidllm/internal/apierror"
	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/awsauth"
	"github.com/voidmind-io/voidllm/internal/circuitbreaker"
	"github.com/voidmind-io/voidllm/internal/cooldown"
	"github.com/voidmind-io/voidllm/internal/jsonx"
	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/piipolicy"
	"github.com/voidmind-io/voidllm/internal/provider"
	"github.com/voidmind-io/voidllm/internal/ratelimit"
	"github.com/voidmind-io/voidllm/internal/recovery"
	"github.com/voidmind-io/voidllm/internal/shutdown"
	"github.com/voidmind-io/voidllm/internal/usage"
	"github.com/voidmind-io/voidllm/pkg/sanitize"
)

// DeploymentPicker selects an ordered list of deployment candidates for a model.
// router.Router implements this interface; the indirection avoids an import
// cycle between the proxy and router packages (router already imports proxy).
type DeploymentPicker interface {
	Pick(model Model) []Deployment
}

// ProxyHandler forwards OpenAI-compatible requests to upstream LLM providers.
// It resolves model names via the Registry, rewrites the Authorization header
// with the upstream API key, and streams responses without buffering.
type ProxyHandler struct {
	Registry          *Registry
	AccessCache       *ModelAccessCache        // in-memory model access control; nil disables access checks
	AliasCache        *AliasCache              // in-memory scoped alias resolution; nil disables alias lookup
	CircuitBreakers   *circuitbreaker.Registry // per-model circuit breaker registry; nil disables circuit breaking
	Cooldowns         *cooldown.Registry       // per-deployment rate-limit cooldown tracker; nil disables cooldown tracking
	Router            DeploymentPicker         // deployment selector; nil falls back to single-deployment behavior
	HTTPClient        *http.Client
	UsageLogger       *usage.Logger              // nil disables usage logging
	RateLimiter       ratelimit.Checker          // nil disables rate limiting
	TokenRate         ratelimit.TokenRateChecker // nil disables tokens-per-minute limits
	BudgetCounter     ratelimit.BudgetCounter    // nil disables token and cost budget enforcement
	License           *license.Holder            // gates cost budget enforcement at request time; nil disables it
	ShutdownState     *shutdown.State            // nil disables in-flight tracking and graceful drain
	Tracer            trace.Tracer               // nil disables distributed tracing
	AWSSigner         BedrockSigner              // signs bedrock models with bedrock_auth "iam"; nil makes them fail with 502
	Log               *slog.Logger
	MaxRequestBody    int           // maximum allowed request body size in bytes
	MaxResponseBody   int           // maximum allowed non-streaming response body size in bytes
	MaxStreamDuration time.Duration // maximum duration for a streaming response
	// FallbackMaxDepth is the maximum number of fallback hops allowed per
	// request. Zero or negative disables fallback chaining entirely.
	// Set from config.SettingsConfig.FallbackMaxDepth at startup.
	FallbackMaxDepth int
	// PIIEngine performs in-memory PII anonymization on outbound request
	// bodies and restores original values in responses. A nil value
	// disables PII anonymization entirely with zero overhead on the hot path.
	PIIEngine *pii.Engine
	// PIIPolicies resolves the effective PII policy of a request from its
	// key's org and team. With it set, requests are anonymized only where the
	// effective policy enables PII. Nil means PII applies to every request
	// whenever PIIEngine is set.
	PIIPolicies *PIIPolicyCache
	// PIISystemHint enables the fixed system prompt note that explains PII
	// placeholders to the model on every anonymizing hop. It has no effect
	// without PIIEngine.
	PIISystemHint bool
	// previewLimits bounds the PII preview per key, apart from the request
	// and token limits. The zero value is ready to use.
	previewLimits previewLimiter
	// PriceCatalog supplies list prices for requests served by pattern entries
	// that carry no explicit price. A nil value leaves such requests unpriced.
	PriceCatalog PriceCatalogSource
	priceMemo    priceMemo
}

// NewProxyHandler constructs a ProxyHandler with a pre-configured HTTP client.
// The client follows no redirects (SSRF prevention). Client.Timeout is not set
// because it would cancel streaming reads mid-flight; instead, transport-level
// timeouts cap the connection and header phases only.
func NewProxyHandler(registry *Registry, log *slog.Logger) *ProxyHandler {
	httpClient := &http.Client{
		// No Timeout here — Client.Timeout kills streaming reads mid-flight.
		// Use Transport-level timeouts instead.
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConnsPerHost:   100,
			IdleConnTimeout:       120 * time.Second,
			ResponseHeaderTimeout: 600 * time.Second, // wait up to 10min for upstream to start responding
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ForceAttemptHTTP2:     true, // enables HTTP/2 on custom Transport
			DisableCompression:    true, // prevents gzip-encoded SSE streams
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	return &ProxyHandler{
		Registry:   registry,
		HTTPClient: httpClient,
		Log:        log,
	}
}

// requestEnvelope extracts the fields from an incoming LLM API request that the
// proxy needs without fully parsing the body.
type requestEnvelope struct {
	Model  string `json:"model"`
	Stream bool   `json:"stream"`
}

// errResponseSent is a package-private sentinel returned by helper methods that
// have already written a complete error response to the Fiber context. Handle
// maps this sentinel to nil before returning so that Fiber treats the response
// as already sent. No other package ever sees this value.
var errResponseSent = errors.New("response sent")

// attachmentsNotAnonymizableMessage is the static client message returned when
// every candidate would anonymize a request that carries attachments.
const attachmentsNotAnonymizableMessage = "attachments cannot be sent while the PII filter is active for this model"

// errPIIAnonymizeFailed marks a deployment skipped because anonymization
// applies to it but the anonymizer rejected the request. Nothing was sent.
var errPIIAnonymizeFailed = errors.New("pii anonymization failed")

// errPIIDetectorUnavailable marks a deployment skipped because anonymization
// applies to it and the model based PII detector could not check the request.
// Nothing was sent.
var errPIIDetectorUnavailable = errors.New("pii detector unavailable")

// piiDetectorUnavailableMessage is the static client message for
// errPIIDetectorUnavailable.
const piiDetectorUnavailableMessage = "PII detection is temporarily unavailable"

// errPIIDetectorLicense is errPIIDetectorUnavailable for a model detector that
// lacks a license.
var errPIIDetectorLicense = fmt.Errorf("%w: license required", errPIIDetectorUnavailable)

// piiDetectorLicenseMessage is the static client message for
// errPIIDetectorLicense.
const piiDetectorLicenseMessage = "PII detection requires an Enterprise license"

// errPIIUnsupported marks a deployment skipped because anonymization applies
// to it and the request uses a feature that cannot work with it (context
// compaction). Nothing was sent.
var errPIIUnsupported = errors.New("request feature unsupported with pii anonymization")

// piiUnsupportedMessage is the static client message for errPIIUnsupported.
const piiUnsupportedMessage = "context compaction is not supported while the PII filter is active for this model"

// anonymizeRefusal returns the outcome of a hop whose body the anonymizer did
// not produce, or nil when err is nil.
func anonymizeRefusal(err error) error {
	var fieldName *pii.FieldNameError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &fieldName):
		return errPIIFieldName
	case errors.Is(err, pii.ErrDetectorLicenseRequired):
		return errPIIDetectorLicense
	case errors.Is(err, pii.ErrDetectorUnavailable):
		return errPIIDetectorUnavailable
	case errors.Is(err, pii.ErrNativeUnsupported):
		return errPIIUnsupported
	case errors.Is(err, pii.ErrTokenInput):
		return errTokenInputNotAnonymizable
	}
	return errPIIAnonymizeFailed
}

// refusalAnswer is the response to a request PII anonymization keeps from
// every destination.
type refusalAnswer struct {
	status  int
	code    string
	message string
	// blocked reports whether the refusal counts as blocked by PII policy.
	blocked bool
}

// piiRefusal returns the answer for err. ok is false when err is not a PII
// outcome. The live route and the preview share it.
func piiRefusal(err error) (answer refusalAnswer, ok bool) {
	switch {
	case errors.Is(err, errPIIUnsupported):
		return refusalAnswer{fiber.StatusUnprocessableEntity, "pii_policy", piiUnsupportedMessage, true}, true
	case errors.Is(err, errPIIDetectorLicense):
		return refusalAnswer{fiber.StatusServiceUnavailable, "pii_detector_license_required", piiDetectorLicenseMessage, true}, true
	case errors.Is(err, errPIIDetectorUnavailable):
		return refusalAnswer{fiber.StatusServiceUnavailable, "pii_detector_unavailable", piiDetectorUnavailableMessage, true}, true
	case errors.Is(err, errPIIFieldName):
		return refusalAnswer{fiber.StatusUnprocessableEntity, "pii_policy", piiFieldNameMessage, true}, true
	case errors.Is(err, errPIIAnonymizeFailed):
		return refusalAnswer{fiber.StatusUnprocessableEntity, "pii_policy", "request rejected by PII policy", true}, true
	case errors.Is(err, errAttachmentsNotAnonymizable):
		return refusalAnswer{fiber.StatusBadRequest, "attachments_not_anonymizable", attachmentsNotAnonymizableMessage, false}, true
	case errors.Is(err, errTokenInputNotAnonymizable):
		return refusalAnswer{fiber.StatusBadRequest, "token_input_not_anonymizable", tokenInputNotAnonymizableMessage, true}, true
	}
	return refusalAnswer{}, false
}

// errPIIFieldName marks a deployment skipped because anonymization applies to
// it and a field name of the request holds personal data, which cannot be
// rewritten. Nothing was sent.
var errPIIFieldName = errors.New("pii in a field name")

// piiFieldNameMessage is the static client message for errPIIFieldName.
const piiFieldNameMessage = "request rejected by PII policy: a field name was refused"

// errUpstreamFailed records that an upstream answered a hop with a retryable
// failure whose response was discarded to continue the fallback chain.
var errUpstreamFailed = errors.New("upstream failed")

// routingErrRank orders the errors collected while walking candidates and
// fallbacks: a real upstream error is the most informative, then a PII policy
// outcome, then pure routing failures (unsupported endpoint), then nothing.
func routingErrRank(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errNativeIncompatible), errors.Is(err, errEndpointUnsupported),
		errors.Is(err, errBedrockCredentials):
		// Local failures: nothing was sent upstream.
		return 1
	case errors.Is(err, errAttachmentsNotAnonymizable), errors.Is(err, errTokenInputNotAnonymizable),
		errors.Is(err, errPIIAnonymizeFailed), errors.Is(err, errPIIFieldName), errors.Is(err, errPIIUnsupported),
		errors.Is(err, errPIIDetectorUnavailable):
		return 2
	}
	return 3
}

// dropBlockedDeployments removes from m.Deployments (on the caller's copy) the
// deployments for which blocked reports true and returns the remaining ones.
// A nil blocked keeps everything. When something was removed, m gets its own
// routing class so round-robin state is not shared with the unfiltered set.
func dropBlockedDeployments(m *Model, blocked func(Deployment) bool) []Deployment {
	if blocked == nil {
		return m.Deployments
	}
	kept := make([]Deployment, 0, len(m.Deployments))
	for _, d := range m.Deployments {
		if !blocked(d) {
			kept = append(kept, d)
		}
	}
	if len(kept) < len(m.Deployments) {
		m.RoutingClass += "#blocked"
		m.Deployments = kept
	}
	return kept
}

// excludesContent reports whether err says that a destination was left out
// because of what the request holds, not because of the destination's state.
func excludesContent(err error) bool {
	return errors.Is(err, errAttachmentsNotAnonymizable) || errors.Is(err, errTokenInputNotAnonymizable) ||
		errors.Is(err, errPIIAnonymizeFailed) || errors.Is(err, errPIIFieldName) || errors.Is(err, errPIIUnsupported)
}

// mergeRoutingErr returns the more informative of old and next. On equal rank
// the later error wins; a nil next never replaces anything.
func mergeRoutingErr(old, next error) error {
	if next != nil && routingErrRank(next) >= routingErrRank(old) {
		return next
	}
	return old
}

// errBedrockCredentials is returned by buildUpstreamRequest when a Bedrock IAM
// request could not be signed. No response has been written; tryModel treats it
// as an availability failure of the deployment. It carries no detail on purpose.
var errBedrockCredentials = errors.New("bedrock iam credentials unavailable")

// bedrockCredentialsMessage is the fixed client-facing message used when
// every candidate failed with errBedrockCredentials.
const bedrockCredentialsMessage = "Bedrock IAM credentials unavailable"

// BedrockSigner signs outbound Bedrock requests with AWS SigV4. body must be
// the exact bytes sent as the request body. roleARN may be empty.
// Implementations must not include credentials or SDK error text in returned
// errors.
type BedrockSigner interface {
	Sign(ctx context.Context, req *http.Request, body []byte, region, roleARN string) error
}

// defaultMaxRequestBody, defaultMaxResponseBody, and defaultMaxStreamDuration
// are the fallback limits used when ProxyHandler fields are zero (e.g. in
// tests that do not configure limits).
const (
	defaultMaxRequestBody    = 20 * 1024 * 1024  // 20 MB
	defaultMaxResponseBody   = 50 * 1024 * 1024  // 50 MB
	defaultMaxStreamDuration = 300 * time.Second // 5 minutes
)

// failoverDrainBudget bounds, in wall-clock time, how long tryModel will
// block draining a discarded 5xx/429 response body before giving up on
// connection reuse and moving on to the next candidate deployment.
//
// The byte cap (maxRespBody) alone does not bound a stalled upstream: an
// upstream that sends response headers and then never sends another body
// byte would block io.CopyN forever, and failover would never happen.
// Draining exists purely as a courtesy so the underlying TCP connection can
// be returned to the transport's pool for reuse — it has no effect on
// correctness of the failover decision itself. Giving up quickly and
// losing that connection (it gets closed instead of pooled) is strictly
// better than blocking failover on a stalled upstream, so this budget is
// kept short: two seconds is enough for a healthy, merely-slow upstream to
// finish flushing a small discarded body, while still failing over fast
// when the upstream is actually stuck.
const failoverDrainBudget = 2 * time.Second

// boundedDrainAndClose drains up to maxRespBody bytes from body, then closes
// it and cancels the upstream request context. It is used before every
// failover hop (both across candidate deployments within a model, in
// tryModel, and across models in the fallback chain, in Handle) so the
// underlying TCP connection can be returned to the transport's pool for
// reuse. The drain is a courtesy only — it has no effect on the failover
// decision itself, and any error it returns is discarded.
//
// The byte cap alone does not bound a stalled upstream: an upstream that
// sends response headers and then never sends another body byte would block
// io.CopyN forever, and failover would never happen. A wall-clock timer
// (failoverDrainBudget) cancels the upstream context to unblock the in-flight
// read; the timer is always stopped before this function returns, so no
// goroutine is left behind. The context cancellation this produces (like any
// other drain error, e.g. the normal io.EOF when the body is shorter than
// the cap) is ignored — this is a best-effort drain, not a read whose
// outcome affects the response.
func boundedDrainAndClose(body io.ReadCloser, cancel context.CancelFunc, maxRespBody int) {
	drainTimer := time.AfterFunc(failoverDrainBudget, cancel)
	// Discarded: best-effort drain only, see godoc above.
	_, _ = io.CopyN(io.Discard, body, int64(maxRespBody))
	drainTimer.Stop()
	// Discarded: closing an already-failed-over connection cannot fail in a
	// way that affects the caller.
	_ = body.Close()
	cancel()
}

// mergeStreamUsage combines the usage an adapter reported with the one the
// SSE extractor saw. When the adapter reports no prompt and completion counts
// the extractor's usage replaces it, but a larger positive total the adapter
// did report is kept, so a later result without usage never lowers it.
func mergeStreamUsage(adapter, extracted UsageInfo) UsageInfo {
	if adapter.PromptTokens != 0 || adapter.CompletionTokens != 0 {
		return adapter
	}
	if adapter.TotalTokens > extracted.TotalTokens {
		extracted.TotalTokens = adapter.TotalTokens
	}
	return extracted
}

// streamUsageExtractor observes OpenAI-format SSE lines and records the last
// usage object seen. Passthrough providers (vllm, custom) emit usage only on
// the final data chunk when stream_options.include_usage is set.
type streamUsageExtractor struct {
	lastUsage UsageInfo
}

// observe parses a single SSE line. Lines that are not JSON data lines or that
// carry no usage field are ignored without error.
func (s *streamUsageExtractor) observe(line []byte) {
	if !bytes.HasPrefix(line, []byte("data: {")) {
		return
	}
	data := line[len("data: "):]
	var chunk struct {
		Usage *struct {
			PromptTokens        *int              `json:"prompt_tokens"`
			CompletionTokens    *int              `json:"completion_tokens"`
			TotalTokens         int               `json:"total_tokens"`
			PromptTokensDetails *wireUsageDetails `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if jsonx.Unmarshal(data, &chunk) == nil && chunk.Usage != nil {
		ui := UsageInfo{
			PromptTokens:     derefInt(chunk.Usage.PromptTokens),
			CompletionTokens: derefInt(chunk.Usage.CompletionTokens),
			TotalTokens:      chunk.Usage.TotalTokens,
			TotalOnly:        chunk.Usage.PromptTokens == nil && chunk.Usage.CompletionTokens == nil && chunk.Usage.TotalTokens > 0,
		}
		if chunk.Usage.PromptTokensDetails != nil {
			ui.CachedReadTokens = chunk.Usage.PromptTokensDetails.CachedTokens
			ui.CacheWriteTokens = chunk.Usage.PromptTokensDetails.CacheCreationTokens
		}
		s.lastUsage = ui
	}
}

// Handle is the hot-path proxy handler. It resolves the requested model,
// rewrites the body with the canonical model name, forwards the request to
// the upstream provider, and streams or buffers the response back to the client.
func (p *ProxyHandler) Handle(c fiber.Ctx) error {
	startTime := time.Now()

	// Root span covers the full proxy lifecycle for this request. The span is
	// started before the drain check so that even rejected requests are visible
	// in traces. When Tracer is nil, all span operations below are no-ops via
	// the otel.GetTextMapPropagator() and trace.SpanFromContext() no-op impls.
	if p.Tracer != nil {
		ctx, span := p.Tracer.Start(c.Context(), "proxy.handle")
		// Not deferred directly: End would then see a panic and export its
		// value, which can carry request text.
		defer func() { span.End() }()
		c.SetContext(ctx)
	}

	// Reject new requests immediately during graceful drain so the load
	// balancer can route them elsewhere before in-flight requests finish.
	if p.ShutdownState != nil && p.ShutdownState.Draining() {
		return apierror.SendProxy(c, fiber.StatusServiceUnavailable,
			"service_unavailable", "server is shutting down")
	}

	upstreamPath := path.Clean(strings.TrimPrefix(c.Path(), "/v1/"))
	format := formatForPath(upstreamPath)

	// Sub-resources of native endpoints such as GET /v1/responses/{id} are not
	// proxied. They are rejected before any limit is charged or upstream is
	// contacted, whatever the method.
	if isUnsupportedNativeSubpath(upstreamPath) {
		return apierror.SendProxy(c, fiber.StatusBadRequest,
			"bad_request", "unsupported API endpoint")
	}

	// Method guard, checked before any limit is charged or upstream is
	// contacted. The model listing accepts GET and HEAD; every other /v1
	// endpoint accepts POST only, including HEAD and OPTIONS (a CORS preflight
	// is answered by the CORS middleware before this handler when one is
	// configured).
	if method := c.Method(); upstreamPath == "models" || strings.HasPrefix(upstreamPath, "models/") {
		if method != fiber.MethodGet && method != fiber.MethodHead {
			c.Set(fiber.HeaderAllow, "GET, HEAD")
			return apierror.SendProxy(c, fiber.StatusMethodNotAllowed,
				"method_not_allowed", "method not allowed")
		}
	} else if method != fiber.MethodPost {
		c.Set(fiber.HeaderAllow, fiber.MethodPost)
		return apierror.SendProxy(c, fiber.StatusMethodNotAllowed,
			"method_not_allowed", "method not allowed")
	}

	trackDone := p.initShutdownTracking()
	// The streaming path hands trackDone to the stream writer, which releases
	// it when the stream (and any native disconnect drain) has finished.
	// Every other path releases it here when Handle returns.
	streamOwnsTracking := false
	defer func() {
		if !streamOwnsTracking {
			trackDone()
		}
	}()

	maxReqBody, maxRespBody, maxStreamDur := p.resolveEffectiveLimits()

	body, envelope, err := p.readAndValidateBody(c, maxReqBody)
	if err != nil {
		if errors.Is(err, errResponseSent) {
			return nil
		}
		return err
	}

	if format == formatResponses && hasStatefulResponsesParam(body) {
		return apierror.SendProxy(c, fiber.StatusBadRequest, "unsupported_parameter",
			"previous_response_id, conversation and background are not supported")
	}

	keyInfo := auth.KeyInfoFromCtx(c)
	requestID := apierror.RequestIDFromCtx(c)

	if err := p.checkLimits(c, keyInfo); err != nil {
		if errors.Is(err, errResponseSent) {
			return nil
		}
		return err
	}

	model, err := p.resolveModel(c, keyInfo, envelope.Model)
	if err != nil {
		if errors.Is(err, errResponseSent) {
			return nil
		}
		return err
	}

	// Set tracing attributes only after successful model resolution so that the
	// raw, client-supplied model string (envelope.Model) never reaches the
	// tracing backend. A client that embeds PII in the model field would
	// otherwise persist that PII in spans — a Zero-Knowledge violation.
	// model.Name is the canonical, registry-validated name; model.Provider is
	// set by the registry loader and is never derived from client input.
	if p.Tracer != nil {
		trace.SpanFromContext(c.Context()).SetAttributes(
			attribute.String("model.canonical", model.Name),
			attribute.String("model.provider", model.Provider),
		)
	}

	// requestedModelName is the canonical name of the model originally requested
	// by the client (the concrete id for a pattern entry). It is preserved
	// across fallback hops so usage events can record both the originally
	// requested model and the one that actually served the request.
	requestedModelName := model.ConcreteID()

	// requestedEntryName is the registry entry of the requested model. Logs use
	// it instead of requestedModelName so a client-chosen id never reaches them.
	requestedEntryName := model.Name

	// Native endpoints are forwarded without adapter translation. Narrow the
	// model to the deployments that can serve the endpoint; a model with none
	// is a clean client error, never an upstream call.
	maxFallbackDepth := p.FallbackMaxDepth
	usable, block := p.endpointUsableModel(model, format, upstreamPath)
	switch block {
	case nativeProviderBlocked:
		// The requested model cannot serve the endpoint. That is only an
		// error when no fallback target can either; otherwise tryModel skips
		// this model without sending anything and the chain takes over.
		if !p.fallbackServes(model, format, upstreamPath, keyInfo, maxFallbackDepth) {
			return apierror.SendProxy(c, fiber.StatusBadRequest,
				"bad_request", "endpoint not supported for this model")
		}
	default:
		// The price is fixed here, over the deployments that can serve this
		// endpoint, and travels with the model to billing.
		priced, perr := p.admitModelPrice(c, keyInfo, usable)
		if perr != nil {
			if errors.Is(perr, errResponseSent) {
				return nil
			}
			return perr
		}
		model = priced
	}

	// visited tracks the canonical names of all models attempted in this
	// request's fallback chain so that runtime cycles are detected and broken.
	visited := make(map[string]bool)

	// currentModel may be replaced on each fallback iteration.
	currentModel := model

	// PII anonymization: create a per-request filter and pre-anonymize the
	// body ONCE before the fallback loop. We hold both the original body
	// and an anonymized body in parallel. On each hop we choose which body
	// to send based on the ACTUAL provider resolved for that hop (after
	// applyDeployment). This is the only correct approach: the initial model
	// provider may differ from the deployment or fallback provider, and a
	// later hop could route to an external provider even when the primary
	// was internal.
	//
	// Design: the filter is created with the authenticated key's OrgID so
	// that pseudonyms are tenant-scoped. The filter lives until the response
	// is fully handled (including inside the streaming goroutine, which
	// captures it by value on the heap). The filter is never accessed from
	// multiple goroutines.
	//
	// Fail-closed: if anonymization fails (parse error, mapping cap exceeded),
	// every hop that requires anonymization is refused (see pickBody). We never
	// forward the original body to such a hop. When no hop remains the request
	// is rejected with 422.
	var piiFilter *pii.Filter
	var anonBody []byte // anonymized body; set lazily by pickBody
	var piiSetupErr error
	// piiLevel is the policy level that decided the filter, for tracing.
	var piiLevel string
	// piiSetupStart and piiSetupEnd bound a failed setup, for tracing.
	var piiSetupStart, piiSetupEnd time.Time
	if p.PIIEngine != nil {
		if p.Tracer != nil {
			piiSetupStart = time.Now()
		}
		piiFilter, piiLevel, piiSetupErr = p.newPIIFilter(keyInfo)
		if p.Tracer != nil && piiSetupErr != nil {
			piiSetupEnd = time.Now()
		}
	}

	// shouldAnonymize reports whether PII anonymization must be applied for the
	// given deployment; see piiAppliesTo for the decision order. The model
	// captured here is the model of the hop being attempted: each hop's call
	// reads the model for that hop, not the original requested model.
	shouldAnonymize := piiAppliesTo

	// pickBody returns the body that should be sent to a given deployment.
	// It delegates to shouldAnonymize and selects the anonymized body when
	// the PII engine is active and anonymization is required. The model
	// argument is the hop-local model (after applyDeployment in tryModel).
	//
	// The anonymous function signature matches what tryModel expects: only
	// a Deployment is passed as the first argument. We capture currentModel
	// by reference so the closure always sees the active hop's model.
	//
	// When anonymization applies but the request holds something the
	// anonymizer cannot inspect or judge (see uncheckableContent), the hop is
	// refused: the original must not be sent and the anonymized body would not
	// protect it. The check runs at most once, only when anonymization would
	// apply, and always on the body as the client sent it, because the model
	// rewrite of a fallback hop would drop repeated keys.
	//
	// Anonymization itself runs lazily, on the first hop that needs it and
	// after that check, so a request with such content is never
	// anonymized for nothing and an anonymizer failure only blocks the hops
	// that require anonymization: a non-anonymizing fallback is still tried.
	// Fail-closed: a hop that requires anonymization never receives the
	// original body, whatever the reason anonymization is unavailable.
	clientBody := body
	var (
		contentScanned bool
		content        pii.Inspection
		contentErr     error
		anonDone       bool
		anonErr        error
		piiSetupTraced bool
		tr             *piiTrace
	)
	// Deferred so the span also ends when the filter panics or no upstream
	// request is built.
	defer func() {
		if tr != nil {
			tr.close()
		}
	}()
	// piiActive is true when anonymization applies to the request. It stays
	// true when the filter could not be set up: the policy could not be
	// compiled, so every hop that requires anonymization is refused, never
	// served from the original body.
	piiActive := piiFilter != nil || piiSetupErr != nil
	if piiSetupErr != nil {
		anonDone, anonErr = true, piiSetupErr
	}
	// contentBlocked returns why dep must not serve the request: PII
	// anonymization applies to it and the request holds content that cannot be
	// anonymized. It returns nil when dep may serve it.
	contentBlocked := func(dep Deployment) error {
		if !piiActive || !shouldAnonymize(dep, currentModel) {
			return nil
		}
		if !contentScanned {
			var start time.Time
			if p.Tracer != nil {
				start = time.Now()
			}
			content, contentErr = uncheckableContent(bodyShape(format), clientBody)
			contentScanned = true
			if contentErr != nil && p.Tracer != nil {
				p.tracePIIRefusal(c.Context(), start, time.Now(), piiLevel, contentErr)
			}
		}
		return contentErr
	}
	pickBody := func(dep Deployment) ([]byte, error) {
		if !piiActive || !shouldAnonymize(dep, currentModel) {
			return body, nil
		}
		if err := contentBlocked(dep); err != nil {
			return nil, err
		}
		if !anonDone {
			if p.Tracer != nil {
				tr = p.startPIITrace(c.Context(), piiFilter, piiLevel)
			}
			anonBody, anonErr = p.anonymizeBody(c, piiFilter, content, body)
			if tr != nil {
				tr.finish(anonBody, anonymizeRefusal(anonErr))
			}
			anonDone = true
			if anonErr == nil && p.PIISystemHint {
				anonBody = p.withSystemHint(c.Context(), format, anonBody)
			}
		}
		if err := anonymizeRefusal(anonErr); err != nil {
			// A policy that could not be compiled never reaches the
			// anonymizer above, so its refusal is traced here, once.
			if p.Tracer != nil && piiSetupErr != nil && !piiSetupTraced {
				piiSetupTraced = true
				p.tracePIIRefusal(c.Context(), piiSetupStart, piiSetupEnd, piiLevel, err)
			}
			return nil, err
		}
		return anonBody, nil
	}

	// onBuilt receives the final body of every request about to be sent, after
	// drop_params and the adapter. For a hop that anonymizes it counts the
	// pseudonyms in that body, so only what is forwarded is counted. The last
	// request built is the one that answered.
	onBuilt := func(dep Deployment, final []byte) {
		if piiFilter != nil && shouldAnonymize(dep, currentModel) {
			piiFilter.RecordForwarded(final)
			if tr != nil {
				tr.counted(piiFilter.Counts())
			}
		}
	}

	// Per-model timeout overrides the global stream duration limit when set.
	// Recomputed on each iteration in case the fallback model has a different timeout.
	effectiveStreamDur := p.effectiveStreamDuration(c, maxStreamDur, currentModel)

	maxDepth := p.FallbackMaxDepth
	if maxDepth <= 0 {
		maxDepth = 0 // no fallback
	}

	var (
		resp           *http.Response
		cancelUpstream context.CancelFunc
		adapter        Adapter
		usedDep        Deployment
		lastErr        error
		lastStatus     int
		// finalErr is the most informative error across the whole chain (see
		// mergeRoutingErr); it decides the response when nothing is served.
		finalErr error
		// unavailable is set when a destination that could have served the
		// request's content was left out for its state.
		unavailable bool
	)

	// Chain wall time is bounded by the sum of per-model Timeout values
	// across the hops actually attempted. Each tryModel call enforces its
	// own timeout via the upstream HTTP client. No chain-level deadline
	// is imposed here: any in-process work between hops completes in
	// microseconds and cannot pathologically extend the request.
	for depth := 0; depth <= maxDepth; depth++ {
		visited[currentModel.Name] = true

		var tryErr error
		// pickBody is passed as a closure so tryModel can evaluate the correct
		// body variant per deployment, after applyDeployment has resolved the
		// effective provider. This is the fix for VULN-001: the body selection
		// must happen inside the deployment loop, not at the loop's call site.
		var reportErr error
		resp, cancelUpstream, adapter, usedDep, lastErr, lastStatus, reportErr, tryErr = p.tryModel(c, currentModel, pickBody, contentBlocked, envelope, maxRespBody, onBuilt, &unavailable)
		finalErr = mergeRoutingErr(finalErr, reportErr)
		if tryErr != nil {
			// tryModel wrote an error response to c (errResponseSent) or
			// returned a framework error. Either way, stop immediately.
			if errors.Is(tryErr, errResponseSent) {
				return nil
			}
			return tryErr
		}

		if resp != nil && !isFallbackEligible(lastStatus, nil) {
			// We have a usable response (success or non-retriable 4xx). Done.
			break
		}

		// resp is nil (all deployments exhausted) or resp carries a 5xx that
		// should trigger a fallback. Decide whether to try the next model in
		// the chain.
		if !isFallbackEligible(lastStatus, lastErr) {
			break
		}

		next, hasFallback := p.nextFallback(currentModel.Name, visited, format, upstreamPath, keyInfo)
		if !hasFallback {
			// No fallback model configured — keep resp as-is so it can be
			// forwarded to the client (even if it is a 5xx).
			break
		}
		if depth >= maxDepth {
			p.Log.LogAttrs(c.Context(), slog.LevelWarn, "fallback chain depth limit reached",
				slog.String("model", requestedEntryName),
				slog.Int("max_depth", maxDepth),
			)
			break
		}

		// Access control check for the fallback target. This must happen before
		// committing to the hop so that a key without access to the fallback model
		// cannot exploit the chain to bypass access policy. The check mirrors the
		// one in resolveModel. We never surface a "forbidden" error to the client
		// here — instead we silently stop the chain and preserve the primary's
		// error, so the existence of the fallback target is not disclosed.
		if p.AccessCache != nil && keyInfo != nil {
			if !p.AccessCache.Check(keyInfo.OrgID, keyInfo.TeamID, keyInfo.ID, next.ConcreteID(), next.Name) {
				p.Log.LogAttrs(c.Context(), slog.LevelInfo, "fallback target not permitted by access policy",
					slog.String("requested", requestedEntryName),
					slog.String("target", next.Name),
				)
				// Preserve lastErr from the failed primary; do not leak
				// "forbidden" to the client.
				break
			}
		}

		// Rewrite the model field in both the original and anonymized bodies
		// so that the next hop uses the correct model name regardless of
		// which body variant is ultimately sent. The rewrite only modifies
		// the "model" field, not any content field.
		newBody, berr := rewriteModelInBody(body, next.UpstreamID())
		if berr != nil {
			p.Log.LogAttrs(c.Context(), slog.LevelWarn, "fallback: cannot rewrite request body; stopping chain",
				slog.String("from", currentModel.Name),
				slog.String("to", next.Name),
				slog.String("error", "body_rewrite_failed"),
			)
			// Preserve the primary's error; do not leak the body-rewrite error.
			break
		}
		body = newBody
		if anonBody != nil {
			newAnonBody, anonBerr := rewriteModelInBody(anonBody, next.UpstreamID())
			if anonBerr != nil {
				p.Log.LogAttrs(c.Context(), slog.LevelWarn, "fallback: cannot rewrite pseudonymized request body; stopping chain",
					slog.String("from", currentModel.Name),
					slog.String("to", next.Name),
					slog.String("error", "body_rewrite_failed"),
				)
				break
			}
			anonBody = newAnonBody
		}

		// We have a fallback target, access is permitted, and the body has been
		// rewritten. Log the hop and commit to using the fallback model.
		// This log fires only after all checks pass, so it never fires unless the
		// hop is actually going to happen.
		p.Log.LogAttrs(c.Context(), slog.LevelInfo, "falling back to next model",
			slog.String("from", requestedEntryName),
			slog.String("to", next.Name),
			slog.Int("depth", depth+1),
		)

		// Drain and discard the current 5xx/429 response before moving on so
		// the upstream connection is returned to the pool cleanly. Bounded in
		// both size (maxRespBody) and time (failoverDrainBudget) — see
		// boundedDrainAndClose — so a stalled or endlessly streaming upstream
		// cannot block this fallback hop indefinitely.
		if resp != nil {
			finalErr = mergeRoutingErr(finalErr, errUpstreamFailed)
			// tryModel leaves the breaker verdict of a streamed response to
			// handleStreamingResponse, which never sees a discarded one.
			if p.CircuitBreakers != nil && !isRateLimited(resp.StatusCode) && isStreamingResponse(resp, adapter) {
				breaker := p.CircuitBreakers.Get(deploymentKey(currentModel.Name, usedDep.Name))
				if upstreamPath == messagesCountTokensPath {
					breaker.RecordNeutral()
				} else {
					breaker.RecordFailure()
				}
			}
			boundedDrainAndClose(resp.Body, cancelUpstream, maxRespBody)
			resp = nil
			cancelUpstream = nil
		}

		currentModel = next
		// The correct body variant (original vs anonymized) for the next hop
		// is selected inside tryModel via the pickBody closure, after
		// applyDeployment resolves the effective provider for each deployment.
		// No per-hop body pre-selection is needed here.
		effectiveStreamDur = p.effectiveStreamDuration(c, maxStreamDur, currentModel)
	}

	// All candidates (and fallback chain) exhausted without a usable response.
	if resp == nil {
		// A content refusal is the answer only when every path was left out
		// for the content. Otherwise the request could be served once the
		// unavailable destination is back, whatever else is configured.
		if unavailable && excludesContent(finalErr) {
			finalErr = nil
		}
		if finalErr != nil {
			if errors.Is(finalErr, errNativeIncompatible) || errors.Is(finalErr, errEndpointUnsupported) {
				return apierror.SendProxy(c, fiber.StatusBadRequest,
					"bad_request", "endpoint not supported for this model")
			}
			if answer, ok := piiRefusal(finalErr); ok {
				if answer.blocked {
					recordPIIBlocked()
				}
				return apierror.SendProxy(c, answer.status, answer.code, answer.message)
			}
			if errors.Is(finalErr, errBedrockCredentials) {
				return apierror.SendProxy(c, fiber.StatusBadGateway, "upstream_unavailable", bedrockCredentialsMessage)
			}
			return apierror.SendProxy(c, fiber.StatusBadGateway, "upstream_unavailable", "upstream provider is unavailable")
		}
		// Every candidate was blocked by its circuit breaker.
		metrics.CircuitBreakerRejectionsTotal.WithLabelValues(currentModel.Name).Inc()
		return apierror.SendProxy(c, fiber.StatusServiceUnavailable,
			"circuit_open", "upstream temporarily unavailable")
	}

	// Only the hop that answered decides whether pseudonyms must be restored: a
	// fallback without anonymization received the original and its response
	// holds no pseudonyms of an earlier, failed attempt.
	if piiFilter != nil && !shouldAnonymize(usedDep, currentModel) {
		piiFilter = nil
	}
	// Statistics follow the same rule: the counts describe the final body of the
	// hop that answered (see onBuilt). A hop that answered without
	// anonymization contributes nothing.
	if piiFilter != nil {
		recordPIIForwarded(piiFilter.Counts())
	}

	if isStreamingResponse(resp, adapter) {
		var breaker *circuitbreaker.Breaker
		// A 429 can carry Content-Type: text/event-stream and still be
		// dispatched into handleStreamingResponse below. Its neutral outcome
		// was already recorded via RecordNeutral() in tryModel; resolving a
		// breaker here as well would let handleStreamingResponse additionally
		// record success/failure when the stream ends, defeating that
		// neutrality. isStreamingResponse itself is left untouched so the
		// handling of other non-2xx SSE responses is unaffected.
		if p.CircuitBreakers != nil && !isRateLimited(resp.StatusCode) {
			breaker = p.CircuitBreakers.Get(deploymentKey(currentModel.Name, usedDep.Name))
		}
		err := p.handleStreamingResponse(c, resp, cancelUpstream, currentModel,
			keyInfo, adapter, usedDep, startTime, requestID, requestedModelName, effectiveStreamDur, maxRespBody, trackDone, breaker, piiFilter)
		// SendStreamWriter starts the writer goroutine synchronously inside
		// fasthttp's SetBodyStreamWriter (NewStreamReader), so once it has
		// been installed the writer always runs and releases trackDone.
		streamOwnsTracking = err == nil
		return err
	}

	defer cancelUpstream()
	return p.handleBufferedResponse(c, resp, currentModel, keyInfo, adapter, usedDep,
		startTime, requestID, requestedModelName, maxRespBody, piiFilter)
}

// tryModel attempts to forward the request to the given model using its
// configured deployment candidates. It selects candidates via the Router (or
// synthesises a single candidate), iterates them in order, and returns as soon
// as one succeeds or returns a non-retryable status.
//
// pickBody is called once per deployment with the fully resolved Deployment
// value (after applyDeployment). It returns the correct body variant (original
// or anonymized) based on the deployment's pre-computed TrustedInternal flag.
// This is the only correct place to perform this selection: the model-level
// provider may differ from the deployment provider, and a deployment on a
// public-internet host must receive the anonymized body regardless of the
// model-level provider field. When PII anonymization is disabled, pickBody
// always returns the original body.
//
// maxRespBody is the caller's resolved response-body limit (see
// resolveEffectiveLimits) and bounds the drain of a retryable/rate-limited
// response body before failing over to the next candidate, so a stalling or
// endlessly streaming upstream cannot block failover indefinitely.
//
// onBuilt receives the final body of each request just before it is sent, with
// the deployment it is for. unavailable is set when a deployment the content
// check let through was left out for its state.
//
// Return values:
//   - resp: the upstream response, or nil if all candidates failed.
//   - cancel: the cancel func for the upstream request context. Non-nil only
//     when resp is non-nil. Must be called by the caller when done.
//   - adapter: the provider adapter selected for this model. May be nil.
//   - usedDep: the deployment that produced the response. Valid only when resp != nil.
//   - lastErr: the last outcome that decides fallback eligibility: the last
//     transport-level or local availability error, or, when there was none, the
//     policy skip that kept every candidate from being tried. Nil otherwise.
//   - reportErr: the most informative error for the client (see
//     mergeRoutingErr); it never decides fallback eligibility.
//   - lastStatus: the HTTP status of the last response seen (0 for transport errors).
//   - err: a framework-level error (including errResponseSent). When non-nil the
//     caller must propagate it immediately without inspecting the other values.
func (p *ProxyHandler) tryModel(
	c fiber.Ctx,
	model Model,
	pickBody func(dep Deployment) ([]byte, error),
	contentBlocked func(dep Deployment) error,
	envelope requestEnvelope,
	maxRespBody int,
	onBuilt func(dep Deployment, final []byte),
	unavailable *bool,
) (*http.Response, context.CancelFunc, Adapter, Deployment, error, int, error, error) {
	// Drop deployments that cannot serve this endpoint before the router
	// orders them and applies its retry limit, so an incompatible deployment
	// can never take the place of a compatible one. A model left with none
	// sends nothing and reports errEndpointUnsupported.
	reqPath := path.Clean(strings.TrimPrefix(c.Path(), "/v1/"))
	usableModel, usableBlock := p.endpointUsableModel(model, formatForPath(reqPath), reqPath)
	if usableBlock != nativeUsable {
		return nil, nil, nil, Deployment{}, errEndpointUnsupported, 0, errEndpointUnsupported, nil
	}
	model = usableModel

	// Build the ordered list of deployment candidates. When Router is nil or
	// the model has no multi-deployment configuration, synthesize a single
	// candidate from the model's own fields so the retry loop is uniform.
	var candidates []Deployment
	// blockedErr is why deployments were left out for this request's content.
	var blockedErr error
	if p.Router != nil && len(model.Deployments) > 0 {
		// Drop deployments that must not serve this request's content before
		// the router orders them and applies MaxRetries, so blocked
		// deployments cannot crowd out eligible ones. A model left with none
		// sends nothing.
		kept := dropBlockedDeployments(&model, func(d Deployment) bool {
			err := contentBlocked(d)
			if err != nil {
				blockedErr = err
			}
			return err != nil
		})
		if len(kept) == 0 {
			return nil, nil, nil, Deployment{}, blockedErr, 0, blockedErr, nil
		}
		candidates = p.Router.Pick(model)
		if len(candidates) == 0 {
			*unavailable = true
		}
	} else {
		// Synthesize a single deployment from the model's own fields so
		// single-deployment models receive the same PII decision as
		// multi-deployment models. Like above, content comes before the
		// deployment's state.
		single := singleDeployment(model)
		if err := contentBlocked(single); err != nil {
			return nil, nil, nil, Deployment{}, err, 0, err, nil
		}
		candidates = []Deployment{single}
	}

	var (
		req            *http.Request
		cancelUpstream context.CancelFunc
		currentAdapter Adapter
		currentResp    *http.Response
		dep            Deployment
		// lastErr decides fallback eligibility: the last transport-level or
		// local availability error. skipErr records a policy skip and is only
		// consulted when nothing else happened. reportErr is the ranked error
		// for the client and never decides eligibility.
		lastErr, skipErr, reportErr error
	)
	// A deployment left out for its content is a policy skip, also when the
	// remaining ones turn out to be unavailable: the next model may serve it.
	skipErr = blockedErr

	for i, d := range candidates {
		depKey := deploymentKey(model.Name, d.Name)

		// Per-deployment circuit breaker check, consulted for EVERY candidate
		// at the moment it is about to be attempted — regardless of whether a
		// Router is configured. The router's filterAvailable only peeks with
		// the non-reserving Permits() when building the candidate list (see
		// its godoc); Allow() here is the sole place that actually reserves a
		// probe slot, so it must run once per candidate actually attempted,
		// not be skipped just because a Router already looked at it.
		var breaker *circuitbreaker.Breaker
		if p.CircuitBreakers != nil {
			breaker = p.CircuitBreakers.Get(depKey)
			if !breaker.Allow() {
				metrics.CircuitBreakerRejectionsTotal.WithLabelValues(depKey).Inc()
				*unavailable = true
				// Continue to the next candidate; if this is the only one,
				// the loop exits and we return the service-unavailable error
				// below.
				continue
			}
		}

		// resolved and handedToCaller track whether the probe reservation
		// breaker.Allow() just granted (if breaker != nil) has been accounted
		// for by the time this iteration's control flow leaves the loop body.
		// Allow's godoc requires every true return to be balanced by exactly
		// one RecordSuccess/RecordFailure/RecordNeutral call; resolved is set
		// at every point below that makes one. handedToCaller marks the sole
		// legitimate exception: the streaming branch deliberately leaves the
		// reservation open because handleStreamingResponse records the
		// verdict once the stream completes — see the comment there.
		//
		// The defer is what makes this structural rather than a "remember to
		// call it" convention: it fires no later than tryModel's return (in
		// particular, immediately, on the buildUpstreamRequest failure path
		// below) and releases the reservation whenever neither flag ended up
		// set, so a future early return or continue added to this iteration
		// cannot silently reintroduce a leaked reservation.
		var resolved, handedToCaller bool
		if breaker != nil {
			defer func() {
				if !resolved && !handedToCaller {
					breaker.RecordNeutral()
				}
			}()
		}

		// Overlay the deployment's endpoint fields onto a copy of the resolved
		// model so buildUpstreamRequest uses the correct provider/URL/key.
		m := model
		applyDeployment(&m, d)

		// Select the correct body variant for this specific deployment.
		// The security boundary is the deployment's TrustedInternal flag, which
		// was pre-computed from the BaseURL host at registry load time. We pass
		// the full Deployment so pickBody can read the flag directly. This is
		// evaluated AFTER applyDeployment so the per-deployment BaseURL is used,
		// not the model-level BaseURL which may differ.
		effectiveBody, pickErr := pickBody(d)
		if pickErr != nil {
			// Anonymization applies to this deployment but cannot be done for
			// this request. Nothing was sent: skip it like an incompatible
			// candidate; the deferred release settles any breaker reservation.
			skipErr = pickErr
			reportErr = mergeRoutingErr(reportErr, pickErr)
			continue
		}

		var buildErr error
		req, cancelUpstream, currentAdapter, buildErr = p.buildUpstreamRequest(c, m, effectiveBody, envelope, func(final []byte) { onBuilt(d, final) })
		if buildErr != nil {
			if errors.Is(buildErr, errBedrockCredentials) {
				// Credential failure is an availability failure of this
				// deployment: count it against the breaker and try the next
				// candidate. buildUpstreamRequest already cancelled the
				// upstream context and logged the category.
				if breaker != nil {
					breaker.RecordFailure()
					resolved = true
				}
				metrics.UpstreamErrorsTotal.WithLabelValues(m.Name, m.Provider).Inc()
				lastErr = buildErr
				reportErr = mergeRoutingErr(reportErr, buildErr)
				req = nil
				cancelUpstream = nil
				currentAdapter = nil
				metrics.RoutingRetriesTotal.WithLabelValues(model.Name, model.Strategy).Inc()
				continue
			}
			if errors.Is(buildErr, errNativeIncompatible) || errors.Is(buildErr, errEndpointUnsupported) {
				// The deployment's provider cannot serve this native endpoint.
				// Nothing was sent: skip it like an unavailable candidate; the
				// deferred release settles any breaker reservation.
				lastErr = buildErr
				reportErr = mergeRoutingErr(reportErr, buildErr)
				req = nil
				cancelUpstream = nil
				currentAdapter = nil
				continue
			}
			return nil, nil, nil, Deployment{}, nil, 0, nil, buildErr
		}

		// Send the request to the upstream. The upstream span measures
		// time-to-first-byte; Do() returns once response headers arrive.
		var doErr error
		if p.Tracer != nil {
			_, upstreamSpan := p.Tracer.Start(req.Context(), "proxy.upstream",
				trace.WithAttributes(
					attribute.String("http.request.method", req.Method),
					attribute.String("url.full", spanURL(m, currentAdapter, reqPath)),
				),
			)
			otel.GetTextMapPropagator().Inject(req.Context(), propagation.HeaderCarrier(req.Header))
			currentResp, doErr = p.HTTPClient.Do(req)
			if doErr != nil {
				upstreamSpan.RecordError(errors.New(TransportErrText(doErr)))
				upstreamSpan.SetStatus(codes.Error, TransportErrText(doErr))
			} else {
				upstreamSpan.SetAttributes(attribute.Int("http.response.status_code", currentResp.StatusCode))
			}
			upstreamSpan.End()
		} else {
			currentResp, doErr = p.HTTPClient.Do(req)
		}

		if doErr != nil {
			// Connection-level error: transport failure, DNS, timeout.
			cancelUpstream()
			if breaker != nil {
				breaker.RecordFailure()
				resolved = true
			}
			metrics.UpstreamErrorsTotal.WithLabelValues(m.Name, m.Provider).Inc()
			p.Log.LogAttrs(c.Context(), slog.LevelWarn, "upstream request failed, retrying next deployment",
				slog.String("model", m.Name),
				slog.String("deployment", d.Name),
				slog.String("provider", m.Provider),
				slog.Int("candidate", i),
				slog.String("error", TransportErrText(doErr)),
			)
			lastErr = doErr
			reportErr = mergeRoutingErr(reportErr, doErr)
			req = nil
			cancelUpstream = nil
			currentResp = nil
			metrics.RoutingRetriesTotal.WithLabelValues(model.Name, model.Strategy).Inc()
			continue
		}

		metrics.UpstreamRequestsTotal.WithLabelValues(m.Name, m.Provider, strconv.Itoa(currentResp.StatusCode)).Inc()

		if (isRetryable(currentResp.StatusCode) || isRateLimited(currentResp.StatusCode)) && i < len(candidates)-1 {
			// 5xx or 429 response from upstream — try the next deployment.
			// Drain and close the body before moving on so the connection is
			// returned to the pool.
			rateLimited := isRateLimited(currentResp.StatusCode)
			retryAfter := retryAfterOrDefault(currentResp)
			// Bounded drain: an upstream that sends headers and then stalls or
			// streams endlessly must never block failover. See
			// boundedDrainAndClose for the size/time bounds and why the
			// resulting drain error is always ignored.
			boundedDrainAndClose(currentResp.Body, cancelUpstream, maxRespBody)
			if rateLimited {
				// A rate-limited upstream is not broken — recording it as a
				// circuit-breaker failure would erase real accumulated
				// failures on RecordSuccess and mis-trip the breaker on
				// RecordFailure. Instead, park the deployment in the
				// cooldown registry so the router deprioritizes it for a
				// short window.
				if breaker != nil {
					// Neutral: releases the half-open probe reservation Allow()
					// took for this request (if any) without treating the 429 as
					// a success or a failure. See RecordNeutral's godoc.
					breaker.RecordNeutral()
					resolved = true
				}
				p.Cooldowns.Mark(depKey, retryAfter)
				metrics.RateLimitFailoversTotal.WithLabelValues(model.Name, depKey).Inc()
				p.Log.LogAttrs(c.Context(), slog.LevelWarn, "upstream rate limited, retrying next deployment",
					slog.String("model", m.Name),
					slog.String("deployment", d.Name),
					slog.String("provider", m.Provider),
					slog.Int("candidate", i),
					slog.Duration("cooldown", retryAfter),
				)
			} else {
				if breaker != nil {
					breaker.RecordFailure()
					resolved = true
				}
				metrics.UpstreamErrorsTotal.WithLabelValues(m.Name, m.Provider).Inc()
				p.Log.LogAttrs(c.Context(), slog.LevelWarn, "upstream returned retryable error, retrying next deployment",
					slog.String("model", m.Name),
					slog.String("deployment", d.Name),
					slog.String("provider", m.Provider),
					slog.Int("candidate", i),
					slog.Int("status", currentResp.StatusCode),
				)
			}
			lastErr = errors.New("upstream returned " + strconv.Itoa(currentResp.StatusCode))
			reportErr = mergeRoutingErr(reportErr, lastErr)
			req = nil
			cancelUpstream = nil
			currentResp = nil
			metrics.RoutingRetriesTotal.WithLabelValues(model.Name, model.Strategy).Inc()
			continue
		}

		// Success or non-retryable status (4xx, or last retryable/rate-limited
		// with no more candidates). Record circuit breaker outcome for
		// non-streaming responses immediately; streaming outcome is recorded
		// inside the goroutine once the stream completes. A 429 is NEUTRAL —
		// it is neither a success (RecordSuccess would erase real accumulated
		// failures) nor a breaker failure (a rate-limited upstream is not
		// broken) — but the deployment is still marked cooling so the next
		// request does not try it first again.
		if isRateLimited(currentResp.StatusCode) {
			if breaker != nil {
				// Neutral: releases the half-open probe reservation Allow() took
				// for this request (if any) without treating the 429 as a
				// success or a failure. See RecordNeutral's godoc.
				breaker.RecordNeutral()
				resolved = true
			}
			p.Cooldowns.Mark(depKey, retryAfterOrDefault(currentResp))
		} else if breaker != nil && !isStreamingResponse(currentResp, currentAdapter) {
			if path.Clean(strings.TrimPrefix(c.Path(), "/v1/")) == messagesCountTokensPath {
				// count_tokens is a cheap side endpoint that does not exercise
				// generation: its outcome says nothing reliable about the
				// deployment's health, so it neither resets accumulated
				// failures (success) nor trips the breaker (failure).
				breaker.RecordNeutral()
			} else if currentResp.StatusCode >= 500 {
				breaker.RecordFailure()
			} else {
				breaker.RecordSuccess()
			}
			resolved = true
		} else if breaker != nil {
			// Streaming response, not rate-limited: the reservation is
			// deliberately left open. The response (and this reservation)
			// are being handed back to the caller — handleStreamingResponse
			// records the verdict once the stream completes, so recording
			// one here would double-record against the same reservation.
			handedToCaller = true
		}

		dep = d
		model = m // use the deployment-overlaid model for response handling
		break
	}

	if lastErr == nil {
		lastErr = skipErr
	}
	if currentResp != nil {
		return currentResp, cancelUpstream, currentAdapter, dep, lastErr, currentResp.StatusCode, reportErr, nil
	}
	return nil, nil, nil, Deployment{}, lastErr, 0, reportErr, nil
}

// resolveEffectiveLimits returns the effective request body, response body, and
// stream duration limits, substituting package defaults for any zero-valued fields.
func (p *ProxyHandler) resolveEffectiveLimits() (maxRequestBody, maxResponseBody int, maxStreamDuration time.Duration) {
	maxRequestBody = p.MaxRequestBody
	if maxRequestBody <= 0 {
		maxRequestBody = defaultMaxRequestBody
	}
	maxResponseBody = p.MaxResponseBody
	if maxResponseBody <= 0 {
		maxResponseBody = defaultMaxResponseBody
	}
	maxStreamDuration = p.MaxStreamDuration
	if maxStreamDuration <= 0 {
		maxStreamDuration = defaultMaxStreamDuration
	}
	return maxRequestBody, maxResponseBody, maxStreamDuration
}

// effectiveStreamDuration returns the stream duration budget for a single hop:
// model.Timeout when configured, otherwise maxStreamDur. When c carries a
// tunnel stream-duration cap (set via SetTunnelStreamCap), the result is
// further capped at that value — never extended — so that a request tunneled
// through an in-process proxy such as the admin app's playground tunnel is
// always torn down by the proxy's own stream timer (clean upstream
// cancellation plus a terminal abort event) before any shorter, unrefreshed
// socket write deadline further down the stack can kill the connection
// instead. Requests that never call SetTunnelStreamCap take this codepath
// with zero behavioral change: tunnelStreamCapFromCtx reports ok=false and
// the model/global duration is returned unmodified.
func (p *ProxyHandler) effectiveStreamDuration(c fiber.Ctx, maxStreamDur time.Duration, model Model) time.Duration {
	d := maxStreamDur
	if model.Timeout > 0 {
		d = model.Timeout
	}
	if tunnelCap, ok := tunnelStreamCapFromCtx(c); ok && tunnelCap > 0 && tunnelCap < d {
		d = tunnelCap
	}
	return d
}

// initShutdownTracking registers the request with ShutdownState and returns a
// trackDone callback that must be called exactly once when the request finishes.
// If ShutdownState is nil, a no-op function is returned.
// The returned callback is safe to call multiple times — a sync.Once inside
// ensures TrackDone is only forwarded once regardless of how many callers fire.
func (p *ProxyHandler) initShutdownTracking() func() {
	var trackOnce sync.Once
	trackDone := func() {}
	if p.ShutdownState != nil {
		p.ShutdownState.TrackStart()
		trackDone = func() {
			trackOnce.Do(p.ShutdownState.TrackDone)
		}
	}
	return trackDone
}

// singleDeployment synthesizes the one candidate of a model without a
// deployment list from the model's own fields. destPrivate and PIIFilter are
// copied from the model's pre-computed fields so that single-deployment models
// receive the same PII decision as multi-deployment models. Both fields are
// immutable after registry load; the pointer copy for PIIFilter is safe.
func singleDeployment(model Model) Deployment {
	return Deployment{
		Name:            model.Name,
		Provider:        model.Provider,
		BaseURL:         model.BaseURL,
		APIKey:          model.APIKey,
		AzureDeployment: model.AzureDeployment,
		AzureAPIVersion: model.AzureAPIVersion,
		GCPProject:      model.GCPProject,
		GCPLocation:     model.GCPLocation,
		Region:          model.Region,
		BedrockModelID:  model.BedrockModelID,
		BedrockAuth:     model.BedrockAuth,
		BedrockRoleARN:  model.BedrockRoleARN,
		Weight:          1,
		destPrivate:     model.destPrivate,
		PIIFilter:       model.PIIFilter,
	}
}

// readAndValidateBody reads the request body, enforces the size limit, and
// unmarshals the envelope fields needed by the proxy. On any error it sends
// an appropriate API error response and returns that error so Handle can
// return it immediately.
func (p *ProxyHandler) readAndValidateBody(c fiber.Ctx, maxRequestBody int) ([]byte, requestEnvelope, error) {
	body := c.Body()

	if len(body) > maxRequestBody {
		if err := apierror.SendProxy(c, fiber.StatusRequestEntityTooLarge,
			"request_too_large", "request body exceeds size limit"); err != nil {
			return nil, requestEnvelope{}, err
		}
		return nil, requestEnvelope{}, errResponseSent
	}

	var envelope requestEnvelope
	if jsonx.Unmarshal(body, &envelope) != nil {
		// Only on failure decide between a syntax error and a type error.
		message := "invalid request body"
		if !jsonx.Valid(body) {
			message = "invalid JSON body"
		}
		if err := apierror.SendProxy(c, fiber.StatusBadRequest, "bad_request", message); err != nil {
			return nil, requestEnvelope{}, err
		}
		return nil, requestEnvelope{}, errResponseSent
	}
	if envelope.Model == "" {
		if err := apierror.SendProxy(c, fiber.StatusBadRequest, "bad_request", "model field is required"); err != nil {
			return nil, requestEnvelope{}, err
		}
		return nil, requestEnvelope{}, errResponseSent
	}

	return body, envelope, nil
}

// checkLimits evaluates rate limits and token and cost budgets for the
// authenticated key. It builds the Scopes and four-tier ScopeLimits from
// keyInfo and delegates to the RateLimiter and BudgetCounter. If either check
// rejects the request, an API error response is sent and the error is returned.
// Nil-safe for both RateLimiter and BudgetCounter; a nil keyInfo is also safe
// and skips all checks.
//
// Cost budgets are enforced only while the current license allows them (see
// costBudgetsEnforced); usage is counted either way. A budget is checked
// against the cost recorded so far: the cost of a request is only known once
// its response is complete, so nothing is reserved up front, a budget can be
// overshot by the requests in flight when it runs out, and running streams are
// not cut. A model without prices adds no cost and therefore never uses up a
// cost budget.
func (p *ProxyHandler) checkLimits(c fiber.Ctx, keyInfo *auth.KeyInfo) error {
	if keyInfo == nil {
		return nil
	}

	scopes := scopesFromKeyInfo(keyInfo)
	limits := scopeLimitsFromKeyInfo(keyInfo)

	if p.RateLimiter != nil {
		if err := p.RateLimiter.CheckRate(scopes, limits); err != nil {
			metrics.RateLimitRejectionsTotal.WithLabelValues("request").Inc()
			p.Log.LogAttrs(c.Context(), slog.LevelWarn, "rate limit exceeded",
				slog.String("key_id", keyInfo.ID),
				slog.String("org_id", keyInfo.OrgID),
			)
			setRetryAfter(c, err)
			if err := apierror.SendProxy(c, fiber.StatusTooManyRequests, "rate_limit_exceeded", "rate limit exceeded"); err != nil {
				return err
			}
			return errResponseSent
		}
	}

	if p.TokenRate != nil {
		if err := p.TokenRate.CheckTokenRate(scopes, limits); err != nil {
			metrics.RateLimitRejectionsTotal.WithLabelValues("tpm").Inc()
			p.Log.LogAttrs(c.Context(), slog.LevelWarn, "token rate limit exceeded",
				slog.String("key_id", keyInfo.ID),
				slog.String("org_id", keyInfo.OrgID),
			)
			// The window is a minute: clients should back off until the next
			// minute boundary and retry, so x-should-retry is left alone.
			setRetryAfter(c, err)
			if err := apierror.SendProxy(c, fiber.StatusTooManyRequests, "tpm_limit_exceeded", "token rate limit exceeded"); err != nil {
				return err
			}
			return errResponseSent
		}
	}

	if p.BudgetCounter != nil {
		budgetLimits := limits
		if !p.costBudgetsEnforced() {
			budgetLimits = limits.WithoutCostLimits()
		}
		if err := p.BudgetCounter.Check(c.Context(), scopes, budgetLimits); err != nil {
			// A request over token and cost budgets at once is reported as a
			// token rejection; only a cost-only rejection gets the cost code.
			rejection := budgetRejectionToken
			if errors.Is(err, ratelimit.ErrCostBudgetExceeded) {
				rejection = budgetRejectionCost
			}
			metrics.RateLimitRejectionsTotal.WithLabelValues(rejection.metricLabel).Inc()
			attrs := []slog.Attr{
				slog.String("key_id", keyInfo.ID),
				slog.String("org_id", keyInfo.OrgID),
			}
			var limitErr *ratelimit.LimitError
			if errors.As(err, &limitErr) {
				attrs = append(attrs,
					slog.String("reason", limitErr.Reason),
					slog.String("retry_metric", limitErr.RetryMetric),
					slog.String("retry_scope", limitErr.RetryScope),
					slog.String("retry_window", limitErr.RetryWindow),
				)
			}
			p.Log.LogAttrs(c.Context(), slog.LevelWarn, rejection.message, attrs...)
			// A budget only resets at a window boundary: tell clients not to
			// retry-loop (x-should-retry) and when the budget frees up.
			setRetryAfter(c, err)
			c.Set("x-should-retry", "false")
			if err := apierror.SendProxyQuota(c, fiber.StatusTooManyRequests, rejection.code, rejection.message); err != nil {
				return err
			}
			return errResponseSent
		}
	}

	return nil
}

// scopesFromKeyInfo returns the counter scopes of the request made with keyInfo.
func scopesFromKeyInfo(keyInfo *auth.KeyInfo) ratelimit.Scopes {
	return ratelimit.Scopes{
		KeyID:       keyInfo.ID,
		BudgetKeyID: keyInfo.BudgetKeyID,
		UserID:      keyInfo.UserID,
		TeamID:      keyInfo.TeamID,
		OrgID:       keyInfo.OrgID,
	}
}

// scopeLimitsFromKeyInfo returns the limits of every scope of keyInfo.
func scopeLimitsFromKeyInfo(keyInfo *auth.KeyInfo) ratelimit.ScopeLimits {
	return ratelimit.ScopeLimits{
		Key: ratelimit.Limits{
			RequestsPerMinute: keyInfo.RequestsPerMinute,
			RequestsPerDay:    keyInfo.RequestsPerDay,
			DailyTokenLimit:   keyInfo.DailyTokenLimit,
			MonthlyTokenLimit: keyInfo.MonthlyTokenLimit,
			DailyCostLimit:    int64(keyInfo.DailyCostLimit),
			MonthlyCostLimit:  int64(keyInfo.MonthlyCostLimit),
			TokensPerMinute:   keyInfo.TokensPerMinute,
		},
		User: ratelimit.Limits{
			RequestsPerMinute: keyInfo.UserRequestsPerMinute,
			RequestsPerDay:    keyInfo.UserRequestsPerDay,
			DailyTokenLimit:   keyInfo.UserDailyTokenLimit,
			MonthlyTokenLimit: keyInfo.UserMonthlyTokenLimit,
			DailyCostLimit:    int64(keyInfo.UserDailyCostLimit),
			MonthlyCostLimit:  int64(keyInfo.UserMonthlyCostLimit),
			TokensPerMinute:   keyInfo.UserTokensPerMinute,
		},
		Team: ratelimit.Limits{
			RequestsPerMinute: keyInfo.TeamRequestsPerMinute,
			RequestsPerDay:    keyInfo.TeamRequestsPerDay,
			DailyTokenLimit:   keyInfo.TeamDailyTokenLimit,
			MonthlyTokenLimit: keyInfo.TeamMonthlyTokenLimit,
			DailyCostLimit:    int64(keyInfo.TeamDailyCostLimit),
			MonthlyCostLimit:  int64(keyInfo.TeamMonthlyCostLimit),
			TokensPerMinute:   keyInfo.TeamTokensPerMinute,
		},
		Org: ratelimit.Limits{
			RequestsPerMinute: keyInfo.OrgRequestsPerMinute,
			RequestsPerDay:    keyInfo.OrgRequestsPerDay,
			DailyTokenLimit:   keyInfo.OrgDailyTokenLimit,
			MonthlyTokenLimit: keyInfo.OrgMonthlyTokenLimit,
			DailyCostLimit:    int64(keyInfo.OrgDailyCostLimit),
			MonthlyCostLimit:  int64(keyInfo.OrgMonthlyCostLimit),
			TokensPerMinute:   keyInfo.OrgTokensPerMinute,
		},
	}
}

// budgetRejection describes how a used-up budget is reported.
type budgetRejection struct {
	metricLabel string // "scope" label of metrics.RateLimitRejectionsTotal
	code        string // error code sent to the client
	message     string // error message sent to the client and logged
}

// The two kinds of budget rejection.
var (
	budgetRejectionToken = budgetRejection{metricLabel: "token", code: "token_limit_exceeded", message: "token budget exceeded"}
	budgetRejectionCost  = budgetRejection{metricLabel: "cost", code: "cost_limit_exceeded", message: "cost budget exceeded"}
)

// costBudgetsEnforced reports whether the current license allows cost budgets.
// It is read per request, so enforcement starts and stops with the license
// without a restart.
func (p *ProxyHandler) costBudgetsEnforced() bool {
	return p.License != nil && license.CostBudgetsEnabled(p.License.Load())
}

// setRetryAfter sets the Retry-After header (whole seconds, at least 1) from
// the reset delay carried by a ratelimit.LimitError. It is a no-op when err
// carries none.
func setRetryAfter(c fiber.Ctx, err error) {
	d, ok := ratelimit.RetryAfterFromError(err)
	if !ok {
		return
	}
	secs := int64(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	c.Set("Retry-After", strconv.FormatInt(secs, 10))
}

// resolveModel performs scoped alias resolution followed by registry lookup and
// access control. It returns the resolved Model or sends an API error response
// and returns the error for Handle to propagate.
func (p *ProxyHandler) resolveModel(c fiber.Ctx, keyInfo *auth.KeyInfo, modelName string) (Model, error) {
	// Scoped alias resolution: team → org (before global YAML aliases).
	if p.AliasCache != nil && keyInfo != nil {
		if canonical, ok := p.AliasCache.Resolve(keyInfo.OrgID, keyInfo.TeamID, modelName); ok {
			modelName = canonical
		}
	}

	model, err := p.Registry.Resolve(modelName)
	if err != nil {
		if errors.Is(err, ErrModelNotFound) {
			if err := apierror.SendProxy(c, fiber.StatusNotFound, "model_not_found",
				"the requested model was not found"); err != nil {
				return Model{}, err
			}
			return Model{}, errResponseSent
		}
		p.Log.LogAttrs(c.Context(), slog.LevelError, "registry resolve error",
			slog.String("model", modelName),
			slog.String("error", err.Error()),
		)
		if err := apierror.SendProxy(c, fiber.StatusInternalServerError, "internal_error", "failed to resolve model"); err != nil {
			return Model{}, err
		}
		return Model{}, errResponseSent
	}

	if p.AccessCache != nil && keyInfo != nil {
		if !p.AccessCache.Check(keyInfo.OrgID, keyInfo.TeamID, keyInfo.ID, model.ConcreteID(), model.Name) {
			if err := apierror.SendProxy(c, fiber.StatusForbidden, "model_access_denied", "model access denied"); err != nil {
				return Model{}, err
			}
			return Model{}, errResponseSent
		}
	}

	return model, nil
}

// buildUpstreamRequest constructs the outbound HTTP request for the upstream
// provider. It validates the path, selects and applies the provider adapter,
// transforms the body, builds the URL, creates the request with a dedicated
// context, and sets all required headers. onBody, when non-nil, receives the
// final request body (after drop_params and the adapter) before it is sent. It returns the ready-to-send request,
// a cancel function for its context, the adapter (needed later for response
// transformation), or an API error response and error for Handle to propagate.
func (p *ProxyHandler) buildUpstreamRequest(c fiber.Ctx, model Model, body []byte, envelope requestEnvelope, onBody func([]byte)) (*http.Request, context.CancelFunc, Adapter, error) {
	upstreamPath := path.Clean(strings.TrimPrefix(c.Path(), "/v1/"))

	if !isAllowedPath(upstreamPath) {
		if err := apierror.SendProxy(c, fiber.StatusBadRequest,
			"bad_request", "unsupported API endpoint"); err != nil {
			return nil, nil, nil, err
		}
		return nil, nil, nil, errResponseSent
	}

	format := formatForPath(upstreamPath)

	// Native endpoints are forwarded as-is: only providers that speak the wire
	// format natively qualify, and no adapter translation ever applies.
	var adapter Adapter
	if format.native() {
		if !providerSupportsFormat(model.Provider, format) {
			return nil, nil, nil, errNativeIncompatible
		}
	} else {
		adapter = GetAdapter(model.Provider)
	}

	// The Anthropic, Gemini/Vertex and Bedrock adapters only translate chat
	// completions. Any other endpoint (completions, embeddings, rerank, score,
	// images, audio) would be forwarded as a malformed request, so the
	// deployment is skipped and a fallback to a capable model can take over.
	if adapter != nil && !providerServesPath(model.Provider, upstreamPath) {
		return nil, nil, nil, errEndpointUnsupported
	}

	bedrockIAM := model.Provider == provider.Bedrock && model.BedrockAuth == provider.BedrockAuthIAM
	if bedrockIAM && model.APIKey != "" {
		p.Log.LogAttrs(c.Context(), slog.LevelError, "invalid bedrock configuration",
			slog.String("model", model.Name),
		)
		if err := apierror.SendProxy(c, fiber.StatusInternalServerError, "internal_error", "invalid bedrock configuration"); err != nil {
			return nil, nil, nil, err
		}
		return nil, nil, nil, errResponseSent
	}

	// Determine if body needs mutation.
	needsModelReplace := envelope.Model != model.UpstreamID()
	needsStreamOpts := envelope.Stream && !format.native() && (adapter == nil || isAzureAdapter(adapter))

	var modifiedBody []byte
	if needsModelReplace || needsStreamOpts || len(model.DropParams) > 0 {
		modifiedBody = mutateRequestBody(body, model.UpstreamID(), needsStreamOpts, model.DropParams)
	} else {
		// No JSON parse/serialize needed — model name is already canonical
		// and no stream_options injection required. A defensive copy is still
		// made because c.Body() is backed by fasthttp's arena which is recycled
		// after Handle returns.
		modifiedBody = append([]byte(nil), body...)
	}

	if format == formatResponses {
		modifiedBody = defaultResponsesStore(modifiedBody)
	}

	if adapter != nil {
		var transformErr error
		modifiedBody, transformErr = adapter.TransformRequest(modifiedBody, model)
		if transformErr != nil {
			p.Log.LogAttrs(c.Context(), slog.LevelWarn, "adapter transform request failed",
				slog.String("provider", model.Provider),
				slog.String("model", model.Name),
				slog.String("error", transformErrCategory(transformErr)),
			)
			// A clientRequestError carries a fixed, caller-content-free message
			// describing what the client sent wrong; surface it directly so the
			// client can fix its request. Every other TransformRequest error keeps
			// the generic message — the underlying cause may reference an
			// internal detail or (in principle) adapter state derived from the
			// request, and is never safe to echo verbatim.
			var clientErr *clientRequestError
			message := "failed to transform request for provider"
			if errors.As(transformErr, &clientErr) {
				message = clientErr.Error()
			}
			if err := apierror.SendProxy(c, fiber.StatusBadRequest, "bad_request", message); err != nil {
				return nil, nil, nil, err
			}
			return nil, nil, nil, errResponseSent
		}
	}

	if onBody != nil {
		onBody(modifiedBody)
	}

	upstreamURL := upstreamURLFor(model, adapter, upstreamPath)

	// upstreamCtx is a dedicated context for the upstream HTTP request. We never
	// use c.Context() (the fasthttp RequestCtx) because fasthttp recycles it
	// after Handle returns — which happens before a streaming goroutine finishes.
	// Derive from ShutdownState.ParentCtx so that CancelInflight aborts all
	// in-flight upstream requests during a forced shutdown.
	//
	// When the model has a per-model timeout configured, use WithTimeout so the
	// upstream request is automatically cancelled after that duration. This caps
	// both the connection phase and non-streaming read phase. For streaming
	// responses the timeout is also enforced via time.AfterFunc in
	// handleStreamingResponse; using WithTimeout here additionally cancels the
	// context on non-streaming reads without requiring a separate timer.
	var parentCtx context.Context
	if p.ShutdownState != nil {
		parentCtx = p.ShutdownState.ParentCtx()
	} else {
		parentCtx = context.Background()
	}

	// For non-streaming requests, apply a hard deadline via WithTimeout so the
	// upstream call is automatically cancelled after the per-model timeout.
	// For streaming requests, the timeout is enforced by the time.AfterFunc in
	// handleStreamingResponse (using effectiveStreamDur); applying WithTimeout
	// here as well would fire redundantly at the same instant and add no value.
	var upstreamCtx context.Context
	var upstreamCancel context.CancelFunc
	if model.Timeout > 0 && !envelope.Stream {
		upstreamCtx, upstreamCancel = context.WithTimeout(parentCtx, model.Timeout)
	} else {
		upstreamCtx, upstreamCancel = context.WithCancel(parentCtx)
	}

	// Graft the active OTel span from the Fiber context onto the upstream
	// context so child spans maintain the correct trace hierarchy. The
	// upstream context is derived from ShutdownState.ParentCtx which does
	// not carry the root span; without this graft, proxy.upstream becomes
	// an orphaned root span in the collector.
	if p.Tracer != nil {
		if span := trace.SpanFromContext(c.Context()); span.SpanContext().IsValid() {
			upstreamCtx = trace.ContextWithSpan(upstreamCtx, span)
		}
	}

	req, err := http.NewRequestWithContext(upstreamCtx, c.Method(), upstreamURL, bytes.NewReader(modifiedBody))
	if err != nil {
		upstreamCancel()
		p.Log.LogAttrs(c.Context(), slog.LevelError, "failed to build upstream request",
			slog.String("model", model.Name),
			slog.String("error_kind", fmt.Sprintf("%T", err)),
		)
		if err := apierror.SendProxy(c, fiber.StatusInternalServerError, "internal_error", "failed to build upstream request"); err != nil {
			return nil, nil, nil, err
		}
		return nil, nil, nil, errResponseSent
	}

	setUpstreamHeaders(req, c, model)

	if format.native() {
		setNativeHeaders(req, c, model, format)
	}

	if adapter != nil {
		adapter.SetHeaders(req, model)
	}

	if bedrockIAM {
		// IAM requests are authenticated by the signature alone; make sure no
		// bearer token can accompany them.
		req.Header.Del("Authorization")
		if signErr := p.signBedrock(upstreamCtx, req, modifiedBody, model); signErr != nil {
			upstreamCancel()
			category := "sign_failed"
			var credErr *awsauth.CredentialsError
			if errors.As(signErr, &credErr) {
				category = credErr.Category
			} else if errors.Is(signErr, errNoBedrockSigner) {
				category = "signer_not_configured"
			} else if errors.Is(signErr, provider.ErrBedrockIAMEndpoint) {
				category = "endpoint_not_allowed"
			}
			p.Log.LogAttrs(c.Context(), slog.LevelError, "bedrock iam signing failed",
				slog.String("model", model.Name),
				slog.String("category", category),
			)
			return nil, nil, nil, errBedrockCredentials
		}
	}

	return req, upstreamCancel, adapter, nil
}

// errNoBedrockSigner is returned by signBedrock when no signer is configured.
var errNoBedrockSigner = errors.New("no bedrock signer configured")

// signBedrock signs req for model using the configured AWSSigner.
func (p *ProxyHandler) signBedrock(ctx context.Context, req *http.Request, body []byte, model Model) error {
	if p.AWSSigner == nil {
		return errNoBedrockSigner
	}
	// Defense in depth: never sign a request that is not going to an AWS host.
	if err := provider.ValidBedrockIAMEndpoint(req.URL.String(), model.Region); err != nil {
		return err
	}
	return p.AWSSigner.Sign(ctx, req, body, model.Region, model.BedrockRoleARN)
}

// doneLine is the exact SSE data line OpenAI-compatible upstreams (and our
// own provider adapters — see AnthropicAdapter's message_stop handling and
// GeminiAdapter's doneSent logic) emit to signal a clean end of stream. The
// plain (non-PII) streaming path compares each line it actually writes to
// the client against this value to detect the terminal event — see
// handleStreamingResponse's post-loop classification block.
var doneLine = []byte("data: [DONE]")

// writeStreamAbortEvent writes a single content-free OpenAI-shaped SSE error
// event to w and flushes. The event carries the provided code as both
// "type" and "code" so that clients can distinguish abort reasons without any
// upstream content appearing in the wire format. No trailing [DONE] is emitted;
// the absence of [DONE] signals to well-behaved clients that the stream did not
// complete successfully.
//
// It returns whether the event was fully written and flushed. The function
// never logs and never retries — by the time it is called the only objective
// is a best-effort notification and the stream is already being torn down —
// but callers on the plain streaming path use the reported outcome to tell a
// genuine delivery from a client that turned out to already be gone (a write
// failure here means there is nobody left to receive the notification, i.e.
// a disconnect, not a truncated response the client was successfully told
// about). Callers that do not need this distinction may ignore the result.
func writeStreamAbortEvent(w *bufio.Writer, code string) bool {
	// The message field is a static, content-free string. The code value is
	// caller-controlled and must always be a static string constant (never
	// derived from upstream content or user input) to ensure zero-knowledge.
	msg := "stream aborted"
	if _, err := fmt.Fprintf(w, "data: {\"error\":{\"message\":%q,\"type\":%q,\"code\":%q}}\n\n", msg, code, code); err != nil {
		return false
	}
	return w.Flush() == nil
}

// handleStreamingResponse sets the SSE response headers and launches the
// SendStreamWriter goroutine that pipes the upstream event stream to the client.
// The goroutine owns cancelUpstream, resp.Body.Close, and the trackDone call —
// none of these must be deferred at Handle scope on the streaming path.
// breaker may be nil when circuit breaking is disabled; when non-nil, the
// goroutine records success or failure after the stream completes.
// requestedModelName is the canonical name the client originally asked for;
// it may differ from model.Name when a fallback was activated.
// maxRespBody is the aggregate byte cap for the PII-buffered streaming path;
// it is the same limit used for non-streaming responses.
// filter may be nil when PII anonymization is disabled.
func (p *ProxyHandler) handleStreamingResponse(c fiber.Ctx, resp *http.Response, cancelUpstream context.CancelFunc, model Model, keyInfo *auth.KeyInfo, adapter Adapter, usedDep Deployment, startTime time.Time, requestID string, requestedModelName string, maxStreamDuration time.Duration, maxRespBody int, trackDone func(), breaker *circuitbreaker.Breaker, filter *pii.Filter) error {
	copyResponseHeaders(c, resp)
	c.Set("Content-Type", "text/event-stream")
	c.Set("Cache-Control", "no-cache")
	c.Set("X-Accel-Buffering", "no")
	c.Status(resp.StatusCode)

	// respStatusCode is captured here before Handle returns, because the Fiber
	// context is recycled by fasthttp after the handler exits and must not be
	// accessed inside the SendStreamWriter closure.
	respStatusCode := resp.StatusCode

	// upstreamPath is captured for the same reason: c.Path() must not be read
	// inside the closure. It is cloned because it can be a view of the context's
	// path buffer, which is reused for a later request.
	upstreamPath := strings.Clone(path.Clean(strings.TrimPrefix(c.Path(), "/v1/")))
	format := formatForPath(upstreamPath)

	// upstreamCancel, resp.Body.Close, and the drain tracking call are all
	// handled inside the closure. SendStreamWriter's goroutine outlives
	// Handle's return, so none of them must be deferred at Handle scope —
	// that would fire before the goroutine has finished reading the body.
	// The writer goroutine owns trackDone once installed: fasthttp's
	// NewStreamReader starts it immediately and it always runs to completion,
	// so Handle skips its own release after a successful install.
	return c.SendStreamWriter(func(w *bufio.Writer) {
		metrics.ActiveStreams.Inc()
		defer metrics.ActiveStreams.Dec()
		defer trackDone()
		defer cancelUpstream()

		extractor := &streamUsageExtractor{}
		// nat observes native Messages/Responses streams: usage and the
		// format-specific terminal event. It is nil for every other format.
		var nat *nativeStream
		if format.native() {
			nat = &nativeStream{format: format}
		}

		var ttftMS *int
		// streamIncomplete is true when the streaming loop ended without a clean
		// [DONE] sentinel (abort or truncation, not a client disconnect). The usage
		// event for an incomplete stream is logged with http.StatusBadGateway so
		// that the record accurately reflects the stream was not successful, while
		// still capturing the partial token counts that the upstream consumed.
		streamIncomplete := false
		// terminalSeen is true once the terminal event of the stream has been
		// delivered, abortSent once an error event has been written, and recorded
		// once the usage event is handed to the logger.
		terminalSeen, abortSent, recorded := false, false, false
		// clientDisconnected is true when a write to the client failed.
		clientDisconnected := false
		// nativeKind is the terminal classification of a native stream once
		// its terminal event has been fully written to the client.
		nativeKind := termNone
		// answered is true while the event being forwarded as it came is a
		// terminal one: all content of the answer is with the client, although
		// the event may still be open. rawEventOpen, rawEventDataLines and
		// rawEventHasDoneLine describe that event.
		answered := false
		rawEventOpen := false
		rawEventDataLines := 0
		rawEventHasDoneLine := false

		// streamUsage returns the token counts of the stream. The counts seen
		// on the lines stand in for an adapter that reports none or fails.
		streamUsage := func() UsageInfo {
			if nat != nil {
				return nat.usage()
			}
			var ui UsageInfo
			if adapter != nil {
				recovery.Run(p.Log, "proxy.stream_usage", func() { ui = adapter.StreamUsage() })
			}
			// AzureAdapter.StreamUsage always returns zero because Azure uses
			// the OpenAI SSE format and the extractor handles usage directly.
			return mergeStreamUsage(ui, extractor.lastUsage)
		}

		// A panic while the stream is handled ends it like any other aborted
		// stream: an error event unless one was written, a breaker failure and
		// a usage event without success. Once the answer is complete it is not
		// an abort. It is deferred before the body is opened, so that it also
		// covers closing it. breaker is nil once an outcome has been recorded.
		defer recovery.Handle(p.Log, "proxy.stream", func() {
			if recorded {
				return
			}
			complete := terminalSeen || answered
			status := respStatusCode
			piiCounts := filter.Counts()
			if !complete || streamIncomplete || nativeKind == termFailed || nativeKind == termIncomplete {
				status, piiCounts = http.StatusBadGateway, pii.TypeCounts{}
			}
			end := streamEnd{
				format: format, complete: complete, terminalSeen: terminalSeen,
				abortSent: abortSent, clientDisconnected: clientDisconnected,
				rawEventOpen: rawEventOpen, rawEventData: rawEventDataLines > 0,
				nativeKind: nativeKind, breaker: breaker,
			}
			if p.UsageLogger != nil {
				end.logUsage = func() {
					p.logUsageEvent(keyInfo, servedModel(model, usedDep), normalizeRerankScoreUsage(upstreamPath, streamUsage()),
						int(time.Since(startTime).Milliseconds()), ttftMS, status, requestID, requestedModelName, piiCounts)
				}
			}
			end.finish(p.Log, w)
		})

		// Adapters whose upstream is not SSE decode the wire format here so the
		// scanner below always reads "data: ...\n\n" lines. The deferred Close
		// targets the wrapper, which closes the underlying response body.
		body := resp.Body
		defer func() { body.Close() }() //nolint:errcheck // the stream is over either way
		if bs, ok := adapter.(binaryStreamAdapter); ok {
			body = bs.WrapStreamBody(body)
		}

		// Stream timeout: after maxStreamDuration, cancel the upstream
		// request context. This causes the transport to tear down the
		// connection, scanner.Scan() fails, and the loop exits cleanly.
		// On normal completion, streamTimer.Stop() prevents the callback
		// from firing. Either way, a single defer resp.Body.Close() above
		// handles cleanup — no concurrent Close+Read race.
		streamTimer := time.AfterFunc(maxStreamDuration, func() {
			p.Log.LogAttrs(context.Background(), slog.LevelWarn,
				"stream timeout exceeded, aborting upstream connection")
			cancelUpstream()
		})
		defer streamTimer.Stop()

		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024) // up to 4MB per SSE line

		// needsContentRestore is true when PII was detected in the request: the
		// response must be processed through pii.StreamRestorer so that pseudonyms
		// are restored before content reaches the client.
		//
		// StreamRestorer operates incrementally: it is pushed one raw upstream SSE
		// line at a time and emits restored content as soon as the per-choice carry
		// buffer cannot be the start of any known pseudonym (known-pseudonym-prefix
		// hold-back). This delivers token-by-token streaming to the client while
		// guaranteeing that a pseudonym split across SSE event boundaries is never
		// emitted in pieces.
		//
		// Fail-closed contract: any protocol violation (tool_calls in delta,
		// function_call, duplicate data: in one event, content after finish_reason,
		// upstream error object, non-empty carry at [DONE]) sets the restorer to
		// aborted state. The scan loop breaks immediately and no further content is
		// written to the client.
		//
		// When false (no PII detected or filter is nil), the original per-line
		// passthrough is used with zero overhead.
		needsContentRestore := filter != nil && filter.Touched()

		// nativeRestorer restores pseudonyms in a native Messages or Responses
		// stream. It sits in the raw passthrough loop below and replaces the
		// verbatim line forwarding there; nil when nothing was pseudonymized.
		var nativeRestorer *pii.NativeStreamRestorer
		if nat != nil && needsContentRestore {
			nativeRestorer = pii.NewNativeStreamRestorer(filter, nativePIIFormat(format))
		}

		firstChunk := true
		// nativeOK is true when a native stream ended on its clean terminal event.
		nativeOK := false

		if needsContentRestore && nat == nil {
			// Incremental PII restore path (Stage 0b).
			//
			// StreamRestorer maintains a per-choice rolling carry buffer of at
			// most pseudonymLen-1 bytes. Content is emitted incrementally as
			// soon as the carry cannot be the prefix of any known pseudonym.
			// This delivers token-by-token streaming to the client rather than
			// buffering the full response, while preserving the fail-closed
			// guarantee: a pseudonym that is split across SSE event boundaries
			// by the LLM tokenizer is never emitted in pieces.
			//
			// The adapter runs BEFORE the restorer on each line, so the restorer
			// always sees OpenAI-shaped SSE regardless of the upstream provider.
			//
			// Fail-closed contract:
			//   - Protocol violations (tool_calls, duplicate data: in one event,
			//     content after finish_reason, upstream error object) → abort,
			//     nothing more emitted.
			//   - [DONE] with non-empty carry (truncated pseudonym) → abort.
			//   - scanner.Err() non-nil → abort (no partial restore emitted).
			//   - Aggregate input byte cap exceeded → abort (memory exhaustion guard).
			//
			// On terminal=true (clean [DONE] received), the loop is broken via
			// break (not early return) so that the post-stream usage-logging and
			// metrics code below still runs.
			restorer := pii.NewStreamRestorer(filter, model.ConcreteID())
			// streamAborted is true when the upstream failed - it triggers
			// breaker.RecordFailure().
			streamAborted := false
			// filterAborted is true when the PII filter ended the stream. It says
			// nothing about the health of the upstream and is breaker-neutral.
			filterAborted := false
			// adapterAborted is true when the adapter returned errStreamTransformAborted
			// and the abort event has already been emitted to the client. The
			// post-loop error-event block must not emit a second event in this case.
			adapterAborted := false
			// clientDisconnected (declared above) marks a client that hung up
			// mid-stream. This is not an upstream fault and must NOT be recorded
			// as a circuit-breaker failure.
			// piiTotalInputBytes tracks the total raw bytes read from the upstream
			// on the PII path. This guards against a malicious or malfunctioning
			// upstream that sends an unbounded stream, exhausting proxy heap.
			// We use maxRespBody as the cap (same limit as non-streaming buffered path).
			var piiTotalInputBytes int

			writeSSELines := func(lines [][]byte) bool {
				for _, b := range lines {
					if b == nil {
						if err := w.WriteByte('\n'); err != nil {
							return false
						}
						continue
					}
					if _, err := w.Write(b); err != nil {
						return false
					}
					if err := w.WriteByte('\n'); err != nil {
						return false
					}
					if err := w.Flush(); err != nil {
						// Flush failure means the client disconnected.
						return false
					}
				}
				return true
			}

			// terminalSeen becomes true when Push returns terminal=true (clean
			// [DONE] received from the upstream). A stream that ends via EOF
			// without ever seeing [DONE] is a truncated/incomplete response and
			// must NOT be recorded as a circuit-breaker success.

		piiScanLoop:
			for scanner.Scan() {
				line := scanner.Bytes()

				if firstChunk && bytes.HasPrefix(line, []byte("data:")) {
					t := int(time.Since(startTime).Milliseconds())
					ttftMS = &t
					firstChunk = false
					metrics.ProxyTTFTSeconds.WithLabelValues(model.Name).Observe(float64(t) / 1000)
				}

				// Aggregate input byte cap on RAW scanner bytes (+1 for the
				// stripped newline), BEFORE the adapter runs. Adapter-dropped
				// lines (nil return) still count against the cap: a provider that
				// sends unbounded keepalive/ping lines would otherwise bypass the
				// cap entirely and stream forever until the upstream timeout fires.
				piiTotalInputBytes += len(line) + 1
				if piiTotalInputBytes > maxRespBody {
					p.Log.LogAttrs(context.Background(), slog.LevelWarn,
						"pii: aggregate input stream size limit exceeded; stream aborted to prevent memory exhaustion")
					filterAborted = true
					break piiScanLoop
				}

				if adapter != nil {
					adaptedLines, terr := adapter.TransformStreamLine(line)
					if terr != nil {
						p.Log.LogAttrs(context.Background(), slog.LevelWarn,
							"pii: adapter stream transform error; stream aborted fail-closed")
						streamAborted = true
						adapterAborted = true
						if !clientDisconnected {
							writeStreamAbortEvent(w, "stream_transform_aborted")
							abortSent = true
						}
						break piiScanLoop
					}
					if len(adaptedLines) == 0 {
						continue // adapter says skip this line
					}
					for i, al := range adaptedLines {
						extractor.observe(al)

						// Inject a blank SSE event separator into the restorer before
						// each adapter output line after the first. An adapter may return
						// multiple data: lines from a single upstream line (e.g. Gemini
						// mixed text+functionCall chunk → text line + tool_calls line).
						// The StreamRestorer treats a second data: line without a preceding
						// blank separator as a protocol violation and aborts fail-closed.
						// Push of an empty slice always returns (nil, false, nil) — no
						// error handling is needed here.
						if i > 0 && len(al) > 0 {
							_, _, _ = restorer.Push([]byte{})
						}

						// Copy: scanner.Bytes() is reused; al may alias line.
						alCopy := make([]byte, len(al))
						copy(alCopy, al)

						outLines, terminal, pushErr := restorer.Push(alCopy)
						if pushErr != nil {
							p.Log.LogAttrs(context.Background(), slog.LevelWarn,
								"pii: incremental stream restore error; stream aborted to prevent pseudonym leak",
								slog.String("error", pushErr.Error()),
							)
							streamAborted = errors.Is(pushErr, pii.ErrUpstreamStream)
							filterAborted = !streamAborted
							break piiScanLoop
						}
						if len(outLines) > 0 {
							if !writeSSELines(outLines) {
								clientDisconnected = true
								break piiScanLoop
							}
						}
						if terminal {
							terminalSeen = true
							break piiScanLoop
						}
					}
					continue
				}
				extractor.observe(line)

				// Copy: scanner.Bytes() is reused on the next Scan call.
				lineCopy := make([]byte, len(line))
				copy(lineCopy, line)

				outLines, terminal, pushErr := restorer.Push(lineCopy)
				if pushErr != nil {
					p.Log.LogAttrs(context.Background(), slog.LevelWarn,
						"pii: incremental stream restore error; stream aborted to prevent pseudonym leak",
						slog.String("error", pushErr.Error()),
					)
					streamAborted = errors.Is(pushErr, pii.ErrUpstreamStream)
					filterAborted = !streamAborted
					break piiScanLoop
				}
				if len(outLines) > 0 {
					if !writeSSELines(outLines) {
						// The client disconnected mid-stream (write or flush
						// error). This is not an upstream fault — do not
						// penalise the circuit breaker.
						clientDisconnected = true
						break piiScanLoop
					}
				}
				if terminal {
					terminalSeen = true
					// Clean [DONE] received. Break — do NOT early-return —
					// so post-stream usage/metrics code below still executes.
					break piiScanLoop
				}
			}

			scanErr := scanner.Err()
			if scanErr != nil {
				p.Log.LogAttrs(context.Background(), slog.LevelWarn,
					"pii: stream scan error; stream aborted to prevent pseudonym leak",
					slog.String("error", ioErrCategory(scanErr)),
				)
				streamAborted = true
			}

			// Mark the stream as incomplete when it ended without a clean [DONE]
			// sentinel (abort or truncation, excluding client disconnects). This
			// propagates to the usage event status code so truncated streams are
			// not recorded as successful 200 events.
			if (streamAborted || filterAborted || !terminalSeen) && !clientDisconnected {
				streamIncomplete = true
			}

			// Synthesize a content-free SSE error event when the stream is
			// aborted by a PII policy violation, scanner error, timeout, or
			// EOF-without-[DONE] — but NOT after client disconnect (the client
			// is already gone), NOT after a write failure (the client is also
			// gone), and NOT when the adapter already emitted its own abort
			// event (adapterAborted). The error event is emitted WITHOUT a
			// trailing [DONE] so that clients that ignore the error object read
			// an incomplete stream (correct signal) rather than a successful one.
			// Never flush carry bytes before or alongside the error event.
			if !clientDisconnected && !adapterAborted && streamIncomplete {
				const piiErrorEvent = "data: {\"error\":{\"message\":\"response withheld by PII policy\",\"type\":\"pii_restore_aborted\",\"code\":\"pii_restore_aborted\"}}"
				_, _ = w.WriteString(piiErrorEvent)
				_ = w.WriteByte('\n')
				_ = w.WriteByte('\n')
				_ = w.Flush()
				abortSent = true
			}

			if breaker != nil {
				switch {
				case streamAborted:
					breaker.RecordFailure()
				case filterAborted, clientDisconnected:
					// The filter ended the stream or the client hung up: neither
					// success nor failure on the upstream side, but the
					// reservation Allow() took for this request (if any) must
					// still be released so a future request can probe again. See
					// RecordNeutral's godoc.
					breaker.RecordNeutral()
				case !terminalSeen:
					// Upstream closed the connection without sending [DONE].
					// This is a truncated response — treat as upstream failure.
					p.Log.LogAttrs(context.Background(), slog.LevelWarn,
						"pii: upstream stream ended without [DONE] sentinel; treating as failure")
					breaker.RecordFailure()
				default:
					breaker.RecordSuccess()
				}
				breaker = nil
			}
			_ = w.Flush()
		} else {
			// Non-buffered path: per-line passthrough with no PII overhead.
			//
			// plainAborted tracks adapter-abort: the abort branch below
			// already writes exactly one abort event and records the
			// breaker failure inline, so the post-loop classification must
			// not touch either again.
			//
			// clientDisconnected tracks a write/newline/flush failure — the
			// client is already gone. It is checked FIRST in the
			// classification below because a write failure can race with a
			// pending scanner error (the upstream tearing down and the
			// client vanishing can surface as concurrent failures) and must
			// win: there is nobody left to receive an abort event either way.
			// It can also be set RETROACTIVELY, after the loop, when a
			// scanner error (or an EOF without [DONE]) leads the
			// classification below to attempt delivering the abort event and
			// that delivery itself fails — that outcome means the client was
			// already gone, so it is reclassified as a disconnect rather than
			// left as an "incomplete stream the client was notified about."
			//
			// terminalSeen mirrors the PII path's field of the same name. In the
			// adapter branch it becomes true after a synthesized [DONE] event is
			// written; in raw passthrough it becomes true only after the complete
			// event containing the sole "data: [DONE]" field and its separator are
			// flushed. A write failure while delivering either is a disconnect,
			// not a completion. The loop then stops so later upstream activity
			// cannot downgrade an already-completed stream.
			plainAborted := false
			// policyAborted is true when nativeRestorer rejected the stream
			// (protocol violation, pseudonym that cannot be restored safely, size
			// cap). A content-free error event is written and nothing more.
			policyAborted := false
			// upstreamBroken narrows policyAborted to a stream the restorer
			// ended because the upstream sent an event that is not JSON.
			upstreamBroken := false
			// restoredBytes counts the raw upstream bytes fed to nativeRestorer.
			restoredBytes := 0
			// restorerTerminal is true when nativeRestorer emitted the terminal
			// event of the stream.
			restorerTerminal := false

		plainScanLoop:
			for scanner.Scan() {
				line := scanner.Bytes()
				if firstChunk && bytes.HasPrefix(line, []byte("data: ")) {
					t := int(time.Since(startTime).Milliseconds())
					ttftMS = &t
					firstChunk = false
					metrics.ProxyTTFTSeconds.WithLabelValues(model.Name).Observe(float64(t) / 1000)
				}

				if adapter != nil {
					adaptedLines, terr := adapter.TransformStreamLine(line)
					if terr != nil {
						p.Log.LogAttrs(context.Background(), slog.LevelWarn,
							"streaming: adapter stream transform error; stream aborted fail-closed")
						if writeStreamAbortEvent(w, "stream_transform_aborted") {
							plainAborted, abortSent = true, true
							streamIncomplete = true
							if breaker != nil {
								breaker.RecordFailure()
								breaker = nil
							}
						} else {
							// The abort event itself failed to reach the client —
							// it is already gone. Reclassify as a disconnect so
							// the post-loop switch's precedence (disconnect wins
							// over everything) applies, mirroring case 4 below.
							clientDisconnected = true
						}
						break plainScanLoop
					}
					if len(adaptedLines) == 0 {
						continue plainScanLoop
					}
					// Each adapted output line is written as a self-contained SSE
					// event: the line itself followed by "\n\n" (the SSE event
					// terminator). Forwarded upstream blank lines (event separators)
					// are skipped — they are now redundant because every event
					// self-terminates.
					//
					// This model is byte-identical for the normal single-line case:
					//   upstream: "data:{a}\n" + "\n"
					//   old:      write "data:{a}\n" then forward blank as "\n"  → "data:{a}\n\n"
					//   new:      write "data:{a}\n\n", skip blank               → "data:{a}\n\n"
					//
					// It also correctly terminates multi-output lines (Gemini
					// text+functionCall → two lines), [DONE] from a blank-input
					// adapter transform (Gemini doneSent), and the abort event
					// injected by writeStreamAbortEvent (which already ends in \n\n).
					for _, al := range adaptedLines {
						if len(al) == 0 {
							// Forwarded upstream blank line is the old event
							// delimiter — skip it; the preceding event already
							// self-terminated with \n\n.
							continue
						}
						extractor.observe(al)
						if _, err := w.Write(al); err != nil {
							clientDisconnected = true
							break plainScanLoop
						}
						if _, err := w.WriteString("\n\n"); err != nil {
							clientDisconnected = true
							break plainScanLoop
						}
						if err := w.Flush(); err != nil {
							clientDisconnected = true
							break plainScanLoop
						}
						// The line and its "\n\n" event terminator were fully
						// written and flushed — only now is it safe to record
						// the terminal. Nothing after [DONE] may be processed
						// or written, so stop scanning immediately.
						if bytes.Equal(al, doneLine) {
							terminalSeen = true
							break plainScanLoop
						}
					}
					continue plainScanLoop
				}
				// Raw passthrough (no adapter transform): preserve the upstream
				// event structure line-for-line. In particular, several data fields,
				// metadata fields, and comments may all belong to one event and must
				// not be separated by proxy-inserted blank lines. With ScanLines,
				// LF-framed streams are forwarded byte-for-byte, CRLF is normalized
				// to LF, and lone-CR framing is not supported.
				//
				// A native stream whose request was pseudonymized goes through
				// nativeRestorer instead: it re-emits whole events, so the
				// upstream lines are fed to it and its output is written.
				if len(line) > 0 {
					rawEventOpen = true
					fieldName, _, _ := bytes.Cut(line, []byte(":"))
					if bytes.Equal(fieldName, []byte("data")) {
						rawEventDataLines++
						if bytes.Equal(line, doneLine) {
							rawEventHasDoneLine = true
						}
					}
					if nat != nil {
						nat.observe(line)
					} else {
						extractor.observe(line)
					}
				}

				if nativeRestorer != nil {
					restoredBytes += len(line) + 1
					if restoredBytes > maxRespBody {
						p.Log.LogAttrs(context.Background(), slog.LevelWarn,
							"pii: aggregate input stream size limit exceeded; stream aborted to prevent memory exhaustion")
						policyAborted = true
						break plainScanLoop
					}
					outLines, restorerDone, pushErr := nativeRestorer.Push(line)
					if pushErr != nil {
						p.Log.LogAttrs(context.Background(), slog.LevelWarn,
							"pii: native stream restore error; stream aborted to prevent pseudonym leak",
							slog.String("error", pushErr.Error()),
						)
						policyAborted = true
						upstreamBroken = errors.Is(pushErr, pii.ErrUpstreamStream)
						break plainScanLoop
					}
					if !writeNativeLines(w, outLines) {
						clientDisconnected = true
						break plainScanLoop
					}
					restorerTerminal = restorerTerminal || restorerDone
				} else {
					if _, err := w.Write(line); err != nil {
						clientDisconnected = true
						break plainScanLoop
					}
					if err := w.WriteByte('\n'); err != nil {
						clientDisconnected = true
						break plainScanLoop
					}
					if err := w.Flush(); err != nil {
						clientDisconnected = true
						break plainScanLoop
					}
					terminal := rawEventDataLines == 1 && rawEventHasDoneLine
					if nat != nil {
						terminal = nat.pending != termNone
						if terminal {
							nativeKind = nat.pending
						}
					}
					answered = terminal
				}

				if len(line) == 0 {
					isTerminalEvent := rawEventOpen && rawEventDataLines == 1 && rawEventHasDoneLine
					if nat != nil {
						// Native streams end on their own terminal event; a
						// trailing [DONE] is neither required nor meaningful.
						kind := nat.endEvent()
						if kind == termNone && restorerTerminal {
							// The restorer ended the stream on an event the usage
							// observer did not classify: treat it as a failure.
							kind = termFailed
						}
						isTerminalEvent = rawEventOpen && kind != termNone
						if isTerminalEvent {
							nativeKind = kind
						}
					}
					rawEventOpen = false
					rawEventDataLines = 0
					rawEventHasDoneLine = false
					if isTerminalEvent {
						terminalSeen = true
						break plainScanLoop
					}
				}
			}

			// EOF or a scanner error can arrive after a non-blank line. Close
			// that event before classification so any injected abort event starts
			// at a fresh boundary. A lone [DONE] event becomes terminal only after
			// this successfully writes and flushes its missing separator.
			if adapter == nil && !clientDisconnected && !terminalSeen && !policyAborted && rawEventOpen {
				closed := true
				if nativeRestorer != nil {
					// The restorer re-emits whole events: a blank line completes
					// and flushes the last one.
					outLines, restorerDone, pushErr := nativeRestorer.Push(nil)
					switch {
					case pushErr != nil:
						p.Log.LogAttrs(context.Background(), slog.LevelWarn,
							"pii: native stream restore error; stream aborted to prevent pseudonym leak",
							slog.String("error", pushErr.Error()),
						)
						policyAborted = true
						upstreamBroken = errors.Is(pushErr, pii.ErrUpstreamStream)
						closed = false
					case !writeNativeLines(w, outLines):
						clientDisconnected = true
						closed = false
					default:
						restorerTerminal = restorerTerminal || restorerDone
					}
				} else if err := w.WriteByte('\n'); err != nil {
					clientDisconnected = true
					closed = false
				} else if err := w.Flush(); err != nil {
					clientDisconnected = true
					closed = false
				}
				if closed {
					if nat != nil {
						kind := nat.endEvent()
						if kind == termNone && restorerTerminal {
							kind = termFailed
						}
						if kind != termNone {
							nativeKind = kind
							terminalSeen = true
						}
					} else if rawEventDataLines == 1 && rawEventHasDoneLine {
						terminalSeen = true
					}
				}
			}

			// The client hung up mid-stream on a native endpoint: keep reading the
			// upstream without writing, so the usage that arrives with the
			// terminal event is still captured and charged. The read is bounded by
			// nativeDisconnectDrain; the stream timer above bounds it by the
			// remaining stream deadline.
			//
			// The same drain runs after a PII policy abort, which also stops the
			// forwarding while the upstream has already consumed the tokens.
			if (clientDisconnected || policyAborted) && nat != nil && !terminalSeen {
				// Free a half-open probe slot now rather than after the drain.
				// A client disconnect is a neutral outcome; clearing breaker
				// keeps the switch below from recording a second one. A policy
				// abort is recorded by that switch.
				if clientDisconnected && breaker != nil {
					breaker.RecordNeutral()
					breaker = nil
				}
				drainTimer := time.AfterFunc(nativeDisconnectDrain, cancelUpstream)
				for scanner.Scan() {
					line := scanner.Bytes()
					if len(line) == 0 {
						if nat.endEvent() != termNone {
							break
						}
						continue
					}
					nat.observe(line)
				}
				drainTimer.Stop()
			}

			// scanErr is logged unconditionally for observability whenever
			// non-nil, independent of how it is ultimately classified below.
			scanErr := scanner.Err()
			if scanErr != nil {
				p.Log.LogAttrs(context.Background(), slog.LevelWarn,
					"streaming scan error",
					slog.String("error", ioErrCategory(scanErr)),
				)
			}

			// Classify how the scan loop ended, in strict precedence order.
			// Exactly one case applies; see the field comments above the loop
			// for the reasoning behind the ordering.
			switch {
			case clientDisconnected:
				// Case 1: the client is already gone (a write, newline, or
				// flush failed). This takes precedence over everything else,
				// including a pending scanner error, because a write failure
				// racing with an upstream read error is still fundamentally a
				// disconnect — there is nobody left to receive an abort
				// event. No abort event is written; streamIncomplete is left
				// untouched here (a disconnect has its own usage semantics,
				// handled by the breaker switch below, not the incomplete/502
				// path).

			case policyAborted:
				// Case 1b: nativeRestorer refused to forward the stream. A
				// content-free error event ends it; the breaker records it as
				// neutral below.
				if writeFormatPIIAbortEvent(w, format) {
					streamIncomplete, abortSent = true, true
				} else {
					clientDisconnected = true
				}

			case plainAborted:
				// Case 2: the adapter transform reported
				// errStreamTransformAborted. The abort branch above already
				// wrote exactly one abort event, set streamIncomplete, and
				// recorded the breaker failure — nothing more to do here.

			case terminalSeen:
				// Case 3: a clean "data: [DONE]" line was actually written to
				// the client. The stream completed successfully. The scan
				// loop broke out the instant [DONE] was flushed, so nothing
				// the upstream does afterward (e.g. tearing the connection
				// down immediately after its final event) is ever observed
				// here: no abort event, no downgrade.

			default:
				// Case 4: the loop ended without ever writing [DONE] to the
				// client — either scanner.Err() reports a genuine error
				// (stream-duration timeout firing and cancelling the upstream
				// context — see streamTimer above — upstream reset, or
				// malformed framing) or the upstream closed the connection
				// cleanly without ever sending [DONE] (a silently truncated
				// response; bufio.Scanner treats EOF as terminal but never
				// reports it via Err, so scanErr is nil in that sub-case too).
				// Both are incomplete from the client's perspective, so we
				// attempt to deliver the same content-free abort event the
				// PII path already emits for this failure class.
				//
				// Framing invariant: upstream blank separators are forwarded, and
				// an event still open at EOF/error is explicitly closed above. The
				// abort event therefore always starts at a fresh SSE event boundary.
				if writeFormatAbortEvent(w, format, "stream_incomplete") {
					streamIncomplete, abortSent = true, true
				} else {
					// The client turned out to already be gone by the time we
					// tried to deliver the abort event — e.g. it disconnected
					// at the same moment the scanner hit its own error. This
					// is a disconnect, not a truncated response the client
					// was actually told about: reclassify as case 1 so the
					// breaker switch below records neither success nor
					// failure, and the stream is not marked incomplete for a
					// notification nobody received.
					//
					// This reclassification is best-effort by nature: a write to
					// an already-departed client frequently still succeeds
					// because the bytes only reach a socket buffer, so the
					// failure is not observable here. Such a request is then
					// recorded as incomplete (502) with a breaker failure even
					// though nobody was listening. That mislabels a rare race in
					// metrics only - no content is affected - and detecting it
					// reliably is not possible at this layer, which is why no
					// test covers that particular interleaving.
					clientDisconnected = true
				}
			}

			// A native stream that ended on an upstream-reported failure or an
			// incomplete response was delivered to the client verbatim, so no abort
			// event is added, but the usage event must not claim success.
			if terminalSeen && (nativeKind == termFailed || nativeKind == termIncomplete) {
				streamIncomplete = true
			}
			nativeOK = terminalSeen && nativeKind == termOK

			if breaker != nil && !plainAborted {
				switch {
				case terminalSeen && nativeKind == termFailed, upstreamBroken:
					breaker.RecordFailure()
				case terminalSeen && nativeKind == termIncomplete:
					// The upstream answered normally but stopped early (for
					// example at its output token limit): not an upstream fault.
					breaker.RecordNeutral()
				case clientDisconnected, policyAborted:
					// Client hung up, or the PII filter ended the stream:
					// neither success nor failure on the upstream side, but the
					// reservation Allow() took for this request (if any) must
					// still be released so a future request can probe again.
					// See RecordNeutral's godoc.
					breaker.RecordNeutral()
				case terminalSeen:
					breaker.RecordSuccess()
				default:
					// Scanner error before [DONE], or a clean EOF that never
					// reached [DONE] — treat as an upstream failure.
					breaker.RecordFailure()
				}
				breaker = nil
			}
		}

		if p.UsageLogger != nil {
			streamUI := streamUsage()
			if rep, ok := adapter.(usageAnomalyReporter); ok {
				if zero, present := rep.ZeroInputUsageReported(); zero {
					p.Log.LogAttrs(context.Background(), slog.LevelWarn, "upstream reported zero input tokens",
						slog.String("model", model.Name),
						slog.String("provider", usedDep.Provider),
						slog.String("deployment", usedDep.Name),
						slog.Bool("usage_present", present),
						slog.String("request_id", requestID),
						slog.Int("completion_tokens", streamUI.CompletionTokens),
						slog.Bool("stream", true),
					)
				}
			}
			streamUI = normalizeRerankScoreUsage(upstreamPath, streamUI)
			if nativeOK && streamUI == (UsageInfo{}) {
				p.warnNoNativeUsage(model.Name, requestID, format)
			}
			durationMS := int(time.Since(startTime).Milliseconds())
			// Use the upstream HTTP status for successful, complete streams. For
			// aborted or truncated streams (no clean [DONE]) log StatusBadGateway
			// so the usage record reflects that the stream did not complete
			// successfully. Token counts are preserved: the upstream consumed those
			// tokens regardless of whether the response reached the client intact.
			eventStatusCode := respStatusCode
			if streamIncomplete {
				eventStatusCode = http.StatusBadGateway
			}
			// Stored PII counts cover requests whose upstream answered 2xx and
			// whose stream completed.
			piiCounts := filter.Counts()
			if streamIncomplete || respStatusCode < 200 || respStatusCode >= 300 {
				piiCounts = pii.TypeCounts{}
			}
			recorded = true
			p.logUsageEvent(keyInfo, servedModel(model, usedDep), streamUI, durationMS, ttftMS, eventStatusCode, requestID, requestedModelName, piiCounts)
		}

		metrics.ProxyDurationSeconds.WithLabelValues(model.Name, "true").Observe(time.Since(startTime).Seconds())
	})
}

// handleBufferedResponse reads the full upstream response body, validates its
// size, applies any adapter transformation, then sends the status, headers, and
// body to the client. Usage is logged asynchronously on success.
// requestedModelName is the canonical name the client originally asked for;
// it may differ from model.Name when a fallback was activated.
// filter may be nil when PII anonymization is disabled.
func (p *ProxyHandler) handleBufferedResponse(c fiber.Ctx, resp *http.Response, model Model, keyInfo *auth.KeyInfo, adapter Adapter, usedDep Deployment, startTime time.Time, requestID string, requestedModelName string, maxResponseBody int, filter *pii.Filter) error {
	upstreamPath := path.Clean(strings.TrimPrefix(c.Path(), "/v1/"))
	format := formatForPath(upstreamPath)

	// Content-Length pre-check: fast-reject optimization to avoid allocating
	// memory for obviously oversized responses. Not the security boundary —
	// io.LimitReader on the next line handles chunked/unknown-length responses.
	if resp.ContentLength > 0 && resp.ContentLength > int64(maxResponseBody) {
		_ = resp.Body.Close() // body unread; error irrelevant on early reject
		return apierror.SendProxy(c, fiber.StatusBadGateway,
			"upstream_response_too_large", "upstream response exceeds size limit")
	}

	// Read the entire response body up to limit+1 bytes. Reading one byte
	// beyond the limit lets us distinguish "exactly at limit" from "over limit"
	// without needing to know the Content-Length in advance.
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxResponseBody)+1))
	_ = resp.Body.Close() // body fully consumed; close error is irrelevant
	if err != nil {
		p.Log.LogAttrs(c.Context(), slog.LevelWarn, "failed to read upstream response",
			slog.String("error", ioErrCategory(err)),
		)
		return apierror.SendProxy(c, fiber.StatusBadGateway,
			"upstream_unavailable", "failed to read upstream response")
	}

	if len(responseBody) > maxResponseBody {
		return apierror.SendProxy(c, fiber.StatusBadGateway,
			"upstream_response_too_large", "upstream response exceeds size limit")
	}

	// Set status and copy headers after body validation so we never send a
	// 200 OK followed by a truncated or oversized body.
	c.Status(resp.StatusCode)
	copyResponseHeaders(c, resp)

	// Transform the body if an adapter is present and the response is
	// successful. Error responses (4xx/5xx) are forwarded unchanged so that
	// provider-specific error details reach the client, unless the adapter
	// implements upstreamErrorMapper: then the body is replaced by the mapped
	// apierror envelope and the status code stays unchanged.
	//
	// usageBody tracks which body to pass to extractUsage. Anthropic (and
	// other non-OpenAI adapters) use provider-specific field names
	// (e.g. input_tokens/output_tokens) that only become OpenAI-shaped
	// (prompt_tokens/completion_tokens) AFTER TransformResponse. For adapter
	// paths we therefore extract usage from finalBody (post-transform).
	// For passthrough providers the raw upstream body is already OpenAI-shaped,
	// so usageBody stays as responseBody.
	var finalBody []byte
	var usageBody []byte
	if mapper, ok := adapter.(upstreamErrorMapper); ok && (resp.StatusCode < 200 || resp.StatusCode >= 300) {
		// The upstream error body is not apierror-shaped. Map it to the
		// proxy's error envelope; the status code is left unchanged so
		// retry, cooldown and breaker decisions keep using the raw status.
		code, message := mapper.MapUpstreamError(resp.StatusCode, resp.Header, responseBody)
		mapped, mapErr := jsonx.Marshal(apierror.Response{Error: apierror.Detail{
			Code:      code,
			Message:   message,
			RequestID: apierror.RequestIDFromCtx(c),
		}})
		if mapErr != nil {
			return apierror.SendProxy(c, fiber.StatusBadGateway, "upstream_error", "failed to map upstream error")
		}
		c.Set("Content-Type", "application/json")
		finalBody = mapped
		usageBody = mapped
	} else if adapter != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var transformErr error
		finalBody, transformErr = adapter.TransformResponse(responseBody)
		if transformErr != nil {
			p.Log.LogAttrs(c.Context(), slog.LevelWarn, "adapter transform response failed",
				slog.String("provider", model.Provider),
				slog.String("model", model.Name),
				slog.String("error", transformErrCategory(transformErr)),
			)
			return apierror.SendProxy(c, fiber.StatusBadGateway, "upstream_error", "failed to transform response from provider")
		}
		usageBody = finalBody // post-transform = OpenAI-shaped
	} else {
		finalBody = responseBody
		usageBody = responseBody // already OpenAI-shaped
	}

	// PII restore: replace pseudonyms with original values on all responses,
	// including 4xx and 5xx. Provider error messages sometimes echo back
	// parts of the request (e.g. the model name or request fields); if a
	// pseudonym appears in an error body, the client must see the original
	// value. Restoring on non-2xx is a no-op when the provider did not echo
	// any pseudonym — and when it did, restoring is the correct behaviour.
	// filter.Touched() guards against the cost of building the Replacer on
	// requests where no PII was detected.
	//
	// Bodies are restored value by value (see Filter.RestoreNative and
	// Filter.RestoreChat), so an original that needs JSON escaping leaves the
	// document intact. Native bodies also keep provider-signed reasoning content.
	if filter != nil && filter.Touched() {
		if format.native() {
			restored, restoreErr := filter.RestoreNative(finalBody)
			if restoreErr != nil {
				p.Log.LogAttrs(c.Context(), slog.LevelWarn,
					"pii: native response withheld; restore failed",
					slog.String("model", model.Name),
				)
				return apierror.SendProxy(c, fiber.StatusBadGateway,
					"pii_restore_aborted", "response withheld by PII policy")
			}
			finalBody = restored
		} else {
			finalBody = filter.RestoreChat(finalBody)
		}
	}

	if err := c.Send(finalBody); err != nil {
		return err
	}

	// count_tokens performs no generation: it produces no usage event, so no
	// cost is recorded and no token budget is charged. The request itself was
	// already counted by the rate limiter.
	if p.UsageLogger != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 && upstreamPath != messagesCountTokensPath {
		var ui UsageInfo
		if format.native() {
			ui = usageFromNativeBody(format, usageBody)
			if ui == (UsageInfo{}) {
				p.warnNoNativeUsage(model.Name, requestID, format)
			}
		} else {
			ui = normalizeRerankScoreUsage(upstreamPath, extractUsage(usageBody))
		}
		durationMS := int(time.Since(startTime).Milliseconds())
		// For non-streaming responses TTFT equals total duration: the entire
		// response body is the first (and only) "token delivery".
		ttftMS := durationMS
		if rep, ok := adapter.(usageAnomalyReporter); ok {
			if zero, present := rep.ZeroInputUsageReported(); zero {
				p.Log.LogAttrs(c.Context(), slog.LevelWarn, "upstream reported zero input tokens",
					slog.String("model", model.Name),
					slog.String("provider", usedDep.Provider),
					slog.String("deployment", usedDep.Name),
					slog.Bool("usage_present", present),
					slog.String("request_id", requestID),
					slog.Int("completion_tokens", ui.CompletionTokens),
					slog.Bool("stream", false),
				)
			}
		}
		p.logUsageEvent(keyInfo, servedModel(model, usedDep), ui, durationMS, &ttftMS, resp.StatusCode, requestID, requestedModelName, filter.Counts())
	} else if p.UsageLogger != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// count_tokens writes no usage event, but an anonymized request is still
		// a forwarded one: its PII counts are stored on their own.
		p.logPIICounts(keyInfo, servedModel(model, usedDep), filter.Counts())
	}

	metrics.ProxyDurationSeconds.WithLabelValues(model.Name, "false").Observe(time.Since(startTime).Seconds())

	return nil
}

// logUsageEvent builds and enqueues a usage.Event. It is a no-op when keyInfo
// is nil (unauthenticated request, or auth middleware not wired).
// ttftMS is the time-to-first-token in milliseconds; nil for non-streaming paths
// where the whole response arrives at once.
// requestID is the per-request trace ID from the request ID middleware; it must
// be captured from the Fiber context before Handle returns because the context
// is recycled by fasthttp after the handler exits.
// piiCounts is the number of PII values replaced in the forwarded body, per type;
// zero when anonymization did not apply to the hop that answered.
// requestedModelName is the canonical name the client originally asked for; equal
// to model.ConcreteID() when no fallback occurred. Usage events record the
// concrete model id (the requested id for a pattern entry); metrics keep the
// entry name so label cardinality stays bounded.
func (p *ProxyHandler) logUsageEvent(keyInfo *auth.KeyInfo, model Model, ui UsageInfo, durationMS int, ttftMS *int, statusCode int, requestID string, requestedModelName string, piiCounts pii.TypeCounts) {
	if keyInfo == nil {
		return
	}

	var cost *float64
	pricing := model.Pricing
	if pricing.InputPer1M > 0 || pricing.OutputPer1M > 0 || pricing.CachedInputPer1M > 0 || pricing.CacheWritePer1M > 0 {
		// Fall back to the base input rate for either cache bucket when its
		// dedicated price is unconfigured (zero). Pricing a configured bucket
		// at zero just because the rate was never set would silently
		// under-report cost, so the base input rate is the safe default
		// rather than free.
		cachedReadRate := pricing.CachedInputPer1M
		if cachedReadRate == 0 {
			cachedReadRate = pricing.InputPer1M
		}
		cacheWriteRate := pricing.CacheWritePer1M
		if cacheWriteRate == 0 {
			cacheWriteRate = pricing.InputPer1M
		}
		// fresh is the portion of PromptTokens that is neither a cache read
		// nor a cache write. Clamped at zero in case an upstream reports
		// cache buckets that add up to more than PromptTokens.
		fresh := ui.PromptTokens - ui.CachedReadTokens - ui.CacheWriteTokens
		if fresh < 0 {
			fresh = 0
		}
		c := float64(fresh)/1_000_000*pricing.InputPer1M +
			float64(ui.CachedReadTokens)/1_000_000*cachedReadRate +
			float64(ui.CacheWriteTokens)/1_000_000*cacheWriteRate +
			float64(ui.CompletionTokens)/1_000_000*pricing.OutputPer1M
		cost = &c
	}

	var tps *float64
	if durationMS > 0 && ui.CompletionTokens > 0 {
		t := float64(ui.CompletionTokens) / (float64(durationMS) / 1000.0)
		tps = &t
	}

	p.UsageLogger.Log(usage.Event{
		KeyID:              keyInfo.ID,
		BudgetKeyID:        keyInfo.BudgetKeyID,
		KeyType:            keyInfo.KeyType,
		OrgID:              keyInfo.OrgID,
		TeamID:             keyInfo.TeamID,
		UserID:             keyInfo.UserID,
		ServiceAccountID:   keyInfo.ServiceAccountID,
		ModelName:          model.ConcreteID(),
		RequestedModelName: requestedModelName,
		PIIModelName:       model.Name,
		PromptTokens:       ui.PromptTokens,
		CompletionTokens:   ui.CompletionTokens,
		TotalTokens:        ui.TotalTokens,
		CachedReadTokens:   ui.CachedReadTokens,
		CacheWriteTokens:   ui.CacheWriteTokens,
		CostEstimate:       cost,
		DurationMS:         durationMS,
		TTFT_MS:            ttftMS,
		TokensPerSecond:    tps,
		StatusCode:         statusCode,
		RequestID:          requestID,
		TokenRateScopes:    scopeLimitsFromKeyInfo(keyInfo).TokenRateScopes(scopesFromKeyInfo(keyInfo)),
		PIICounts:          piiCounts,
	})

	metrics.TokensTotal.WithLabelValues(model.Name, "prompt").Add(float64(ui.PromptTokens))
	metrics.TokensTotal.WithLabelValues(model.Name, "completion").Add(float64(ui.CompletionTokens))
	metrics.TokensTotal.WithLabelValues(model.Name, "cached_read").Add(float64(ui.CachedReadTokens))
	metrics.TokensTotal.WithLabelValues(model.Name, "cache_write").Add(float64(ui.CacheWriteTokens))
}

// logPIICounts enqueues the PII counts of a request that has no usage event.
// It is a no-op without keyInfo or without counts.
func (p *ProxyHandler) logPIICounts(keyInfo *auth.KeyInfo, model Model, counts pii.TypeCounts) {
	if keyInfo == nil || counts.Total() == 0 {
		return
	}
	p.UsageLogger.Log(usage.Event{
		OrgID:        keyInfo.OrgID,
		TeamID:       keyInfo.TeamID,
		PIIModelName: model.Name,
		PIICounts:    counts,
		PIIOnly:      true,
	})
}

// servedModel returns m with the provider of the deployment that served the
// request, so a price lookup uses the provider that actually answered.
func servedModel(m Model, dep Deployment) Model {
	if dep.Provider != "" {
		m.Provider = dep.Provider
	}
	return m
}

// deploymentKey returns the circuit breaker / health-checker lookup key for a
// deployment. It mirrors router.DeploymentKey; the duplication avoids the
// import cycle that arises from proxy ↔ router mutual imports.
func deploymentKey(modelName, deploymentName string) string {
	if deploymentName == modelName {
		return modelName
	}
	return modelName + "/" + deploymentName
}

// applyDeployment overlays the endpoint fields from dep onto model in-place.
// It is safe to call on a copy returned by resolveModel because that copy has
// its own backing arrays and no pointer aliasing with the registry's internal
// state.
func applyDeployment(model *Model, dep Deployment) {
	model.Provider = dep.Provider
	model.BaseURL = dep.BaseURL
	model.APIKey = dep.APIKey
	model.AzureDeployment = dep.AzureDeployment
	model.AzureAPIVersion = dep.AzureAPIVersion
	model.GCPProject = dep.GCPProject
	model.GCPLocation = dep.GCPLocation
	model.Region = dep.Region
	model.BedrockModelID = dep.BedrockModelID
	model.BedrockAuth = dep.BedrockAuth
	model.BedrockRoleARN = dep.BedrockRoleARN
}

// isRetryable reports whether an HTTP status code from an upstream response
// should cause the proxy to attempt the next deployment candidate. 5xx errors
// indicate a server-side problem that a different backend may not share.
// 4xx errors are client errors that will recur regardless of which deployment
// is used, so they are not retried.
//
// isRetryable is deliberately kept separate from isRateLimited even though
// callers usually OR the two together to decide whether to try the next
// candidate: the two carry different circuit-breaker semantics. A 5xx means
// the deployment itself is broken and must count as a circuit-breaker
// failure; a 429 (see isRateLimited) means the deployment is healthy but
// temporarily throttled and must never trip or reset the circuit breaker —
// it is tracked separately via the cooldown registry instead.
func isRetryable(statusCode int) bool {
	return statusCode == http.StatusInternalServerError ||
		statusCode == http.StatusBadGateway ||
		statusCode == http.StatusServiceUnavailable ||
		statusCode == http.StatusGatewayTimeout
}

// isRateLimited reports whether an HTTP status code from an upstream response
// is a rate-limit rejection (429). See isRetryable's godoc for why this is a
// distinct predicate rather than folded into isRetryable.
func isRateLimited(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests
}

// defaultRateLimitCooldown and maxRateLimitCooldown govern how long a
// deployment is parked in the cooldown registry after returning HTTP 429.
// Neither is configurable in v1.
const (
	// defaultRateLimitCooldown is applied when the upstream response carries
	// no usable Retry-After / retry-after-ms hint. A few seconds is enough to
	// skip the deployment for the next handful of requests without assuming a
	// specific rate-limit window when the upstream did not say one.
	defaultRateLimitCooldown = 3 * time.Second

	// maxRateLimitCooldown caps the cooldown even when the upstream requests
	// a much longer wait (e.g. "Retry-After: 3600"). A single 429 response
	// must never park a deployment for anywhere close to that long; one
	// minute is a generous upper bound that still meaningfully deprioritizes
	// the deployment without contributing to an hour of reduced capacity.
	maxRateLimitCooldown = 60 * time.Second

	// maxRateLimitCooldownMs and maxRateLimitCooldownSecs are
	// maxRateLimitCooldown expressed in the unit of the corresponding
	// Retry-After header. Both are compile-time constant expressions (no
	// runtime division), used by retryAfterOrDefault to bounds-check a
	// parsed header value BEFORE multiplying it into a time.Duration —
	// multiplying an attacker- or upstream-controlled integer first and
	// clamping afterwards lets a large-enough value overflow int64 and wrap
	// to a negative duration, which is exactly the failure clampCooldown
	// cannot recover from.
	maxRateLimitCooldownMs   = int64(maxRateLimitCooldown / time.Millisecond)
	maxRateLimitCooldownSecs = int64(maxRateLimitCooldown / time.Second)
)

// retryAfterOrDefault returns the cooldown duration to apply for a 429
// response. It reads the standard Retry-After header (RFC 7231), supporting
// both the delta-seconds form ("120") and the HTTP-date form ("Fri, 31 Dec
// 1999 23:59:59 GMT"), and the OpenAI-specific "retry-after-ms" header
// (milliseconds) as a higher-resolution alternative, preferring the latter
// when both are present. When neither header is present or parseable,
// defaultRateLimitCooldown is used.
//
// The result is always within [0, maxRateLimitCooldown]. Header values are
// parsed as 64-bit integers and bounds-checked against maxRateLimitCooldown
// (expressed in the header's own unit) before the multiplication that
// converts them into a time.Duration, so a value large enough to otherwise
// overflow int64 — e.g. "Retry-After: 9999999999" or a comparably large
// "retry-after-ms" — clamps to maxRateLimitCooldown directly instead of
// silently wrapping to a negative duration.
//
// A positive decimal value too large for strconv.ParseInt to represent at
// all (i.e. larger than math.MaxInt64) also clamps to maxRateLimitCooldown,
// via isPositiveRangeOverflow, rather than falling through to HTTP-date
// parsing (which would fail) and then the default cooldown — that fallback
// would silently ignore an upstream that unambiguously asked for a very long
// cooldown. A negative value that overflows (below math.MinInt64) is
// nonsensical input and keeps falling through to the existing behavior.
func retryAfterOrDefault(resp *http.Response) time.Duration {
	if resp == nil {
		return defaultRateLimitCooldown
	}

	if ms := resp.Header.Get("retry-after-ms"); ms != "" {
		trimmed := strings.TrimSpace(ms)
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			if n >= 0 {
				if n > maxRateLimitCooldownMs {
					return maxRateLimitCooldown
				}
				return clampCooldown(time.Duration(n) * time.Millisecond)
			}
		} else if isPositiveRangeOverflow(trimmed, err) {
			return maxRateLimitCooldown
		}
	}

	ra := resp.Header.Get("Retry-After")
	if ra == "" {
		return defaultRateLimitCooldown
	}
	trimmedRA := strings.TrimSpace(ra)
	if secs, err := strconv.ParseInt(trimmedRA, 10, 64); err == nil {
		if secs >= 0 {
			if secs > maxRateLimitCooldownSecs {
				return maxRateLimitCooldown
			}
			return clampCooldown(time.Duration(secs) * time.Second)
		}
	} else if isPositiveRangeOverflow(trimmedRA, err) {
		return maxRateLimitCooldown
	}
	if when, err := http.ParseTime(ra); err == nil {
		return clampCooldown(time.Until(when))
	}

	return defaultRateLimitCooldown
}

// isPositiveRangeOverflow reports whether err is the strconv.ErrRange range
// error produced by parsing s (already trimmed) as a positive decimal
// integer literal that does not fit in an int64. strconv.ParseInt returns
// ErrRange both for positive values above math.MaxInt64 and for negative
// values below math.MinInt64; only the positive case unambiguously means
// "the upstream asked for a cooldown longer than we will ever honor" and
// should clamp to maxRateLimitCooldown instead of falling through to the
// existing default-cooldown behavior.
func isPositiveRangeOverflow(s string, err error) bool {
	return errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(s, "-")
}

// clampCooldown bounds d to [0, maxRateLimitCooldown]. A negative input
// (e.g. an HTTP-date Retry-After value already in the past) clamps to zero,
// which makes the subsequent Registry.Mark call a no-op.
func clampCooldown(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	if d > maxRateLimitCooldown {
		return maxRateLimitCooldown
	}
	return d
}

// wireUsageDetails is the JSON shape of usage.prompt_tokens_details as
// emitted by extractUsage's callers (the raw upstream body for passthrough
// providers, or the adapter's OpenAI-shaped TransformResponse output for
// Anthropic/Gemini). CachedTokens follows the real OpenAI/Gemini field
// (usage.prompt_tokens_details.cached_tokens): a subset of prompt_tokens
// served from cache. CacheCreationTokens is a proxy-internal extension with
// no OpenAI equivalent, added alongside it so that Anthropic's cache-write
// count (cache_creation_input_tokens) survives the adapter's response
// transform and can be recovered here without inventing a second top-level
// object.
type wireUsageDetails struct {
	CachedTokens        int `json:"cached_tokens"`
	CacheCreationTokens int `json:"cache_creation_tokens"`
}

// extractUsage parses token counts from a non-streaming OpenAI-format response
// body. Returns a zero UsageInfo when the body cannot be parsed or carries no
// usage field. See wireUsageDetails for how cached/cache-write counts are
// recovered from the wire format.
func extractUsage(body []byte) UsageInfo {
	var resp struct {
		Usage *struct {
			PromptTokens        *int              `json:"prompt_tokens"`
			CompletionTokens    *int              `json:"completion_tokens"`
			TotalTokens         int               `json:"total_tokens"`
			PromptTokensDetails *wireUsageDetails `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if jsonx.Unmarshal(body, &resp) != nil || resp.Usage == nil {
		return UsageInfo{}
	}
	ui := UsageInfo{
		PromptTokens:     derefInt(resp.Usage.PromptTokens),
		CompletionTokens: derefInt(resp.Usage.CompletionTokens),
		TotalTokens:      resp.Usage.TotalTokens,
		TotalOnly:        resp.Usage.PromptTokens == nil && resp.Usage.CompletionTokens == nil && resp.Usage.TotalTokens > 0,
	}
	if resp.Usage.PromptTokensDetails != nil {
		ui.CachedReadTokens = resp.Usage.PromptTokensDetails.CachedTokens
		ui.CacheWriteTokens = resp.Usage.PromptTokensDetails.CacheCreationTokens
	}
	return ui
}

// derefInt returns *v, or 0 when v is nil.
func derefInt(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

// normalizeRerankScoreUsage maps a total_tokens-only usage object to prompt
// tokens for the rerank and score endpoints. vLLM's /rerank reports just
// usage.total_tokens; without this mapping the event would carry zero prompt
// tokens and a zero cost although the client was billed. Only usage objects
// that omit prompt_tokens and completion_tokens entirely (UsageInfo.TotalOnly)
// are remapped; explicit zeros and all other paths are returned unchanged.
func normalizeRerankScoreUsage(upstreamPath string, ui UsageInfo) UsageInfo {
	if upstreamPath != "rerank" && upstreamPath != "score" {
		return ui
	}
	if ui.TotalOnly {
		ui.PromptTokens = ui.TotalTokens
	}
	return ui
}

// mutateRequestBody applies model name replacement, optional stream_options
// injection and removal of the top-level keys listed in dropParams in a single
// JSON parse/serialize pass. Keys in dropParams that are absent from the body
// are ignored. If the body cannot be parsed or re-serialized, the original
// bytes are returned unchanged.
func mutateRequestBody(body []byte, canonicalModel string, injectUsage bool, dropParams []string) []byte {
	var doc map[string]jsonx.RawMessage
	if jsonx.Unmarshal(body, &doc) != nil {
		return body
	}
	if nameJSON, err := jsonx.Marshal(canonicalModel); err == nil {
		doc["model"] = jsonx.RawMessage(nameJSON)
	}
	if injectUsage {
		doc["stream_options"] = jsonx.RawMessage(`{"include_usage":true}`)
	}
	for _, name := range dropParams {
		delete(doc, name)
	}
	if out, err := jsonx.Marshal(doc); err == nil {
		return out
	}
	return body
}

// isFallbackEligible reports whether a failure on one model should trigger a
// fallback to the next model in the chain.
//
// Network / DNS / dial / timeout errors are eligible. Context cancellation is
// NOT eligible — the client went away and there is no point retrying. 5xx
// responses are eligible, as is 429 (rate limited — a different model may
// have separate quota); other 4xx are not (bad request or auth failure will
// recur on any backend).
func isFallbackEligible(statusCode int, err error) bool {
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return false
		}
		return true
	}
	return (statusCode >= 500 && statusCode < 600) || statusCode == http.StatusTooManyRequests
}

// rewriteModelInBody replaces the "model" field inside a JSON request body
// with newModel. It unmarshals into a map, updates the field, and re-marshals.
// If the body is not valid JSON an error is returned — a non-JSON body cannot
// be safely forwarded to a fallback model and the chain should stop.
func rewriteModelInBody(body []byte, newModel string) ([]byte, error) {
	var doc map[string]jsonx.RawMessage
	if err := jsonx.Unmarshal(body, &doc); err != nil {
		return nil, errors.New("fallback body rewrite: body is not JSON")
	}
	nameJSON, err := jsonx.Marshal(newModel)
	if err != nil {
		return nil, fmt.Errorf("fallback body rewrite: marshal model name: %w", err)
	}
	doc["model"] = jsonx.RawMessage(nameJSON)
	out, err := jsonx.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("fallback body rewrite: marshal document: %w", err)
	}
	return out, nil
}

// isAzureAdapter reports whether the given adapter is an Azure OpenAI adapter.
func isAzureAdapter(a Adapter) bool {
	_, ok := a.(*AzureAdapter)
	return ok
}

// unknownPath stands in endpoint labels for the part of a request path that the
// caller chose.
const unknownPath = "{path}"

// endpointLabel returns the name of a cleaned upstream path that is safe to
// export: a known endpoint is returned as is, any other sub-route below
// images/, audio/ or models/ becomes the prefix followed by a placeholder, and
// everything else is only the placeholder.
func endpointLabel(p string) string {
	switch p {
	case "chat/completions", "completions", "embeddings", "models",
		"rerank", "score",
		"messages", messagesCountTokensPath, "responses",
		"images/generations", "images/edits", "images/variations",
		"audio/transcriptions", "audio/translations", "audio/speech":
		return p
	}
	for _, prefix := range [...]string{"images/", "audio/", "models/"} {
		if strings.HasPrefix(p, prefix) {
			return prefix + unknownPath
		}
	}
	return unknownPath
}

// isAllowedPath checks whether the upstream path is a known LLM API endpoint.
// Exact matches are used for single-resource paths; prefix matches are used
// only for paths that have legitimate sub-routes (images/, audio/, models/).
// New endpoints belong in the list of endpointLabel.
func isAllowedPath(p string) bool {
	return endpointLabel(p) != unknownPath
}

// isStreamingResponse reports whether the upstream response is a stream by
// inspecting the Content-Type header. A server-sent event stream always
// qualifies; a binary stream qualifies only when the adapter declares that
// wire format via binaryStreamAdapter.
func isStreamingResponse(resp *http.Response, adapter Adapter) bool {
	ct := resp.Header.Get("Content-Type")
	if strings.Contains(ct, "text/event-stream") {
		return true
	}
	if bs, ok := adapter.(binaryStreamAdapter); ok {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), bs.StreamContentType())
	}
	return false
}

// upstreamURLFor builds the URL a request for upstreamPath is sent to. adapter
// is nil for native endpoints and for providers without translation.
func upstreamURLFor(m Model, adapter Adapter, upstreamPath string) string {
	if format := formatForPath(upstreamPath); format.native() {
		return nativeUpstreamURL(m.BaseURL, upstreamPath, format)
	}
	if adapter != nil {
		return adapter.TransformURL(m.BaseURL, upstreamPath, m)
	}
	return strings.TrimRight(m.BaseURL, "/") + "/" + upstreamPath
}

// spanURL returns the URL recorded on trace spans. It is built only from values
// known in advance: scheme, host and port of the configured base URL, followed
// by what the adapter adds for the endpoint label of upstreamPath. The base
// path is left out because it can carry a credential, and the path the caller
// sent is never used. For a request served by a pattern entry the requested
// model id is client chosen and may be part of the URL (Gemini and Vertex), so
// it is replaced by a placeholder; m is a copy, so the caller's model is not
// changed. A base URL without scheme and host yields an empty string.
func spanURL(m Model, adapter Adapter, upstreamPath string) string {
	m.BaseURL = sanitize.URL(m.BaseURL)
	if m.BaseURL == "" {
		return ""
	}
	if m.IsPattern() {
		m.UpstreamModel = "{model}"
	}
	return upstreamURLFor(m, adapter, endpointLabel(upstreamPath))
}

// TransportErrText classifies a transport error as a static message without the request
// URL that net/http embeds in it, so neither logs nor spans carry the URL and
// with it a client-chosen model id.
func TransportErrText(err error) string {
	var dnsErr *net.DNSError
	var netErr net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "request canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "request timeout"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection reset"
	case errors.As(err, &dnsErr):
		return "dns lookup failed"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "request timeout"
	}
	return "upstream transport error"
}

// newPIIFilter returns the PII filter of a request: the effective policy of
// the key's org and team applied through the engine. It returns a nil filter
// when the policy does not enable PII for the request, so nothing is
// anonymized. Without a policy cache every request is filtered with the
// engine's global settings. Stored policies apply with and without a license.
//
// level is the policy level that applies: global, org or team.
//
// When the policy cannot be compiled, or a stored policy that applies cannot be
// read, the error is returned with a nil filter: the request must be refused on
// every hop that requires anonymization.
func (p *ProxyHandler) newPIIFilter(keyInfo *auth.KeyInfo) (filter *pii.Filter, level string, err error) {
	// OrgID is always non-empty for authenticated requests because the auth
	// middleware (internal/auth) validates the API key and rejects requests
	// with no matching key. The only path with a nil keyInfo is test code or
	// an unauthenticated bypass: orgID then defaults to "", which still
	// produces valid pseudonyms scoped to the empty-string tenant.
	orgID, teamID := "", ""
	if keyInfo != nil {
		orgID, teamID = keyInfo.OrgID, keyInfo.TeamID
	}
	if p.PIIPolicies == nil {
		return p.PIIEngine.NewFilter(orgID), piipolicy.ScopeGlobal, nil
	}
	eff := p.PIIPolicies.Resolve(orgID, teamID)
	if !eff.Enabled {
		return nil, eff.Scope, nil
	}
	f, err := p.PIIEngine.NewFilterWithPolicy(orgID, eff)
	if err != nil {
		return nil, eff.Scope, err
	}
	return f, eff.Scope, nil
}
