// Package ner connects VoidLLM to the voidllm-ner helper: it starts and
// supervises the helper process and talks to it over a private Unix socket, or
// connects to a helper that runs as its own service (sidecar or remote),
// validates everything it returns and caches the result per organization.
//
// The package has no cgo and no model runtime dependency. The helper is a
// separate program (the ner/ module of the repository). Request text reaches
// the helper in plaintext, so it belongs in the same trust zone as VoidLLM;
// nothing in this package logs, stores or returns request content except to
// the caller that supplied it. The cache holds span offsets only.
package ner

import (
	"errors"
	"fmt"
	"math"
	"unicode/utf8"
)

// ErrUnavailable is returned when model detection cannot be done: the helper
// is not running, did not answer in time, answered with an error or returned
// a response that violates the contract. Callers must fail closed.
var ErrUnavailable = errors.New("pii detector unavailable")

// ErrLicenseRequired is returned when model detection runs as its own service
// and the current license does not include it. It wraps ErrUnavailable, so
// callers that fail closed on ErrUnavailable fail closed on it too.
var ErrLicenseRequired = fmt.Errorf("%w: enterprise license required", ErrUnavailable)

// ErrHelperLicenseRequired is returned when the detection service itself has
// no valid license. It wraps ErrLicenseRequired and ErrUnavailable.
var ErrHelperLicenseRequired = fmt.Errorf("%w: detection service", ErrLicenseRequired)

// errInvalidResponse marks a helper response that violates the contract.
var errInvalidResponse = errors.New("invalid detector response")

// errWrongModel marks a detection answer of another model than the one the
// helper was ready with.
var errWrongModel = fmt.Errorf("%w: unexpected model", errInvalidResponse)

// errClosed marks a detection on a Service that was closed.
var errClosed = errors.New("detector is closed")

// errTransport marks a failure to reach the helper or to get an answer in
// time.
var errTransport = errors.New("detector transport failure")

// errHelper marks an error status of the helper.
var errHelper = errors.New("detector error status")

// errUnauthorized marks a helper that refused the bearer token.
var errUnauthorized = fmt.Errorf("%w: unauthorized", errHelper)

// errLoading marks a helper that is still loading its model.
var errLoading = fmt.Errorf("%w: helper loading", errTransport)

// MaxSpansPerText is the largest number of spans accepted for one text.
const MaxSpansPerText = 2000

// Span is one validated model detection. Start and End are UTF-8 byte offsets
// into the text, half-open. Type is the VoidLLM PII type the contract label
// maps to.
type Span struct {
	// Start is the inclusive byte offset.
	Start int
	// End is the exclusive byte offset.
	End int
	// Type is the VoidLLM PII type: NAME, ORG, LOCATION or ADDRESS.
	Type string
	// Score is the model score in [0, 1].
	Score float64
}

// labelTypes maps the contract labels the integration requests to VoidLLM PII
// types.
var labelTypes = map[string]string{
	"PERSON":   "NAME",
	"ORG":      "ORG",
	"LOCATION": "LOCATION",
	"ADDRESS":  "ADDRESS",
}

// wireSpan is a span as it appears in the helper response.
type wireSpan struct {
	Index int     `json:"index"`
	Start int     `json:"start"`
	End   int     `json:"end"`
	Type  string  `json:"type"`
	Score float64 `json:"score"`
}

// validateSpans checks every span of a helper response against the contract:
// the index is in range, the offsets are inside the text and on character
// boundaries, the label is one that was requested, the score is a number
// from min to 1, and no text has more than MaxSpansPerText spans. Any
// violation fails the whole response. The returned slice has one entry per
// text. Errors never contain text.
func validateSpans(texts []string, raw []wireSpan, allowed map[string]bool, minScore float64) ([][]Span, error) {
	out := make([][]Span, len(texts))
	for _, w := range raw {
		if w.Index < 0 || w.Index >= len(texts) {
			return nil, fmt.Errorf("%w: span index out of range", errInvalidResponse)
		}
		text := texts[w.Index]
		if w.Start < 0 || w.Start >= w.End || w.End > len(text) {
			return nil, fmt.Errorf("%w: span offsets out of range", errInvalidResponse)
		}
		if !utf8.RuneStart(text[w.Start]) || (w.End < len(text) && !utf8.RuneStart(text[w.End])) {
			return nil, fmt.Errorf("%w: span offset inside a character", errInvalidResponse)
		}
		if !allowed[w.Type] {
			return nil, fmt.Errorf("%w: span label not requested", errInvalidResponse)
		}
		if math.IsNaN(w.Score) || w.Score < minScore || w.Score > 1 {
			return nil, fmt.Errorf("%w: span score out of range", errInvalidResponse)
		}
		if len(out[w.Index]) >= MaxSpansPerText {
			return nil, fmt.Errorf("%w: too many spans for one text", errInvalidResponse)
		}
		out[w.Index] = append(out[w.Index], Span{Start: w.Start, End: w.End, Type: labelTypes[w.Type], Score: w.Score})
	}
	return out, nil
}
