package ner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/recovery"
)

// Limits of one helper call. Larger batches are split into several calls that
// run concurrently, at most maxConcurrentCalls at a time.
const (
	maxTextsPerCall    = 256
	maxBytesPerCall    = 1 << 20
	maxConcurrentCalls = 4
	defaultTimeout     = 2 * time.Second
	// supervisorStopTimeout bounds the stop of the helper in Close.
	supervisorStopTimeout = 20 * time.Second
)

// Metric label values.
const (
	metricsResultOK    = "ok"
	metricsResultError = "error"
	metricsResultDown  = "unavailable"
	cacheResultHit     = "hit"
	cacheResultMiss    = "miss"
)

// backend is the helper a Service works with: the managed process of a
// Supervisor or a detection service.
type backend interface {
	// current returns the client and model SHA-256 of a ready helper.
	current() (*Client, string, bool)
	// snapshot returns the last known state of the helper, StateReady,
	// StateHelperLicenseRequired or StateUnavailable, and the fixed reason of
	// a detection service that is not ready.
	snapshot() (State, string)
	// reportFailure tells the backend that a detection request sent by client
	// failed. It never blocks on the helper.
	reportFailure(client *Client, err error)
	// Stop ends the backend and everything it started.
	Stop(ctx context.Context) error
}

// State says whether model detection can be served.
type State string

// The states of model detection.
const (
	// StateReady means requests are checked.
	StateReady State = "ready"
	// StateLicenseRequired means the license of VoidLLM does not include
	// detection as its own service.
	StateLicenseRequired State = "license_required"
	// StateHelperLicenseRequired means the detection service has no valid
	// license.
	StateHelperLicenseRequired State = "helper_license_required"
	// StateUnavailable means the helper cannot be used for any other reason.
	StateUnavailable State = "unavailable"
)

// ServiceOptions configures a Service.
type ServiceOptions struct {
	// Timeout bounds one Detect call as a whole. Default 2s.
	Timeout time.Duration
	// Cache is the optional cache of checked texts; nil disables caching.
	Cache *Cache
}

// Service is the detection entry point of the pii package: it serves texts
// from the cache, sends the rest to the helper in bounded concurrent calls,
// waits for a busy helper within the timeout of the request,
// validates the result and records metrics. It is safe for concurrent use.
type Service struct {
	b    backend
	opts ServiceOptions
	// entitled reports whether the license allows detection right now. It is
	// nil for the managed helper, which needs no license.
	entitled func() bool
	// loader is set for a service whose model is resolved in the background.
	loader *deferredLoader
	// closed is set by Close. A closed Service sends and caches nothing.
	closed atomic.Bool
	// queue holds the calls that wait for a busy helper.
	queue *waitQueue
}

// NewService returns a Service on top of a started supervisor.
func NewService(sup *Supervisor, opts ServiceOptions) *Service {
	return newService(sup, opts)
}

// newService wires a backend.
func newService(b backend, opts ServiceOptions) *Service {
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	return &Service{b: b, opts: opts, queue: newWaitQueue()}
}

// Ready reports whether detection can be served, from the last known state of
// the helper and the current license. It sends nothing.
func (s *Service) Ready(_ context.Context) bool {
	ready, _, _ := s.Status()
	return ready
}

// State returns the state of model detection. A missing license of VoidLLM is
// reported before anything about the helper.
func (s *Service) State() State {
	if !s.licensed() {
		return StateLicenseRequired
	}
	helper, _ := s.b.snapshot()
	return helper
}

// Status returns, for one moment, what /readyz reports. ready says whether
// detection can be served. missingLicense names the license that keeps it from
// being used when nothing but a license is known to be wrong:
// "license_required" when the license of VoidLLM does not include the service
// and the helper is ready or lacks its own, "helper_license_required" when
// only the helper lacks one, "" in every other case. reason is a fixed word
// for why a detection service is not ready, "" when it is ready or the helper
// is managed.
func (s *Service) Status() (ready bool, missingLicense, reason string) {
	helper, reason := s.b.snapshot()
	licensed := s.licensed()
	switch {
	case helper == StateUnavailable:
	case !licensed:
		missingLicense = string(StateLicenseRequired)
	case helper == StateHelperLicenseRequired:
		missingLicense = string(StateHelperLicenseRequired)
	}
	return licensed && helper == StateReady, missingLicense, reason
}

// licensed reports whether the license allows detection right now.
func (s *Service) licensed() bool { return s.entitled == nil || s.entitled() }

// Close stops a pending model resolution and the helper and drops the cache.
func (s *Service) Close(ctx context.Context) error {
	s.closed.Store(true)
	// After the flag: a woken waiter sends nothing.
	s.queue.close()
	if s.opts.Cache != nil {
		s.opts.Cache.Close()
	}
	var loadErr error
	if s.loader != nil {
		loadErr = s.loader.stop(ctx)
	}
	// The backend is stopped even when the pending resolution did not end
	// in time: a helper it starts later is refused, and one that is running
	// is stopped. A fresh context keeps an expired ctx from skipping this.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), supervisorStopTimeout)
	defer cancel()
	return errors.Join(loadErr, s.b.Stop(stopCtx))
}

// DetectOptions tunes one Detect call to the policy of the request.
type DetectOptions struct {
	// MinScore replaces the configured minimum span score for this call when
	// it is greater than zero. It may be lower or higher than the configured
	// value.
	MinScore float64
	// Scope is the fingerprint of the PII policy the request runs under. It is
	// part of the cache key, so spans never cross policies.
	Scope string
	// Stats, when set, receives how the cache served the call.
	Stats *DetectStats
}

// DetectStats counts how the cache served one call. It holds numbers only.
type DetectStats struct {
	// CacheHits is the number of distinct texts served from the cache.
	CacheHits int
	// CacheMisses is the number of distinct texts sent to the helper.
	CacheMisses int
}

// Detect returns the model spans of every text, one slice per text, in the
// order of texts, under the configured settings. See DetectWith.
func (s *Service) Detect(ctx context.Context, orgID string, texts []string) ([][]Span, error) {
	return s.DetectWith(ctx, orgID, DetectOptions{}, texts)
}

// DetectWith returns the model spans of every text, one slice per text, in the
// order of texts. Texts of the same organization and policy scope that were
// checked before are served from the cache. Any failure, including an invalid
// helper response, returns an error that wraps ErrUnavailable: the caller must
// not forward the request. The error never contains text.
func (s *Service) DetectWith(ctx context.Context, orgID string, opts DetectOptions, texts []string) ([][]Span, error) {
	start := time.Now()
	out, result, err := s.detect(ctx, orgID, opts, texts)
	metrics.PIINERDurationSeconds.Observe(time.Since(start).Seconds())
	metrics.PIINERRequestsTotal.WithLabelValues(result).Inc()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return out, nil
}

// detect does the work of Detect and names the metrics result.
func (s *Service) detect(ctx context.Context, orgID string, opts DetectOptions, texts []string) ([][]Span, string, error) {
	// The helper must be up before anything is served, a full cache hit and
	// an empty request included: with the helper down, a request that needs
	// anonymization must fail, not pass on cached state.
	// The license is checked first, for the same reason: without it a cached
	// answer must not be served either.
	if s.closed.Load() {
		return nil, metricsResultDown, errClosed
	}
	if !s.licensed() {
		return nil, metricsResultDown, ErrLicenseRequired
	}
	client, sha, ok := s.b.current()
	if !ok {
		if helper, _ := s.b.snapshot(); helper == StateHelperLicenseRequired {
			return nil, metricsResultDown, ErrHelperLicenseRequired
		}
		return nil, metricsResultDown, errors.New("helper not ready")
	}
	if len(texts) == 0 {
		return nil, metricsResultOK, nil
	}
	minScore := client.minScore
	if opts.MinScore > 0 {
		minScore = opts.MinScore
	}
	ctx, cancel := context.WithTimeout(ctx, s.opts.Timeout)
	defer cancel()

	out := make([][]Span, len(texts))
	// Equal texts are looked up and sent once.
	type slot struct {
		text string
		key  [32]byte
		idx  []int
	}
	unique := make(map[string]*slot)
	var order []*slot
	for i, t := range texts {
		if sl, dup := unique[t]; dup {
			sl.idx = append(sl.idx, i)
			continue
		}
		sl := &slot{text: t, idx: []int{i}}
		unique[t] = sl
		order = append(order, sl)
	}
	var misses []*slot
	for _, sl := range order {
		if c := s.opts.Cache; c != nil {
			sl.key = c.KeyScoped(orgID, opts.Scope, sha, client.labels, minScore, sl.text)
			if spans, hit := c.Get(sl.key); hit {
				metrics.PIINERCacheTotal.WithLabelValues(cacheResultHit).Inc()
				for _, i := range sl.idx {
					out[i] = spans
				}
				continue
			}
			metrics.PIINERCacheTotal.WithLabelValues(cacheResultMiss).Inc()
		}
		misses = append(misses, sl)
	}
	if opts.Stats != nil {
		opts.Stats.CacheHits = len(order) - len(misses)
		opts.Stats.CacheMisses = len(misses)
	}
	if len(misses) == 0 {
		return out, metricsResultOK, nil
	}

	missTexts := make([]string, len(misses))
	for i, m := range misses {
		missTexts[i] = m.text
	}
	spans, err := s.callBatches(ctx, client, sha, minScore, missTexts)
	if err != nil {
		result := metricsResultError
		if errors.Is(err, errTransport) || errors.Is(err, ErrLicenseRequired) ||
			errors.Is(err, errHelperGone) || errors.Is(err, errClosed) {
			result = metricsResultDown
		}
		// A timeout or a broken connection may mean a hung helper: have it
		// probed now instead of at the next interval.
		s.b.reportFailure(client, err)
		return nil, result, err
	}
	if s.closed.Load() {
		return nil, metricsResultDown, errClosed
	}
	for i, m := range misses {
		if s.opts.Cache != nil {
			s.opts.Cache.Put(m.key, spans[i])
		}
		for _, idx := range m.idx {
			out[idx] = spans[i]
		}
	}
	return out, metricsResultOK, nil
}

// batchRange is a half-open range of texts sent in one call.
type batchRange struct{ from, to int }

// splitBatches cuts texts into ranges of at most maxTextsPerCall texts and
// maxBytesPerCall bytes; a single larger text gets its own range.
func splitBatches(texts []string) []batchRange {
	var out []batchRange
	from, bytes := 0, 0
	for i, t := range texts {
		if i > from && (i-from >= maxTextsPerCall || bytes+len(t) > maxBytesPerCall) {
			out = append(out, batchRange{from, i})
			from, bytes = i, 0
		}
		bytes += len(t)
	}
	return append(out, batchRange{from, len(texts)})
}

// callBatches sends texts to the helper in concurrent calls and returns the
// spans in text order. The first failure cancels the other calls.
func (s *Service) callBatches(ctx context.Context, client *Client, sha string, minScore float64, texts []string) ([][]Span, error) {
	ranges := splitBatches(texts)
	out := make([][]Span, len(texts))
	if len(ranges) == 1 {
		spans, err := s.callWaiting(ctx, client, sha, minScore, texts)
		if err != nil {
			return nil, err
		}
		copy(out, spans)
		return out, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	sem := make(chan struct{}, maxConcurrentCalls)
	for _, r := range ranges {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() {
				<-sem
				wg.Done()
			}()
			// A recovered call counts as failed: its texts were not checked.
			spans, err := recovery.Value(nil, "pii.ner_detect", func() ([][]Span, error) {
				return s.callWaiting(ctx, client, sha, minScore, texts[r.from:r.to])
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
					cancel()
				}
				return
			}
			copy(out[r.from:r.to], spans)
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// callOne sends one batch and checks that the helper answered for the model
// that was loaded when it became ready.
func (s *Service) callOne(ctx context.Context, client *Client, sha string, minScore float64, texts []string) ([][]Span, error) {
	if s.closed.Load() {
		return nil, errClosed
	}
	model, spans, err := client.detect(ctx, minScore, texts)
	// An answer that names a model, or a successful one, must name this one.
	if (model != "" || err == nil) && !strings.HasSuffix(model, "@sha256:"+sha) {
		return nil, errWrongModel
	}
	if err != nil {
		return nil, err
	}
	return spans, nil
}
