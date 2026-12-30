// Package upstreammodels keeps the model ids that the upstream providers of
// pattern entries report for the configured credentials. The lists feed
// GET /v1/models and the model discovery of the admin API through
// proxy.UpstreamModelSource. They are fetched in the background only, never
// on the request path, and contain model ids only. Lists are fetched from the
// OpenAI-compatible and Anthropic /models endpoints and from the Gemini API;
// Vertex, Azure and Bedrock have no list VoidLLM can fetch, so their entries
// use the price catalog.
package upstreammodels

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/voidmind-io/voidllm/internal/health"
	"github.com/voidmind-io/voidllm/internal/modelpattern"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/recovery"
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
	// geminiPageSize is the page size asked of the Gemini list.
	geminiPageSize = "1000"
	// maxPages bounds how many pages of one list are followed.
	maxPages = 10
	// geminiModelPrefix precedes every id of the Gemini list.
	geminiModelPrefix = "models/"
)

// Fixed failure codes. They are the only description of a failure that is
// logged; upstream response text and URLs never are.
const (
	codeNetwork     = "network"
	codeHTTPStatus  = "http_status"
	codeTooLarge    = "too_large"
	codeInvalidData = "invalid_data"
	codeRequest     = "request"
	codeIncomplete  = "incomplete"
)

// fetchError is a failed fetch with a fixed code.
type fetchError struct{ code string }

func (e *fetchError) Error() string { return "upstream model list " + e.code }

// entryState is the last known list of one pattern entry.
type entryState struct {
	// fp identifies the configuration the list was fetched with.
	fp fingerprint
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
				Proxy:               http.ProxyFromEnvironment,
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

// IDs returns the ids last reported for the pattern entry m. ok is false when
// there is no successful list for the entry's current configuration: a list
// fetched with another provider, base URL or key is never returned.
func (r *Refresher) IDs(m *proxy.Model) ([]string, bool) {
	fp := fingerprintOf(*m)
	r.mu.RLock()
	defer r.mu.RUnlock()
	st, found := r.entries[m.Name]
	if !found || !st.ok || !st.fp.equal(fp) {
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
// keeps the last successful list of an unchanged configuration. The version
// changes with every entry whose visible list changes.
func (r *Refresher) Refresh(ctx context.Context, force bool) {
	current := make(map[string]proxy.Model)
	for _, m := range r.reg.AllModels() {
		if r.reg.IsPatternEntry(m.Name) {
			current[m.Name] = m
		}
	}

	r.mu.Lock()
	for name := range r.entries {
		if _, still := current[name]; !still {
			delete(r.entries, name)
			r.version.Add(1)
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
		fp := fingerprintOf(m)
		r.mu.RLock()
		st, known := r.entries[name]
		skip := known && st.fp.equal(fp) && !force
		r.mu.RUnlock()
		if skip {
			continue
		}
		r.refreshEntry(ctx, m, fp)
	}
}

// stale reports whether the entry no longer exists as a pattern entry with the
// configuration identified by fp, so a result fetched with fp must not be
// published.
func (r *Refresher) stale(name string, fp fingerprint) bool {
	live, found := r.reg.Entry(name)
	return !found || !r.reg.IsPatternEntry(name) || !fingerprintOf(live).equal(fp)
}

// refreshEntry fetches the list of one entry and stores the result unless the
// entry changed while the fetch was in flight. The check and the store happen
// under the same write lock. The version is bumped when the visible list of
// the entry changed.
func (r *Refresher) refreshEntry(ctx context.Context, m proxy.Model, fp fingerprint) {
	targets := probeTargets(m)
	// A recovered fetch is handled like any failed one.
	ids, err := recovery.Value(r.log, "upstreammodels.fetch", func() ([]string, error) {
		return r.fetchAll(ctx, targets, m.Type)
	})
	if ctx.Err() != nil {
		return
	}
	notApplicable := errors.Is(err, health.ErrProbeNotApplicable)

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stale(m.Name, fp) {
		return
	}
	prev := r.entries[m.Name]
	if notApplicable {
		r.entries[m.Name] = &entryState{fp: fp}
		if prev != nil && prev.ok {
			r.version.Add(1)
		}
		return
	}
	if err != nil {
		code := codeNetwork
		var fe *fetchError
		if errors.As(err, &fe) {
			code = fe.code
		}
		if prev == nil || !prev.failing {
			r.log.LogAttrs(ctx, slog.LevelWarn, "upstream model list refresh failed, keeping previous list",
				slog.String("model", m.Name),
				slog.String("code", code),
			)
		}
		if prev != nil && prev.fp.equal(fp) {
			prev.failing = true
			return
		}
		r.entries[m.Name] = &entryState{fp: fp, failing: true}
		if prev != nil && prev.ok {
			r.version.Add(1)
		}
		return
	}
	r.entries[m.Name] = &entryState{fp: fp, ids: ids, ok: true}
	if prev == nil || !prev.ok || !prev.fp.equal(fp) || !equalIDs(prev.ids, ids) {
		r.version.Add(1)
	}
}

// fetchAll fetches the list of every target and returns the ids available on
// all of them, sorted. It fails when any target fails.
func (r *Refresher) fetchAll(ctx context.Context, targets []health.ProbeTarget, modelType string) ([]string, error) {
	var common map[string]struct{}
	for _, t := range targets {
		ids, err := r.fetch(ctx, t, modelType)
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

// page is one parsed page of a model list.
type page struct {
	ids []string
	// next is the cursor of the next page; empty on the last page.
	next string
}

// fetch asks one provider for its model list, following pagination for up to
// maxPages pages, and returns the valid ids. A list without any valid id is
// invalid, so an error body or an emptied list never replaces a good one.
func (r *Refresher) fetch(ctx context.Context, t health.ProbeTarget, modelType string) ([]string, error) {
	var all []string
	cursor := ""
	seen := make(map[string]struct{})
	for i := 0; i < maxPages; i++ {
		p, err := r.fetchPage(ctx, t, cursor, modelType)
		if err != nil {
			return nil, err
		}
		if i > 0 && len(p.ids) == 0 {
			return nil, &fetchError{code: codeIncomplete}
		}
		all = append(all, p.ids...)
		if p.next == "" {
			if len(all) == 0 {
				return nil, &fetchError{code: codeInvalidData}
			}
			return all, nil
		}
		if _, repeated := seen[p.next]; repeated || p.next == cursor {
			return nil, &fetchError{code: codeIncomplete}
		}
		seen[p.next] = struct{}{}
		cursor = p.next
	}
	return nil, &fetchError{code: codeIncomplete}
}

// buildRequest builds the list request of one page for the provider of t.
func buildRequest(ctx context.Context, t health.ProbeTarget, cursor string) (*http.Request, error) {
	if t.Provider == "gemini" {
		u := strings.TrimRight(t.BaseURL, "/") + "/v1beta/models"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, &fetchError{code: codeRequest}
		}
		q := req.URL.Query()
		q.Set("pageSize", geminiPageSize)
		if cursor != "" {
			q.Set("pageToken", cursor)
		}
		req.URL.RawQuery = q.Encode()
		if t.APIKey != "" {
			req.Header.Set("x-goog-api-key", t.APIKey)
		}
		return req, nil
	}
	req, err := health.BuildProbeRequest(ctx, health.IntentModelsList, t)
	if err != nil {
		if errors.Is(err, health.ErrProbeNotApplicable) {
			return nil, err
		}
		return nil, &fetchError{code: codeRequest}
	}
	if t.Provider == "anthropic" {
		q := req.URL.Query()
		q.Set("limit", anthropicPageLimit)
		if cursor != "" {
			q.Set("after_id", cursor)
		}
		req.URL.RawQuery = q.Encode()
	}
	return req, nil
}

// fetchPage requests and parses one page of the list.
func (r *Refresher) fetchPage(ctx context.Context, t health.ProbeTarget, cursor, modelType string) (page, error) {
	reqCtx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := buildRequest(reqCtx, t, cursor)
	if err != nil {
		return page{}, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return page{}, &fetchError{code: codeNetwork}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return page{}, &fetchError{code: codeHTTPStatus}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return page{}, &fetchError{code: codeNetwork}
	}
	if len(body) > maxBodyBytes {
		return page{}, &fetchError{code: codeTooLarge}
	}
	return parsePage(t.Provider, modelType, body)
}

// parsePage extracts the ids and the next cursor from a response body. The
// list must be present as a JSON array; a missing, null or non-array list is
// invalid.
func parsePage(providerName, modelType string, body []byte) (page, error) {
	var parsed struct {
		Data          json.RawMessage `json:"data"`
		HasMore       bool            `json:"has_more"`
		LastID        string          `json:"last_id"`
		Models        json.RawMessage `json:"models"`
		NextPageToken string          `json:"nextPageToken"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return page{}, &fetchError{code: codeInvalidData}
	}
	raw := parsed.Data
	if providerName == "gemini" {
		raw = parsed.Models
	}
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '[' {
		return page{}, &fetchError{code: codeInvalidData}
	}
	var items []struct {
		ID                         string   `json:"id"`
		Name                       string   `json:"name"`
		SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return page{}, &fetchError{code: codeInvalidData}
	}
	p := page{ids: make([]string, 0, len(items))}
	for _, it := range items {
		id := it.ID
		if providerName == "gemini" {
			if !geminiSupports(it.SupportedGenerationMethods, modelType) {
				continue
			}
			id = strings.TrimPrefix(it.Name, geminiModelPrefix)
		}
		if modelpattern.ValidID(id) {
			p.ids = append(p.ids, id)
		}
	}
	switch {
	case providerName == "anthropic" && parsed.HasMore:
		if parsed.LastID == "" {
			return page{}, &fetchError{code: codeIncomplete}
		}
		p.next = parsed.LastID
	case providerName == "gemini":
		p.next = parsed.NextPageToken
	}
	return p, nil
}

// geminiSupports reports whether a Gemini model with the given generation
// methods serves the entry type: generateContent for chat entries,
// embedContent or batchEmbedContents for embedding entries. Other types are
// not filtered.
func geminiSupports(methods []string, modelType string) bool {
	var want []string
	switch modelType {
	case "", "chat":
		want = []string{"generateContent"}
	case "embedding":
		want = []string{"embedContent", "batchEmbedContents"}
	default:
		return true
	}
	for _, m := range methods {
		for _, w := range want {
			if m == w {
				return true
			}
		}
	}
	return false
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

// fingerprint identifies the endpoints and credentials of an entry. sig covers
// the non-secret target fields. keys holds the API key of every target as it
// was when the list was fetched; they stay in process memory like the
// registry's own copies, are compared in constant time and never logged.
type fingerprint struct {
	sig  string
	keys []string
}

// fingerprintOf returns the fingerprint of the current configuration of m.
func fingerprintOf(m proxy.Model) fingerprint {
	targets := probeTargets(m)
	fp := fingerprint{sig: signature(m), keys: make([]string, len(targets))}
	for i, t := range targets {
		fp.keys[i] = t.APIKey
	}
	return fp
}

// equal reports whether both fingerprints describe the same configuration.
func (f fingerprint) equal(o fingerprint) bool {
	if f.sig != o.sig || len(f.keys) != len(o.keys) {
		return false
	}
	same := 1
	for i := range f.keys {
		same &= subtle.ConstantTimeCompare([]byte(f.keys[i]), []byte(o.keys[i]))
	}
	return same == 1
}

// signature identifies the non-secret endpoint fields of an entry.
func signature(m proxy.Model) string {
	h := sha256.New()
	for _, t := range probeTargets(m) {
		h.Write([]byte(t.Provider))
		h.Write([]byte{0})
		h.Write([]byte(t.BaseURL))
		h.Write([]byte{0})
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
