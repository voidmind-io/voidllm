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
	// ProbeTimeout bounds one probe. Default 5s.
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
	cancel    context.CancelFunc
	done      chan struct{}

	// tokenChecked is when the token was last accepted; only loop uses it.
	tokenChecked time.Time

	// mu guards inst, reason and logged.
	mu     sync.RWMutex
	inst   *instance
	reason string
	logged string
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
				return nil, err
			}
			tlsConfig.RootCAs = pool
		}
	}
	newClientFor := func(conns, idle int) *Client {
		dialer := &net.Dialer{Timeout: remoteDialTimeout}
		// Proxy stays nil: the texts never go through a proxy taken from the
		// environment.
		tr := &http.Transport{
			DialContext:            dialer.DialContext,
			TLSHandshakeTimeout:    remoteDialTimeout,
			MaxConnsPerHost:        conns,
			MaxIdleConns:           idle,
			MaxIdleConnsPerHost:    idle,
			IdleConnTimeout:        remoteIdleTimeout,
			MaxResponseHeaderBytes: remoteMaxHeaderBytes,
			DisableCompression:     true,
		}
		if tlsConfig != nil {
			tr.TLSClientConfig = tlsConfig.Clone()
		}
		if socket := opts.Socket; socket != "" {
			tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socket)
			}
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
	return &remoteBackend{
		opts:   opts,
		log:    log,
		target: target,
		client: newClientFor(remoteMaxConns, remoteIdleConns),
		probes: newClientFor(remoteProbeConns, remoteProbeConns),
		wake:   make(chan struct{}, 1),
		done:   make(chan struct{}),
		reason: reasonLoading,
	}, nil
}

// LoadCAFile reads the PEM certificates of path into a new pool. The error
// never names the path.
func LoadCAFile(path string) (*x509.CertPool, error) {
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

// state returns the last known state of the service.
func (r *remoteBackend) state() State {
	r.mu.RLock()
	defer r.mu.RUnlock()
	switch {
	case r.inst != nil:
		return StateReady
	case r.reason == reasonHelperLicense:
		return StateHelperLicenseRequired
	}
	return StateUnavailable
}

// notReadyReason returns why the service is not ready, "" when it is.
func (r *remoteBackend) notReadyReason() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.reason
}

// reportFailure marks the service down at once when it refused the request and
// has it probed now after any failure that says something about it.
func (r *remoteBackend) reportFailure(err error) {
	switch {
	case errors.Is(err, ErrHelperLicenseRequired):
		r.set(context.Background(), nil, reasonHelperLicense, "")
	case errors.Is(err, errUnauthorized):
		r.set(context.Background(), nil, reasonUnauthorized, "")
	case errors.Is(err, errLoading):
		r.set(context.Background(), nil, reasonLoading, "")
	case errors.Is(err, errTransport):
		r.suspected.Store(true)
	case errors.Is(err, errInvalidResponse):
		// For example another model than the probed one.
	default:
		return
	}
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Stop ends the probing and closes the idle connections.
func (r *remoteBackend) Stop(ctx context.Context) error {
	r.cancel()
	select {
	case <-r.done:
	case <-ctx.Done():
		return fmt.Errorf("stop ner service probe: %w", ctx.Err())
	}
	r.client.close()
	r.probes.close()
	metrics.PIINERUp.Set(0)
	return nil
}

// loop probes the service until ctx is canceled: at the probe interval while
// it is ready, with exponential backoff while it is not, and at once after a
// reported failure.
func (r *remoteBackend) loop(ctx context.Context) {
	defer close(r.done)
	tracker := &probeTracker{limit: probeFailuresBeforeDown}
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
		if r.suspected.Swap(false) {
			tracker.suspect()
		}
		r.probe(ctx, tracker)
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

// probe asks the service once for its state and records the result.
func (r *remoteBackend) probe(ctx context.Context, tracker *probeTracker) {
	pctx, cancel := context.WithTimeout(ctx, r.opts.ProbeTimeout)
	defer cancel()
	info, err := r.probes.ready(pctx)
	if ctx.Err() != nil {
		return
	}
	switch {
	case errors.Is(err, ErrHelperLicenseRequired):
		r.set(ctx, nil, reasonHelperLicense, "")
		return
	case errors.Is(err, errLoading):
		r.set(ctx, nil, reasonLoading, "")
		return
	}
	if down, _ := tracker.observe(err, ctx); err != nil {
		// One slow answer under load does not take a ready service down.
		if _, _, ready := r.current(); ready && !down {
			return
		}
		r.fail(ctx, err)
		return
	}
	if info.sha != r.opts.ModelSHA256 {
		r.set(ctx, nil, reasonWrongModel, "")
		return
	}
	client := *r.client
	if _, err := client.restrictLabels(info.labels); err != nil {
		r.set(ctx, nil, reasonNoLabels, "")
		return
	}
	r.mu.RLock()
	prev := r.inst
	r.mu.RUnlock()
	unchanged := prev != nil && prev.sha == info.sha && slices.Equal(prev.client.labels, client.labels)
	if unchanged && time.Since(r.tokenChecked) < r.opts.TokenInterval {
		return
	}
	// /readyz does not tell whether the token is right, so it is tried before
	// the service is used and from time to time afterwards.
	if err := client.checkToken(pctx); err != nil {
		switch {
		case ctx.Err() != nil:
		case errors.Is(err, errLoading):
			r.set(ctx, nil, reasonLoading, "")
		case unchanged && !errors.Is(err, errUnauthorized) && !errors.Is(err, ErrHelperLicenseRequired):
			// /readyz just answered; one failed token check of a ready service
			// is tried again with the next probe.
		default:
			r.fail(ctx, err)
		}
		return
	}
	r.tokenChecked = time.Now()
	r.set(ctx, &instance{client: &client, sha: info.sha}, "", "")
}

// fail records a failed probe under its fixed reason.
func (r *remoteBackend) fail(ctx context.Context, err error) {
	var tf *transportFailure
	switch {
	case errors.Is(err, ErrHelperLicenseRequired):
		r.set(ctx, nil, reasonHelperLicense, "")
	case errors.Is(err, errUnauthorized):
		r.set(ctx, nil, reasonUnauthorized, "")
	case errors.As(err, &tf):
		r.set(ctx, nil, reasonUnreachable, tf.category)
	case errors.Is(err, errInvalidResponse):
		r.set(ctx, nil, reasonInvalidResponse, "")
	default:
		r.set(ctx, nil, reasonUnreachable, "")
	}
}

// set publishes the state of the service and logs it when it changed. reason
// is "" for a ready service; category classifies a transport failure.
func (r *remoteBackend) set(ctx context.Context, inst *instance, reason, category string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := r.logged != reason || (inst != nil && r.inst == nil)
	r.inst, r.reason, r.logged = inst, reason, reason
	if inst != nil {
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
