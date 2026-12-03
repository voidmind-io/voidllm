package pricing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeStore struct {
	mu   sync.Mutex
	data map[string]string
}

func newFakeStore() *fakeStore { return &fakeStore{data: map[string]string{}} }

func (s *fakeStore) GetSetting(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[key], nil
}

func (s *fakeStore) SetSetting(_ context.Context, key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = value
	return nil
}

// fakeSource serves a models.dev v2 tree from the fixture shards.
type fakeSource struct {
	t      *testing.T
	mu     sync.Mutex
	shards map[string][]byte
	hashes map[string]string
	etag   string
	fail   int // HTTP status to answer with, 0 for none
	badIdx bool
	huge   bool
	hits   map[string]int
	agents []string
	srv    *httptest.Server
}

func newFakeSource(t *testing.T) *fakeSource {
	t.Helper()
	f := &fakeSource{t: t, shards: fixtureShards(t), hashes: map[string]string{}, etag: `"v1"`, hits: map[string]int{}}
	for _, src := range providerSources {
		f.hashes[src] = "hash-" + src
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeSource) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hits[r.URL.Path]++
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	if f.fail != 0 {
		http.Error(w, "boom", f.fail)
		return
	}
	if f.huge {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bytes.Repeat([]byte(" "), maxResponseBytes+10))
		return
	}
	if r.URL.Path == "/index.json" {
		if f.badIdx {
			_, _ = w.Write([]byte("not json"))
			return
		}
		if r.Header.Get("If-None-Match") == f.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		type p struct {
			Hash string `json:"hash"`
		}
		idx := struct {
			Providers map[string]p `json:"providers"`
		}{Providers: map[string]p{"unrelated": {Hash: "x"}}}
		for src, h := range f.hashes {
			idx.Providers[src] = p{Hash: h}
		}
		w.Header().Set("ETag", f.etag)
		_ = json.NewEncoder(w).Encode(idx)
		return
	}
	src := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/providers/"), ".json")
	data, ok := f.shards[src]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(data)
}

func (f *fakeSource) shardHits() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for p, c := range f.hits {
		if strings.HasPrefix(p, "/providers/") {
			n += c
		}
	}
	return n
}

type warnCounter struct {
	mu sync.Mutex
	n  int
}

func (w *warnCounter) Enabled(context.Context, slog.Level) bool { return true }
func (w *warnCounter) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn {
		w.mu.Lock()
		w.n++
		w.mu.Unlock()
	}
	return nil
}
func (w *warnCounter) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *warnCounter) WithGroup(string) slog.Handler      { return w }
func (w *warnCounter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.n
}

var refreshNow = time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)

func newTestManager(t *testing.T, f *fakeSource, store Store, warns *warnCounter) *Manager {
	t.Helper()
	m, err := NewManager(Options{
		Enabled: true,
		Store:   store,
		Client:  NewClient(f.srv.URL, "VoidLLM/test", nil),
		Now:     func() time.Time { return refreshNow },
		Log:     slog.New(warns),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return m
}

func TestManager_RefreshSwapsAndCaches(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	store := newFakeStore()
	m := newTestManager(t, f, store, &warnCounter{})

	before := m.Catalog()
	m.RefreshOnce(context.Background())

	got := m.Catalog()
	if got == before {
		t.Fatal("catalog was not swapped")
	}
	if got.SnapshotDate != "2026-12-10" {
		t.Errorf("snapshot = %q", got.SnapshotDate)
	}
	if _, ok := got.Lookup("anthropic", "claude-opus-4-7", ""); !ok {
		t.Error("refreshed catalog misses claude-opus-4-7")
	}
	st := m.Status()
	if !st.Enabled || st.LastErrorCode != "" || !st.LastRefreshAt.Equal(refreshNow) {
		t.Errorf("status = %+v", st)
	}
	cached, _ := store.GetSetting(context.Background(), CacheSettingKey)
	if cached == "" {
		t.Fatal("catalog was not cached")
	}
	if _, err := Parse([]byte(cached)); err != nil {
		t.Errorf("cached catalog invalid: %v", err)
	}
	for _, ua := range f.agents {
		if ua != "VoidLLM/test" {
			t.Errorf("user agent = %q", ua)
		}
	}
}

func TestManager_NotModifiedAndChangedHash(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	m := newTestManager(t, f, newFakeStore(), &warnCounter{})
	ctx := context.Background()

	m.RefreshOnce(ctx)
	first := m.Catalog()
	hits := f.shardHits()
	if hits != len(providerSources) {
		t.Fatalf("first refresh fetched %d shards, want %d", hits, len(providerSources))
	}

	m.RefreshOnce(ctx) // index answers 304
	if f.shardHits() != hits {
		t.Error("304 refresh downloaded shards")
	}
	if m.Catalog() != first {
		t.Error("304 refresh swapped the catalog")
	}

	// Index changes (new ETag) but only the openai hash differs.
	f.mu.Lock()
	f.etag = `"v2"`
	f.hashes["openai"] = "hash-openai-2"
	f.mu.Unlock()
	m.RefreshOnce(ctx)
	if got := f.shardHits() - hits; got != 1 {
		t.Errorf("changed-hash refresh fetched %d shards, want 1", got)
	}
	second := m.Catalog()
	if second == first {
		t.Fatal("catalog not swapped after hash change")
	}
	if second.Hashes["openai"] != "hash-openai-2" {
		t.Errorf("hash not recorded: %v", second.Hashes)
	}

	// New ETag but identical hashes: nothing to do.
	f.mu.Lock()
	f.etag = `"v3"`
	f.mu.Unlock()
	hits = f.shardHits()
	m.RefreshOnce(ctx)
	if f.shardHits() != hits || m.Catalog() != second {
		t.Error("unchanged hashes caused a download or swap")
	}
}

func TestManager_FailureKeepsPreviousAndWarnsOncePerStreak(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	warns := &warnCounter{}
	m := newTestManager(t, f, newFakeStore(), warns)
	ctx := context.Background()
	prev := m.Catalog()

	f.mu.Lock()
	f.fail = http.StatusBadGateway
	f.mu.Unlock()
	m.RefreshOnce(ctx)
	m.RefreshOnce(ctx)
	if m.Catalog() != prev {
		t.Fatal("failure replaced the catalog")
	}
	if warns.count() != 1 {
		t.Errorf("warnings = %d, want 1 per streak", warns.count())
	}
	if st := m.Status(); st.LastErrorCode != ErrCodeHTTPStatus {
		t.Errorf("code = %q", st.LastErrorCode)
	}

	f.mu.Lock()
	f.fail = 0
	f.mu.Unlock()
	m.RefreshOnce(ctx)
	if st := m.Status(); st.LastErrorCode != "" {
		t.Errorf("code after success = %q", st.LastErrorCode)
	}

	f.mu.Lock()
	f.fail = http.StatusBadGateway
	f.etag = `"other"`
	f.mu.Unlock()
	m.RefreshOnce(ctx)
	if warns.count() != 2 {
		t.Errorf("warnings = %d, want 2 after a new streak", warns.count())
	}
}

func TestManager_InvalidDataRejected(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		mutate   func(f *fakeSource)
		wantCode string
	}{
		{"index not json", func(f *fakeSource) { f.badIdx = true }, ErrCodeInvalidData},
		{"shard without priced models", func(f *fakeSource) {
			f.shards["openai"] = []byte(`{"models":{"x":{"cost":{"text":{"input":{"price":-4},"output":{"price":1}}}}}}`)
		}, ErrCodeInvalidData},
		{"shard not json", func(f *fakeSource) { f.shards["anthropic"] = []byte("<html>") }, ErrCodeInvalidData},
		{"provider missing from index", func(f *fakeSource) { delete(f.hashes, "xai") }, ErrCodeInvalidData},
		{"response too large", func(f *fakeSource) { f.huge = true }, ErrCodeTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeSource(t)
			store := newFakeStore()
			m := newTestManager(t, f, store, &warnCounter{})
			prev := m.Catalog()
			tt.mutate(f)
			m.RefreshOnce(context.Background())
			if m.Catalog() != prev {
				t.Fatal("invalid data replaced the catalog")
			}
			if got := m.Status().LastErrorCode; got != tt.wantCode {
				t.Errorf("code = %q, want %q", got, tt.wantCode)
			}
			if v, _ := store.GetSetting(context.Background(), CacheSettingKey); v != "" {
				t.Error("invalid data was cached")
			}
		})
	}
}

func TestManager_LoadCacheAtStartup(t *testing.T) {
	t.Parallel()
	emb, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	build := func(date string) string {
		ts, perr := time.Parse(time.RFC3339, date)
		if perr != nil {
			t.Fatal(perr)
		}
		providers := make(map[string]map[string]Entry)
		for vl := range providerSources {
			providers[vl] = map[string]Entry{"filler": {Input: 1, Output: fp(1)}}
		}
		providers[ProviderOpenAI]["cache-only-model"] = Entry{Input: 1, Output: fp(2)}
		c, err := New(ts, nil, providers)
		if err != nil {
			t.Fatal(err)
		}
		b, err := c.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	gen, perr := time.Parse(time.RFC3339, emb.GeneratedAt)
	if perr != nil {
		t.Fatal(perr)
	}
	rfc := func(ts time.Time) string { return ts.UTC().Format(time.RFC3339) }
	newer := rfc(gen.AddDate(1, 0, 0))

	tests := []struct {
		name      string
		value     string
		wantCache bool
	}{
		{"newer cache is used", build(newer), true},
		{"older cache is ignored", build("2000-01-01T00:00:00Z"), false},
		{"cache one second newer than the embedded catalog is used", build(rfc(gen.Add(time.Second))), true},
		{"cache generated at the same time is ignored", build(rfc(gen)), false},
		{"cache just before the embedded catalog is ignored", build(rfc(gen.Add(-time.Second))), false},
		{"corrupt cache is ignored", "{broken", false},
		{"invalid prices are ignored", `{"source":"models.dev","snapshot_date":"2030-01-01","generated_at":"` + newer + `","fetched_at":"` + newer + `","providers":{"openai":{"m":{"input":-1}}}}`, false},
		{"empty cache is ignored", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := newFakeStore()
			store.data[CacheSettingKey] = tt.value
			f := newFakeSource(t)
			f.mu.Lock()
			f.fail = http.StatusServiceUnavailable
			f.mu.Unlock()
			m := newTestManager(t, f, store, &warnCounter{})
			m.LoadCache(context.Background())
			_, ok := m.Catalog().Lookup("openai", "cache-only-model", "")
			if ok != tt.wantCache {
				t.Errorf("cache used = %v, want %v", ok, tt.wantCache)
			}
			if _, ok := m.Catalog().Lookup("anthropic", "claude-opus-4-7", ""); !ok && !tt.wantCache {
				t.Error("embedded catalog lost")
			}
		})
	}
}

func TestManager_DisabledMakesNoRequests(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	store := newFakeStore()
	store.data[CacheSettingKey] = "{}"
	m, err := NewManager(Options{Enabled: false, Store: store, Client: NewClient(f.srv.URL, "x", nil)})
	if err != nil {
		t.Fatal(err)
	}
	stop := m.Start(context.Background())
	stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.hits) != 0 {
		t.Errorf("disabled manager made requests: %v", f.hits)
	}
	if m.Status().Enabled {
		t.Error("status reports enabled")
	}
}

func TestManager_StartRefreshesAndStops(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	m := newTestManager(t, f, newFakeStore(), &warnCounter{})
	stop := m.Start(context.Background())
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	for m.Catalog().SnapshotDate != "2026-12-10" {
		if time.Now().After(deadline) {
			t.Fatal("refresh did not run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
}

func TestClient_RefusesCrossHostRedirect(t *testing.T) {
	t.Parallel()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"providers":{}}`))
	}))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/index.json", http.StatusFound)
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "x", nil)
	_, _, err := c.Build(context.Background(), nil, "", refreshNow)
	if err == nil || ErrorCode(err) != ErrCodeNetwork {
		t.Fatalf("err = %v, want network error", err)
	}
	_ = fmt.Sprint(err)
}

type flakyStore struct {
	*fakeStore
	mu    sync.Mutex
	fails int
	sets  int
}

func (s *flakyStore) SetSetting(ctx context.Context, key, value string) error {
	s.mu.Lock()
	s.sets++
	if s.fails > 0 {
		s.fails--
		s.mu.Unlock()
		return fmt.Errorf("db down")
	}
	s.mu.Unlock()
	return s.fakeStore.SetSetting(ctx, key, value)
}

func TestManager_RetriesCacheWriteOnNextRun(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	store := &flakyStore{fakeStore: newFakeStore(), fails: 1}
	m := newTestManager(t, f, store, &warnCounter{})
	ctx := context.Background()

	m.RefreshOnce(ctx)
	if v, _ := store.GetSetting(ctx, CacheSettingKey); v != "" {
		t.Fatal("cache written despite failure")
	}
	// Index unchanged (304), catalog unchanged, but the cache is retried.
	m.RefreshOnce(ctx)
	v, _ := store.GetSetting(ctx, CacheSettingKey)
	if v == "" {
		t.Fatal("cache write was not retried")
	}
	if _, err := Parse([]byte(v)); err != nil {
		t.Errorf("cached catalog invalid: %v", err)
	}
	m.RefreshOnce(ctx)
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.sets != 2 {
		t.Errorf("SetSetting calls = %d, want 2 (no write once clean)", store.sets)
	}
}

func TestManager_RefreshRecordsOnlyIndexHashes(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	m := newTestManager(t, f, newFakeStore(), &warnCounter{})
	m.RefreshOnce(context.Background())
	got := m.Catalog().Hashes
	if len(got) != len(providerSources) {
		t.Fatalf("hashes = %v", got)
	}
	for src, h := range got {
		if h != "hash-"+src {
			t.Errorf("hash %s = %q", src, h)
		}
	}
}

func TestManager_CacheRejectsOversizedCatalog(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	store := newFakeStore()
	m := newTestManager(t, f, store, &warnCounter{})
	big := make(map[string]Entry, 200000)
	for i := 0; i < 200000; i++ {
		big[fmt.Sprintf("model-with-a-long-identifier-%d", i)] = Entry{Input: 1, Output: fp(2), CanonicalID: "vendor/some-canonical-identifier"}
	}
	c := &Catalog{Source: SourceName, License: LicenseName, SnapshotDate: "2026-12-01",
		FetchedAt: "2026-12-01T00:00:00Z", Providers: map[string]map[string]Entry{ProviderOpenAI: big}}
	if err := m.cache(context.Background(), c); err == nil {
		t.Fatal("expected size error")
	}
	if v, _ := store.GetSetting(context.Background(), CacheSettingKey); v != "" {
		t.Error("oversized catalog was cached")
	}
}

func TestManager_ConcurrentRefreshIsSerialized(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	m := newTestManager(t, f, newFakeStore(), &warnCounter{})
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.RefreshOnce(context.Background())
			_ = m.Status()
			_ = m.Catalog()
		}()
	}
	wg.Wait()
	if got := f.shardHits(); got != len(providerSources) {
		t.Errorf("shard downloads = %d, want %d (serialized runs reuse the first result)", got, len(providerSources))
	}
}

func TestManager_DirtyCacheRetriedBeforeNetworkEvenWhenFetchFails(t *testing.T) {
	t.Parallel()
	f := newFakeSource(t)
	store := &flakyStore{fakeStore: newFakeStore(), fails: 1}
	m := newTestManager(t, f, store, &warnCounter{})
	ctx := context.Background()

	m.RefreshOnce(ctx) // swaps the catalog, cache write fails
	if v, _ := store.GetSetting(ctx, CacheSettingKey); v != "" {
		t.Fatal("cache written despite failure")
	}
	f.mu.Lock()
	f.fail = http.StatusBadGateway
	f.mu.Unlock()
	m.RefreshOnce(ctx) // network fails, the pending cache write still happens
	if v, _ := store.GetSetting(ctx, CacheSettingKey); v == "" {
		t.Fatal("cache write was not retried while the network failed")
	}
}
