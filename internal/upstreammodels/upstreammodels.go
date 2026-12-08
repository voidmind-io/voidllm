// Package upstreammodels keeps the model ids that the upstream providers of
// pattern entries report for the configured credentials. The lists feed
// GET /v1/models and the model discovery of the admin API through
// proxy.UpstreamModelSource. They are fetched in the background only, never
// on the request path, and contain model ids only.
package upstreammodels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/modelpattern"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

const (
	// DefaultInterval is how often every list is fetched again.
	DefaultInterval = time.Hour
	// fetchTimeout bounds one request to a provider.
	fetchTimeout = 10 * time.Second
	// maxBodyBytes caps the response read from a provider.
	maxBodyBytes = 1 << 20
	// watchInterval is how often the registry is checked for changes.
	watchInterval = 10 * time.Second
	// anthropicPageLimit is the page size asked of the Anthropic list, whose
	// default page holds only 20 models.
	anthropicPageLimit = "1000"
)

// Fixed failure codes. They are the only description of a failure that is
// logged; upstream response text and URLs never are.
const (
	codeNetwork     = "network"
	codeHTTPStatus  = "http_status"
	codeTooLarge    = "too_large"
	codeInvalidData = "invalid_data"
	codeRequest     = "request"
)

// fetchError is a failed fetch with a fixed code.
type fetchError struct{ code string }

func (e *fetchError) Error() string { return "upstream model list " + e.code }

// entryState is the last known list of one pattern entry.
type entryState struct {
	// sig identifies the configuration the list was fetched with.
	sig string
	// ids is the last successfully fetched list; valid when ok.
	ids []string
	ok  bool
	// failing is true while the last fetch failed, so a streak logs once.
	failing bool
}

// Refresher fetches and holds the upstream model lists of the pattern entries
// of a registry. It implements proxy.UpstreamModelSource.
type Refresher struct {
	reg      *proxy.Registry
	client   *http.Client
	log      *slog.Logger
	interval time.Duration

	mu      sync.RWMutex
	entries map[string]*entryState
	version atomic.Uint64
}

// New returns a Refresher for the pattern entries of reg. Providers are
// asked with a client that does not follow redirects. A zero interval means
// DefaultInterval. A nil log uses slog.Default.
func New(reg *proxy.Registry, interval time.Duration, log *slog.Logger) *Refresher {
	if interval <= 0 {
		interval = DefaultInterval
	}
	if log == nil {
		log = slog.Default()
	}
	return &Refresher{
		reg: reg,
		client: &http.Client{
			Transport: &http.Transport{
				TLSHandshakeTimeout: 10 * time.Second,
				IdleConnTimeout:     90 * time.Second,
			},
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		log:      log,
		interval: interval,
		entries:  make(map[string]*entryState),
	}
}

// IDs returns the ids last reported for the pattern entry. ok is false when
// there is no successful list for the entry's current configuration.
func (r *Refresher) IDs(entry string) ([]string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	st, found := r.entries[entry]
	if !found || !st.ok {
		return nil, false
	}
	return st.ids, true
}

// Version changes whenever a list changes.
func (r *Refresher) Version() uint64 { return r.version.Load() }

// Start fetches all lists in the background, fetches the lists of new or
// changed pattern entries soon after the registry changes, and fetches
// everything again every interval. The returned function stops it and waits.
func (r *Refresher) Start() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		seen := r.reg.Version()
		r.Refresh(ctx, true)
		all := time.NewTicker(r.interval)
		defer all.Stop()
		watch := time.NewTicker(watchInterval)
		defer watch.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-all.C:
				seen = r.reg.Version()
				r.Refresh(ctx, true)
			case <-watch.C:
				if v := r.reg.Version(); v != seen {
					seen = v
					r.Refresh(ctx, false)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// Refresh fetches the lists of the pattern entries. With force every entry is
// fetched, otherwise only entries that are new or whose configuration changed.
// Entries that are no longer pattern entries are forgotten. A failed fetch
// keeps the last successful list of an unchanged configuration.
func (r *Refresher) Refresh(ctx context.Context, force bool) {
	current := make(map[string]proxy.Model)
	for _, m := range r.reg.AllModels() {
		if r.reg.IsPatternEntry(m.Name) {
			current[m.Name] = m
		}
	}

	changed := false
	r.mu.Lock()
	for name := range r.entries {
		if _, still := current[name]; !still {
			delete(r.entries, name)
			changed = true
		}
	}
	r.mu.Unlock()

	names := make([]string, 0, len(current))
	for name := range current {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if ctx.Err() != nil {
			break
		}
		m := current[name]
		sig := signature(m)
		r.mu.RLock()
		st, known := r.entries[name]
		skip := known && st.sig == sig && !force
		r.mu.RUnlock()
		if skip {
			continue
		}
		if r.refreshEntry(ctx, m, sig) {
			changed = true
		}
	}
	if changed {
		r.version.Add(1)
	}
}

// refreshEntry fetches the list of one entry and stores the result. It
// reports whether the visible list changed.
func (r *Refresher) refreshEntry(ctx context.Context, m proxy.Model, sig string) bool {
	targets := probeTargets(m)
	ids, err := r.fetchAll(ctx, targets)
	if errors.Is(err, health.ErrProbeNotApplicable) {
		r.mu.Lock()
		defer r.mu.Unlock()
		prev, known := r.entries[m.Name]
		r.entries[m.Name] = &entryState{sig: sig}
		return known && prev.ok
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	prev := r.entries[m.Name]
	if err != nil {
		code := codeNetwork
		var fe *fetchError
		if errors.As(err, &fe) {
			code = fe.code
		}
		first := prev == nil || !prev.failing
		if first && ctx.Err() == nil {
			r.log.LogAttrs(ctx, slog.LevelWarn, "upstream model list refresh failed, keeping previous list",
				slog.String("model", m.Name),
				slog.String("code", code),
			)
		}
		if prev != nil && prev.sig == sig {
			prev.failing = true
			return false
		}
		r.entries[m.Name] = &entryState{sig: sig, failing: true}
		return prev != nil && prev.ok
	}
	r.entries[m.Name] = &entryState{sig: sig, ids: ids, ok: true}
	return prev == nil || !prev.ok || !equalIDs(prev.ids, ids)
}

// fetchAll fetches the list of every target and returns the ids available on
// all of them, sorted. It fails when any target fails.
func (r *Refresher) fetchAll(ctx context.Context, targets []health.ProbeTarget) ([]string, error) {
	var common map[string]struct{}
	for _, t := range targets {
		ids, err := r.fetch(ctx, t)
		if err != nil {
			return nil, err
		}
		set := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			if common == nil {
				set[id] = struct{}{}
				continue
			}
			if _, both := common[id]; both {
				set[id] = struct{}{}
			}
		}
		common = set
	}
	out := make([]string, 0, len(common))
	for id := range common {
		out = append(out, id)
	}
	sort.Strings(out)
	return out, nil
}

// fetch asks one provider for its model list and returns the valid ids.
func (r *Refresher) fetch(ctx context.Context, t health.ProbeTarget) ([]string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := health.BuildProbeRequest(reqCtx, health.IntentModelsList, t)
	if err != nil {
		if errors.Is(err, health.ErrProbeNotApplicable) {
			return nil, err
		}
		return nil, &fetchError{code: codeRequest}
	}
	if t.Provider == "anthropic" {
		q := req.URL.Query()
		q.Set("limit", anthropicPageLimit)
		req.URL.RawQuery = q.Encode()
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, &fetchError{code: codeNetwork}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &fetchError{code: codeHTTPStatus}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, &fetchError{code: codeNetwork}
	}
	if len(body) > maxBodyBytes {
		return nil, &fetchError{code: codeTooLarge}
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, &fetchError{code: codeInvalidData}
	}
	ids := make([]string, 0, len(parsed.Data))
	for _, d := range parsed.Data {
		if modelpattern.ValidID(d.ID) {
			ids = append(ids, d.ID)
		}
	}
	return ids, nil
}

// probeTargets returns one probe target per serving endpoint of the entry:
// its deployments, or the entry itself.
func probeTargets(m proxy.Model) []health.ProbeTarget {
	if len(m.Deployments) == 0 {
		return []health.ProbeTarget{{
			ModelName: m.Name,
			Provider:  m.Provider,
			BaseURL:   m.BaseURL,
			APIKey:    m.APIKey,
		}}
	}
	targets := make([]health.ProbeTarget, len(m.Deployments))
	for i, d := range m.Deployments {
		targets[i] = health.ProbeTarget{
			ModelName: m.Name,
			Provider:  d.Provider,
			BaseURL:   d.BaseURL,
			APIKey:    d.APIKey,
		}
	}
	return targets
}

// signature identifies the endpoints and credentials of an entry. Keys enter
// as a hash only.
func signature(m proxy.Model) string {
	h := sha256.New()
	for _, t := range probeTargets(m) {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00", t.Provider, t.BaseURL, t.APIKey)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func equalIDs(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
