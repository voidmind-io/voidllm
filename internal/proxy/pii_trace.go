// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package proxy

import (
	"context"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/voidmind-io/voidllm/internal/pii"
)

// piiSpanName is the name of the span that covers one pseudonymization of a
// request body.
const piiSpanName = "pii.filter"

// Values of the pii.result span attribute.
const (
	piiResultMasked  = "masked"
	piiResultClean   = "clean"
	piiResultRefused = "refused"
)

// piiResultFailed is the status of a pii.filter span whose run did not return.
const piiResultFailed = "pii_filter_failed"

// piiTrace is the pii.filter span of one request. Its attributes are metadata
// only: never a value, pseudonym, field name, term or any text of the request.
//
// The span stays open after the run so that its replacement counts are those of
// the statistics: each built upstream request replaces them, and close ends the
// span. Its end time is the time the run finished.
type piiTrace struct {
	span   trace.Span
	filter *pii.Filter
	names  *pii.NameRecognition
	// body is the pseudonymized body, counted by close when no upstream
	// request was built.
	body []byte
	// built says whether counted recorded the counts of an upstream request.
	built bool
	// finished is when the run returned, zero while it has not.
	finished time.Time
	ended    bool
}

// startPIITrace starts the span of one pseudonymization under the request span
// of ctx. It returns nil when the request is not sampled. It must only be
// called with a Tracer, and close must be deferred on the result.
func (p *ProxyHandler) startPIITrace(ctx context.Context, f *pii.Filter, level string) *piiTrace {
	_, span := p.Tracer.Start(ctx, piiSpanName)
	if !span.IsRecording() {
		span.End()
		return nil
	}
	span.SetAttributes(attribute.String("pii.policy_level", level))
	t := &piiTrace{span: span, filter: f}
	if f != nil {
		t.names = f.ObserveNames()
	}
	return t
}

// finish records that the run returned. refusal is the outcome of
// anonymizeRefusal, nil when out is the pseudonymized body. A refusal ends the
// span, otherwise it waits for the counts.
func (t *piiTrace) finish(out []byte, refusal error) {
	t.finished = time.Now()

	ran := t.names != nil && t.names.Ran
	t.span.SetAttributes(attribute.Bool("pii.name_recognition.ran", ran))
	if ran {
		t.span.SetAttributes(attribute.Float64("pii.name_recognition.duration_ms",
			float64(t.names.Duration)/float64(time.Millisecond)))
		switch {
		case t.names.CacheMisses > 0:
			t.span.SetAttributes(attribute.String("pii.name_recognition.cache", "miss"))
		case t.names.CacheHits > 0:
			t.span.SetAttributes(attribute.String("pii.name_recognition.cache", "hit"))
		}
	}
	if refusal != nil {
		setPIIRefused(t.span, refusal)
		t.end()
		return
	}
	t.body = out
}

// counted records the replacement counts of a successful run, those of the
// latest upstream request built. It does nothing once the span has ended.
func (t *piiTrace) counted(counts pii.TypeCounts) {
	if t.ended || t.finished.IsZero() {
		return
	}
	t.built = true
	t.setCounts(counts)
}

// setCounts sets the result and the replacement counts, overwriting earlier
// ones.
func (t *piiTrace) setCounts(counts pii.TypeCounts) {
	result := piiResultClean
	if counts.Total() > 0 {
		result = piiResultMasked
	}
	attrs := make([]attribute.KeyValue, 0, int(pii.NumTypes)+1)
	attrs = append(attrs, attribute.String("pii.result", result))
	for typ := range pii.NumTypes {
		attrs = append(attrs, attribute.Int("pii.replacements."+strings.ToLower(typ.String()), counts[typ]))
	}
	t.span.SetAttributes(attrs...)
}

// close ends a span that is still open. Without a built upstream request it
// records the counts of the pseudonymized body, and a run that never returned,
// because it panicked, is marked as failed.
func (t *piiTrace) close() {
	switch {
	case t.ended:
		return
	case t.finished.IsZero():
		t.span.SetStatus(codes.Error, piiResultFailed)
		t.finished = time.Now()
	case !t.built:
		t.setCounts(t.filter.CountIn(t.body))
	}
	t.end()
}

// end ends the span at the time the run finished.
func (t *piiTrace) end() {
	t.ended = true
	t.body = nil
	t.span.End(trace.WithTimestamp(t.finished))
}

// tracePIIRefusal records a refusal that happened without a run of the
// pseudonymization: content that cannot be inspected, or a policy that could
// not be compiled. start and end bound the attempt. It must only be called
// with a Tracer.
func (p *ProxyHandler) tracePIIRefusal(ctx context.Context, start, end time.Time, level string, err error) {
	_, span := p.Tracer.Start(ctx, piiSpanName, trace.WithTimestamp(start))
	// Not deferred directly: End would then see a panic and export its value.
	defer func() { span.End(trace.WithTimestamp(end)) }()
	span.SetAttributes(
		attribute.String("pii.policy_level", level),
		attribute.Bool("pii.name_recognition.ran", false),
	)
	setPIIRefused(span, err)
}

// setPIIRefused marks span as a refusal with the stable error code of err. The
// status carries the code only.
func setPIIRefused(span trace.Span, err error) {
	answer, ok := piiRefusal(err)
	if !ok {
		answer, _ = piiRefusal(errPIIAnonymizeFailed)
	}
	span.SetAttributes(
		attribute.String("pii.result", piiResultRefused),
		attribute.String("pii.error_code", answer.code),
	)
	span.SetStatus(codes.Error, answer.code)
}
