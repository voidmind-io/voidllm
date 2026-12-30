// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package ner

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/voidmind-io/voidllm/internal/metrics"
	"github.com/voidmind-io/voidllm/internal/recovery"
	"github.com/voidmind-io/voidllm/pkg/sanitize"
)

// Bounds of the connections to a detection service.
const (
	remoteMaxConns       = 32
	remoteIdleConns      = 8
	remoteProbeConns     = 2
	remoteDialTimeout    = 5 * time.Second
	remoteIdleTimeout    = 30 * time.Second
	remoteMaxHeaderBytes = 16 << 10
	// defaultTokenInterval is the default of RemoteOptions.TokenInterval.
	defaultTokenInterval = time.Minute
	// maxCAFileBytes is the largest accepted CA file.
	maxCAFileBytes = 1 << 20
)

// Reasons why a detection service is not ready. They are the fixed words that
// logs and /readyz show.
const (
	reasonLoading         = "loading"
	reasonUnreachable     = "unreachable"
	reasonWrongModel      = "wrong_model"
	reasonNoLabels        = "unsupported_labels"
	reasonUnauthorized    = "unauthorized"
	reasonInvalidResponse = "invalid_response"
	reasonHelperLicense   = string(StateHelperLicenseRequired)
)

// RemoteOptions configures a detection service that VoidLLM does not start:
// a sidecar on a Unix socket or a server reached over HTTPS.
type RemoteOptions struct {
	// Socket is the Unix socket of a sidecar. Exclusive with URL.
	Socket string
	// URL is the https base URL of a remote service. Exclusive with Socket.
	URL string
	// Token is the bearer token of the service.
	Token string
	// CAFile holds the PEM certificates that may sign the certificate of the
	// service. Empty means the system certificates. Only used with URL.
	CAFile string
	// ModelSHA256 is the model hash the service must report.
	ModelSHA256 string
	// Labels are the entity labels to ask for.
	Labels []string
	// MinScore is the minimum model score of a span.
	MinScore float64
	// InstanceID identifies this VoidLLM installation to the service.
	InstanceID string
	// Entitled reports whether the current license includes detection as its
	// own service. It is asked on every detection call. Nil means never.
	Entitled func() bool
	// ProbeInterval is the period of the readiness probe of a ready service.
	// Default 10s.
	ProbeInterval time.Duration
	// ProbeTimeout bounds one request of a probe. Default 5s.
	ProbeTimeout time.Duration
	// TokenInterval is how often the token of a ready service is tried again,
	// which /readyz does not tell. Default 1m.
	TokenInterval time.Duration
	// BackoffMin and BackoffMax bound the probe delay of a service that is not
	// ready. Defaults 1s and 30s.
	BackoffMin, BackoffMax time.Duration
}

// remoteBackend keeps track of a detection service.
type remoteBackend struct {
	opts   RemoteOptions
	log    *slog.Logger
	target string
	// client sends detection requests; probes uses its own connections so that
	// running detections never delay a probe.
	client *Client
	probes *Client

	wake      chan struct{}
	suspected atomic.Bool
	// closed is set by Stop. From then on nothing is published and no
	// connection is opened.
	closed atomic.Bool
	cancel context.CancelFunc
	done   chan struct{}

	// mu guards inst, reason, logged and refusals.
	mu     sync.RWMutex
	inst   *instance
	reason string
	logged string
	// refusals counts the detection requests whose answer took the service
	// down. A probe that started before the last one says nothing about the
	// service any more.
	refusals uint64
}

// probeHistory is what loop keeps from one probe to the next. Only loop uses
// it.
type probeHistory struct {
	// ready and token count the consecutive failures of /readyz and of the
	// token check.
	ready, token probeTracker
	// tokenChecked is when the token was last accepted.
	tokenChecked time.Time
}

func newProbeHistory() *probeHistory {
	return &probeHistory{
		ready: probeTracker{limit: probeFailuresBeforeDown},
		token: probeTracker{limit: probeFailuresBeforeDown},
	}
}

// NewRemoteService returns a Service on top of a detection service. The
// service is probed in the background: one that is unreachable, not licensed
// or serving another model is no error, it only leaves the Service not ready.
// An error means the options cannot work at all.
func NewRemoteService(remote RemoteOptions, opts ServiceOptions, log *slog.Logger) (*Service, error) {
	b, err := newRemoteBackend(remote, log)
	if err != nil {
		return nil, err
	}
	svc := newService(b, opts)
	svc.entitled = b.opts.Entitled
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	go b.loop(ctx)
	return svc, nil
}

// newRemoteBackend validates opts and builds the clients; loop starts probing.
func newRemoteBackend(opts RemoteOptions, log *slog.Logger) (*remoteBackend, error) {
	if (opts.Socket == "") == (opts.URL == "") {
		return nil, errors.New("exactly one of socket and url is required")
	}
	if opts.ModelSHA256 == "" {
		return nil, errors.New("the expected model hash is required")
	}
	if opts.Entitled == nil {
		opts.Entitled = func() bool { return false }
	}
	if opts.ProbeInterval <= 0 {
		opts.ProbeInterval = defaultProbeInterval
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = defaultProbeTimeout
	}
	if opts.TokenInterval <= 0 {
		opts.TokenInterval = defaultTokenInterval
	}
	if opts.BackoffMin <= 0 {
		opts.BackoffMin = defaultBackoffMin
	}
	if opts.BackoffMax < opts.BackoffMin {
		opts.BackoffMax = max(defaultBackoffMax, opts.BackoffMin)
	}
	base, target := localBaseURL, "unix socket"
	var tlsConfig *tls.Config
	if opts.URL != "" {
		if !strings.HasPrefix(opts.URL, "https://") {
			return nil, errors.New("the url of a detection service must use https")
		}
		base, target = strings.TrimRight(opts.URL, "/"), sanitize.URL(opts.URL)
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		if opts.CAFile != "" {
			pool, err := LoadCAFile(opts.CAFile)
			if err != nil {
				return nil, fmt.Errorf("settings.pii.ner.ca_file: %w", err)
			}
			tlsConfig.RootCAs = pool
		}
	}
	r := &remoteBackend{
		opts:   opts,
		log:    log,
		target: target,
		wake:   make(chan struct{}, 1),
		done:   make(chan struct{}),
		reason: reasonLoading,
	}
	newClientFor := func(conns, idle int) *Client {
		dialer := &net.Dialer{Timeout: remoteDialTimeout}
		// Proxy stays nil: the texts never go through a proxy taken from the
		// environment.
		tr := &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				if r.closed.Load() {
					return nil, errClosed
				}
				if opts.Socket != "" {
					network, addr = "unix", opts.Socket
				}
				return dialer.DialContext(ctx, network, addr)
			},
			TLSHandshakeTimeout:    remoteDialTimeout,
			MaxConnsPerHost:        conns,
			MaxIdleConns:           idle,
			MaxIdleConnsPerHost:    idle,
			IdleConnTimeout:        remoteIdleTimeout,
			ExpectContinueTimeout:  expectContinueTimeout,
			MaxResponseHeaderBytes: remoteMaxHeaderBytes,
			DisableCompression:     true,
		}
		if tlsConfig != nil {
			tr.TLSClientConfig = tlsConfig.Clone()
		}
		hc := &http.Client{
			Transport: tr,
			// A redirect would send the texts and the token somewhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		c := newHTTPClient(hc, base, opts.Token, slices.Clone(opts.Labels), opts.MinScore)
		c.instanceID = opts.InstanceID
		c.identifyProbes = true
		return c
	}
	r.client = newClientFor(remoteMaxConns, remoteIdleConns)
	r.probes = newClientFor(remoteProbeConns, remoteProbeConns)
	return r, nil
}

// LoadCAFile reads the PEM certificates of path into a new pool. The error
// never names the path.
func LoadCAFile(path string) (*x509.CertPool, error) {
	// Checked before the open, which would block on a FIFO.
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("open ca file: %w", errors.Unwrap(err))
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("ca file is not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open ca file: %w", errors.Unwrap(err))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCAFileBytes+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, errors.New("read ca file failed")
	}
	if len(data) > maxCAFileBytes {
		return nil, errors.New("ca file is too large")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, errors.New("ca file holds no certificate")
	}
	return pool, nil
}

// current returns the client and model SHA of a ready service.
func (r *remoteBackend) current() (*Client, string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.inst == nil {
		return nil, "", false
	}
	return r.inst.client, r.inst.sha, true
}

// snapshot returns the last known state of the service and, when it is not
// ready, the reason. Both belong to the same moment.
func (r *remoteBackend) snapshot() (State, string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	switch {
	case r.inst != nil:
		return StateReady, ""
	case r.reason == reasonHelperLicense:
		return StateHelperLicenseRequired, r.reason
	}
	return StateUnavailable, r.reason
}

// reportFailure takes the outcome of a detection request that client sent. An
// outcome of an earlier instance than the current one is ignored. An answer
// that refuses the caller takes the service down at once, and a failure to get
// an answer has it probed now.
//
// Any other invalid answer, for example malformed spans, stays a refusal of
// that one request: were it to take the service down, a single unusual text
// could stop detection for everyone.
func (r *remoteBackend) reportFailure(client *Client, err error) {
	switch {
	case errors.Is(err, ErrHelperLicenseRequired):
		r.refuse(client, reasonHelperLicense)
	case errors.Is(err, errUnauthorized):
		r.refuse(client, reasonUnauthorized)
	case errors.Is(err, errLoading):
		r.refuse(client, reasonLoading)
	case errors.Is(err, errWrongModel):
		r.refuse(client, reasonWrongModel)
	case errors.Is(err, errBusy):
		// The helper is there and full: probing it would only add to that.
		return
	case errors.Is(err, errTransport):
		if !r.suspect(client) {
			return
		}
	default:
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// suspect marks the instance of client for an immediate probe and reports
// whether it is still the current one.
func (r *remoteBackend) suspect(client *Client) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.inst == nil || r.inst.client != client {
		return false
	}
	r.suspected.Store(true)
	return true
}

// refuse takes the instance of client down.
func (r *remoteBackend) refuse(client *Client, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed.Load() || r.inst == nil || r.inst.client != client {
		return
	}
	r.refusals++
	r.publishLocked(context.Background(), nil, reason, "")
}

// Stop ends the probing and closes the idle connections.
func (r *remoteBackend) Stop(ctx context.Context) error {
	r.closed.Store(true)
	// Before the lock: the probing ends whoever holds it.
	r.cancel()
	r.mu.Lock()
	r.inst, r.reason = nil, reasonUnreachable
	r.mu.Unlock()
	metrics.PIINERUp.Set(0)
	select {
	case <-r.done:
	case <-ctx.Done():
		return fmt.Errorf("stop ner service probe: %w", ctx.Err())
	}
	r.client.close()
	r.probes.close()
	return nil
}

// loop probes the service until ctx is canceled: at the probe interval while
// it is ready, with exponential backoff while it is not, and at once after a
// reported failure.
func (r *remoteBackend) loop(ctx context.Context) {
	defer close(r.done)
	history := newProbeHistory()
	delay := r.opts.BackoffMin
	licensed := true
	for {
		if now := r.opts.Entitled(); now != licensed {
			licensed = now
			if now {
				r.log.LogAttrs(ctx, slog.LevelInfo, "pii ner service is licensed")
			} else {
				r.log.LogAttrs(ctx, slog.LevelWarn,
					"pii ner service needs an enterprise license; requests that need detection are refused")
			}
		}
		r.probeOnce(ctx, history)
		wait := r.opts.ProbeInterval
		if _, _, ready := r.current(); ready {
			delay = r.opts.BackoffMin
		} else {
			wait = delay
			delay = min(delay*2, r.opts.BackoffMax)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-r.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// probe asks the service once for its state and records the result, unless a
// request was refused in the meantime.
func (r *remoteBackend) probe(ctx context.Context, h *probeHistory) {
	if r.suspected.Swap(false) {
		h.ready.suspect()
		// Whatever answers after a broken connection has to take the token
		// again.
		h.tokenChecked = time.Time{}
	}
	r.mu.RLock()
	since, prev := r.refusals, r.inst
	r.mu.RUnlock()
	if prev == nil {
		h.token = probeTracker{limit: probeFailuresBeforeDown}
	}

	rctx, cancel := context.WithTimeout(ctx, r.opts.ProbeTimeout)
	info, err := r.probes.ready(rctx)
	cancel()
	if ctx.Err() != nil {
		return
	}
	switch {
	case errors.Is(err, ErrHelperLicenseRequired):
		r.publish(ctx, since, nil, reasonHelperLicense, "")
		return
	case errors.Is(err, errLoading):
		r.publish(ctx, since, nil, reasonLoading, "")
		return
	}
	if down, _ := h.ready.observe(err, ctx); err != nil {
		// One slow answer under load does not take a ready service down.
		if prev == nil || down {
			r.fail(ctx, since, err)
		}
		return
	}
	if info.sha != r.opts.ModelSHA256 {
		r.publish(ctx, since, nil, reasonWrongModel, "")
		return
	}
	client := *r.client
	if _, err := client.restrictLabels(info.labels); err != nil {
		r.publish(ctx, since, nil, reasonNoLabels, "")
		return
	}
	unchanged := prev != nil && prev.sha == info.sha && slices.Equal(prev.client.labels, client.labels)
	if unchanged && time.Since(h.tokenChecked) < r.opts.TokenInterval {
		return
	}

	// /readyz does not tell whether the token is right, so it is tried before
	// the service is used and from time to time afterwards. The check has its
	// own connections and time limit.
	tctx, cancel := context.WithTimeout(ctx, r.opts.ProbeTimeout)
	err = r.probes.checkToken(tctx)
	cancel()
	if ctx.Err() != nil {
		return
	}
	if errors.Is(err, errLoading) {
		r.publish(ctx, since, nil, reasonLoading, "")
		return
	}
	// A busy helper has accepted the token but not answered the check. It says
	// nothing against a service that passed before: load alone must not take
	// detection down.
	if unchanged && errors.Is(err, errBusy) {
		return
	}
	if down, _ := h.token.observe(err, ctx); err != nil {
		refused := errors.Is(err, errUnauthorized) || errors.Is(err, ErrHelperLicenseRequired)
		// A ready service keeps the answer it passed before until it fails
		// several times in a row or refuses.
		if !unchanged || refused || down {
			r.fail(ctx, since, err)
		}
		return
	}
	h.tokenChecked = time.Now()
	if unchanged {
		// The instance stays, so that running requests still report to it.
		return
	}
	r.publish(ctx, since, &instance{client: &client, sha: info.sha}, "", "")
}

// probeOnce runs one probe. A probe that fails without a result takes the
// service down: detection is refused until a later probe succeeds. As for any
// result of a probe, a refusal that came in meanwhile stands.
func (r *remoteBackend) probeOnce(ctx context.Context, h *probeHistory) {
	r.mu.RLock()
	since := r.refusals
	r.mu.RUnlock()
	if !recovery.Run(r.log, "pii.ner_service_probe", func() { r.probe(ctx, h) }) {
		recovery.Run(r.log, "pii.ner_service_probe", func() {
			r.publish(ctx, since, nil, reasonInvalidResponse, "")
		})
	}
}

// fail records a failed probe under its fixed reason.
func (r *remoteBackend) fail(ctx context.Context, since uint64, err error) {
	var tf *transportFailure
	switch {
	case errors.Is(err, ErrHelperLicenseRequired):
		r.publish(ctx, since, nil, reasonHelperLicense, "")
	case errors.Is(err, errUnauthorized):
		r.publish(ctx, since, nil, reasonUnauthorized, "")
	case errors.As(err, &tf):
		r.publish(ctx, since, nil, reasonUnreachable, tf.category)
	case errors.Is(err, errInvalidResponse):
		r.publish(ctx, since, nil, reasonInvalidResponse, "")
	default:
		r.publish(ctx, since, nil, reasonUnreachable, "")
	}
}

// publish records the result of a probe that started when the refusal count
// was since. A result that a refusal overtook is dropped.
func (r *remoteBackend) publish(ctx context.Context, since uint64, inst *instance, reason, category string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed.Load() || r.refusals != since {
		return
	}
	r.publishLocked(ctx, inst, reason, category)
}

// publishLocked sets the state of the service and logs it when it changed.
// reason is "" for a ready service; category classifies a transport failure.
// The caller holds mu.
func (r *remoteBackend) publishLocked(ctx context.Context, inst *instance, reason, category string) {
	// The category is part of what was logged: the first failure may be a
	// mere timeout and hide what a later probe finds.
	what := reason
	if category != "" {
		what += "/" + category
	}
	changed := r.logged != what || (inst != nil && r.inst == nil)
	r.inst, r.reason, r.logged = inst, reason, what
	if inst != nil {
		// A suspicion about the instance before does not carry over.
		r.suspected.Store(false)
		metrics.PIINERUp.Set(1)
	} else {
		metrics.PIINERUp.Set(0)
	}
	if !changed {
		return
	}
	if inst != nil {
		r.log.LogAttrs(ctx, slog.LevelInfo, "pii ner service ready",
			slog.String("target", r.target), slog.String("model_sha256", inst.sha))
		return
	}
	attrs := []slog.Attr{slog.String("target", r.target), slog.String("reason", reason)}
	if category != "" {
		attrs = append(attrs, slog.String("category", category))
	}
	r.log.LogAttrs(ctx, slog.LevelWarn, "pii ner service not ready", attrs...)
}
