// Package pii provides in-memory PII detection and pseudonymization for
// LLM proxy requests. It intercepts outbound request bodies, replaces
// personally-identifiable values with deterministic pseudonyms, and
// restores the originals in the response — all without persisting or
// logging any sensitive content.
//
// Zero-knowledge guarantee: no PII value, original or pseudonymized, is
// ever written to logs, the database, or any usage event. The mapping
// lives exclusively in the per-request Filter and is garbage-collected
// when the request finishes.
package pii

import (
	"context"
	"errors"
	"strings"

	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

// maxPIIMappings is the maximum number of unique PII-to-pseudonym mappings
// permitted within a single request. A request body of 20 MB could
// theoretically contain up to ~1 million short values; bounding the map
// prevents unbounded memory growth while still covering every realistic
// document. When the cap is reached, AnonymizeJSON returns an error and
// the proxy rejects the request (fail-closed).
const maxPIIMappings = 10_000

// Span describes a single PII match within a string. Start and End are
// byte offsets (half-open interval [Start, End)) into the original text.
// Type is the detector-assigned label (e.g. "EMAIL", "IBAN").
type Span struct {
	// Start is the inclusive start byte offset of the matched value.
	Start int
	// End is the exclusive end byte offset of the matched value.
	End int
	// Type is the PII category label assigned by the detector.
	Type string
}

// Detector finds PII spans within a plain-text string. Implementations
// must be safe for concurrent reuse across requests — they may not carry
// per-request state. All expensive initialisation (regexp compilation,
// model loading) must happen in the constructor, not in Find.
type Detector interface {
	// Find returns all non-overlapping PII spans found in text, or a
	// non-nil error when a safety limit is exceeded. On error the caller
	// must treat the input as unprocessable and fail closed — partial span
	// results are never returned alongside an error. The returned slice
	// may be nil or empty when no PII is detected.
	// Overlapping matches are resolved according to each implementation's
	// documented policy (typically: longest match or leftmost wins).
	Find(text string) ([]Span, error)
}

// Engine is the shared, request-independent factory for PII filters. It
// holds the compiled detectors and the per-installation pseudonym secret
// derived from the main encryption key. Create one Engine at startup and
// call NewFilter once per proxy request.
//
// Engine must not be used after Close has been called.
type Engine struct {
	secret    []byte
	detectors []Detector
	// model is the optional model based detector, see WithModel.
	model     ModelDetector
	modelOpts ModelOptions
	// families and the fields below serve per-policy filters, see
	// NewFilterWithPolicy.
	families policyFamilies
	// inventory describes the detectors, see WithInventory.
	inventory Inventory
}

// Inventory describes the detectors of an engine that no rule family switches.
// It holds counts and shipped pack ids only, never a pattern, term or path.
type Inventory struct {
	// CustomPatterns is the number of configured patterns.
	CustomPatterns int
	// WordListPacks are the ids of the shipped word lists, sorted.
	WordListPacks []string
	// CustomWordLists is the number of the operator's own word lists.
	CustomWordLists int
}

// WithInventory records what the detectors given to the engine were built
// from. Call it once, before the engine serves requests.
func (e *Engine) WithInventory(inv Inventory) *Engine {
	e.inventory = inv
	return e
}

// Inventory returns the description set by WithInventory.
func (e *Engine) Inventory() Inventory { return e.inventory }

// NewEngine constructs an Engine from a pre-derived pseudonym secret and
// a list of detectors. The secret should be derived from the installation
// encryption key using HKDF with a stable info string so that the same
// value always produces the same pseudonym across requests (within a
// single installation lifetime). The caller owns the secret slice; Engine
// makes an internal copy.
func NewEngine(secret []byte, detectors []Detector) *Engine {
	s := make([]byte, len(secret))
	copy(s, secret)
	return &Engine{
		secret:    s,
		detectors: detectors,
	}
}

// NewFilter creates a fresh, empty Filter scoped to orgID for a single
// proxy request. The orgID is incorporated into every pseudonym derivation
// so that the same PII value maps to different tokens across organisations,
// preventing cross-tenant correlation.
//
// The returned Filter is not safe for concurrent use; each request must
// create its own instance via this method.
func (e *Engine) NewFilter(orgID string) *Filter {
	return &Filter{
		secret:    e.secret,
		orgID:     orgID,
		detectors: e.detectors,
		model:     e.model,
		modelOpts: e.modelOpts,
		fwd:       make(map[string]string),
		rev:       make(map[string]string),
	}
}

// Close zeros the Engine's internal secret material. After Close,
// NewFilter produces Filters whose pseudonyms are derived from a zeroed
// key and will not match any previously issued pseudonyms. Call Close
// exactly once at application shutdown, after all in-flight requests have
// completed.
func (e *Engine) Close() {
	for i := range e.secret {
		e.secret[i] = 0
	}
}

// Filter is a per-request PII anonymization context. It holds the
// forward map (original -> pseudonym) used to anonymize outbound content
// and the reverse map (pseudonym -> original) used to restore values in
// the response. A Filter must not be shared between goroutines or reused
// across requests.
type Filter struct {
	secret    []byte
	orgID     string
	detectors []Detector
	model     ModelDetector
	modelOpts ModelOptions
	// detectOpts, when set, carries the per-request model options of a policy
	// filter: the minimum score and the cache scope.
	detectOpts *ner.DetectOptions
	// minScore, when above zero, drops model spans below it. It enforces the
	// policy threshold for detectors that cannot take per-call options.
	minScore float64
	// fwd maps (type + NUL + NORMALIZED value) to their pseudonyms, ensuring
	// that semantically equivalent values (e.g. email addresses differing only
	// in case) always map to the same pseudonym. Using the normalized form as
	// the key guarantees that "User@x.com" and "user@x.com" share one fwd entry
	// and one rev entry. The rev entry is set to the FIRST-SEEN original form
	// (see pseudonymFor) and is never overwritten, so restore always returns the
	// original form as first encountered in the request.
	fwd map[string]string
	// rev maps pseudonyms back to the original values for response restore.
	// Each pseudonym maps to the first-seen original form; subsequent occurrences
	// of a semantically equivalent value (same type + normalized form) reuse the
	// same fwd entry and do not overwrite rev.
	rev map[string]string
	// replacer is built lazily the first time Restore is called and cached
	// for subsequent calls. Streaming restore calls Restore once per SSE
	// chunk, so avoiding repeated construction matters on the hot path.
	replacer *strings.Replacer
	// argsReplacer is the JSON-string-escaped variant of replacer, built lazily
	// on the first restoreArgs call. It restores pseudonyms inside text that is
	// itself JSON (tool call arguments) so a restored value containing quotes or
	// backslashes cannot break the surrounding JSON.
	argsReplacer *strings.Replacer
	// counts is the number of replaced values in the body that was forwarded,
	// per statistics category. It holds numbers only; see RecordForwarded.
	counts TypeCounts
	// names, when set, receives what name recognition did, see ObserveNames.
	names *NameRecognition
}

// AnonymizeJSON replaces PII found in PII-bearing fields of an
// OpenAI-shaped request body with deterministic pseudonyms. The returned
// slice is a new allocation; the input is never modified.
//
// Fail-closed: when the body cannot be parsed, reassembled, or when the
// unique-mapping cap is exceeded, an error is returned. The caller must
// reject the request rather than forward the original body, because a
// later routing hop may be external and would receive raw PII.
// Error messages never contain body content or PII values.
//
// AnonymizeJSON runs without a deadline of its own; with a model detector
// configured, use AnonymizeJSONContext so the request context bounds the
// model call.
func (f *Filter) AnonymizeJSON(body []byte) ([]byte, error) {
	return f.AnonymizeJSONContext(context.Background(), body)
}

// AnonymizeJSONContext is AnonymizeJSON with a context for the model
// detector. When model detection is configured and unavailable it returns an
// error that wraps ErrDetectorUnavailable; the caller must not forward the
// request.
func (f *Filter) AnonymizeJSONContext(ctx context.Context, body []byte) ([]byte, error) {
	found, err := Inspect(ShapeOpenAI, body)
	if err != nil {
		return nil, errors.New("pii: request body could not be processed for anonymization")
	}
	return f.AnonymizeInspected(ctx, found, body)
}

// AnonymizeInspected anonymizes a body that Inspect has read, in the format of
// found.Shape, without reading it for the same facts again. found must
// describe body, or a copy of it that differs only in the value of "model". It
// follows the contracts of AnonymizeJSONContext and, for the native shapes, of
// AnonymizeNativeContext.
func (f *Filter) AnonymizeInspected(ctx context.Context, found Inspection, body []byte) ([]byte, error) {
	var walk walker
	switch found.Shape {
	case ShapeMessages, ShapeResponses:
		format := NativeMessages
		if found.Shape == ShapeResponses {
			format = NativeResponses
		}
		if found.DuplicateKeys {
			return nil, errNativeBody
		}
		walk = func(detectors []Detector, originals func() []string) ([]byte, error) {
			return anonymizeNative(format, body, detectors, f.pseudonymFor, originals)
		}
	default:
		if found.DuplicateKeys {
			return nil, errors.New("pii: request body could not be processed for anonymization")
		}
		if found.TokenInput {
			return nil, ErrTokenInput
		}
		walk = func(detectors []Detector, _ func() []string) ([]byte, error) {
			return anonymizeWithDetectors(body, detectors, f.pseudonymFor)
		}
	}
	return f.anonymize(ctx, walk)
}

// Restore replaces all known pseudonyms in text with their original
// values. It is safe to call on any byte slice, not just JSON — the
// replacement is a plain string substitution over the raw bytes. When
// nothing was anonymized (Touched returns false), Restore is a no-op and
// returns the original slice without allocating.
//
// The internal strings.Replacer is built once on the first call and
// cached for subsequent calls (relevant for streaming restore, where
// Restore may be called once per SSE chunk).
func (f *Filter) Restore(text []byte) []byte {
	if len(f.rev) == 0 {
		return text
	}
	if f.replacer == nil {
		pairs := make([]string, 0, len(f.rev)*2)
		for pseudo, orig := range f.rev {
			pairs = append(pairs, pseudo, orig)
		}
		f.replacer = strings.NewReplacer(pairs...)
	}
	return []byte(f.replacer.Replace(string(text)))
}

// Touched reports whether any PII was detected and replaced during
// AnonymizeJSON. Callers can skip the Restore step when this returns
// false, avoiding an unnecessary allocation on the response path.
func (f *Filter) Touched() bool {
	return len(f.rev) > 0
}

// pseudonyms returns a snapshot of every pseudonym that this filter has issued
// so far. The returned slice contains the keys of the reverse map (pseudonym →
// original). It is used by StreamRestorer to build a prefix index once per
// request so that the rolling-buffer hold-back can be sized exactly.
//
// Callers must not mutate the returned strings; the slice itself may be
// discarded after use.
func (f *Filter) pseudonyms() []string {
	out := make([]string, 0, len(f.rev))
	for p := range f.rev {
		out = append(out, p)
	}
	return out
}

// pseudonymFor returns the stable pseudonym for (typ, value), creating
// and recording the mapping on first call. Subsequent calls with the same
// arguments return the cached pseudonym so that repeated occurrences of
// the same PII value are replaced consistently throughout the request.
//
// Case-normalization semantics: the fwd map is keyed on (type, normalizedValue)
// so that semantically equivalent values map to the same pseudonym. For example,
// "User@x.com" and "user@x.com" both normalize to "user@x.com" (EMAIL type),
// share one fwd entry, and produce the same pseudonym. The rev entry maps the
// pseudonym to the FIRST-SEEN original form and is never overwritten — restore
// always returns the first form encountered in the request (deterministic,
// no data loss). Subsequent case variants of the same canonical value use the
// existing fwd entry and leave rev unchanged.
//
// Returns an error when the mapping cap (maxPIIMappings) would be exceeded.
func (f *Filter) pseudonymFor(typ, value string) (string, error) {
	// Key on the normalized form so that case variants share one mapping.
	norm := normalizeValue(typ, value)
	key := typ + "\x00" + norm
	if p, ok := f.fwd[key]; ok {
		return p, nil
	}
	if len(f.fwd) >= maxPIIMappings {
		return "", errors.New("pii: request exceeds maximum unique PII mapping count")
	}
	p := pseudonym(f.secret, f.orgID, typ, value) // pseudonym also normalizes internally
	f.fwd[key] = p
	// Set rev only on first occurrence: subsequent case variants of the same
	// canonical value reuse the fwd entry (above) and never reach here.
	f.rev[p] = value
	return p, nil
}

// Replacement describes one value this filter has replaced: the pseudonym that
// went out, the detector type of the value, and the original text of its first
// occurrence in the request.
type Replacement struct {
	// Pseudonym is the token that replaced the value in the outbound body.
	Pseudonym string
	// Type is the PII category label of the value, for example "EMAIL".
	Type string
	// Original is the first-seen original form of the value.
	Original string
}

// Replacements returns a snapshot of every replacement this filter has issued
// so far, in no particular order. The result holds copies; changing it does not
// affect the filter. It exists for the playground preview, which shows the
// requesting caller the values of their own request. The originals must never
// be logged or stored.
func (f *Filter) Replacements() []Replacement {
	out := make([]Replacement, 0, len(f.fwd))
	for key, pseudo := range f.fwd {
		typ, _, _ := strings.Cut(key, "\x00")
		out = append(out, Replacement{Pseudonym: pseudo, Type: typ, Original: f.rev[pseudo]})
	}
	return out
}
