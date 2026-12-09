package upstreammodels

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pricing"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// listServer answers GET .../models with the configured ids and counts hits.
type listServer struct {
	*httptest.Server
	mu     sync.Mutex
	ids    []string
	status int
	hits   atomic.Int32
	header http.Header
	query  string
}

func newListServer(t *testing.T, ids ...string) *listServer {
	t.Helper()
	s := &listServer{ids: ids, status: http.StatusOK}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.header = r.Header.Clone()
		s.query = r.URL.RawQuery
		if s.status != http.StatusOK {
			http.Error(w, "secret upstream text", s.status)
			return
		}
		var b strings.Builder
		b.WriteString(`{"data":[`)
		for i, id := range s.ids {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"id":%q}`, id)
		}
		b.WriteString(`]}`)
		_, _ = io.WriteString(w, b.String())
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *listServer) set(status int, ids ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status, s.ids = status, ids
}

func testRegistry(t *testing.T, models ...config.ModelConfig) *proxy.Registry {
	t.Helper()
	reg, err := proxy.NewRegistry(models)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func expand(reg *proxy.Registry, cat *pricing.Catalog, name string) []string {
	var out []string
	for _, x := range reg.ExpandPattern(cat, name) {
		out = append(out, x.ID)
	}
	return out
}

// idsOf returns the list the refresher reports for the current configuration
// of the registry entry name.
func idsOf(r *Refresher, reg *proxy.Registry, name string) ([]string, bool) {
	m, found := reg.Entry(name)
	if !found {
		return nil, false
	}
	return r.IDs(&m)
}

func testCatalog(t *testing.T) *pricing.Catalog {
	t.Helper()
	cat, err := pricing.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

func quietLogger() (*slog.Logger, *strings.Builder) {
	var b strings.Builder
	return slog.New(slog.NewTextHandler(&b, nil)), &b
}

func TestRefresher_OpenAIShapeFiltersByPrefix(t *testing.T) {
	t.Parallel()
	srv := newListServer(t, "gpt-5", "gpt-4o", "whisper-1", "text-embedding-3-small")
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: srv.URL, APIKey: "sk-test"})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)

	if got := expand(reg, nil, "gpt-*"); got != nil {
		// Before the first fetch and without a catalog nothing is listed.
		t.Errorf("before fetch = %v", got)
	}
	r.Refresh(context.Background(), true)

	got := expand(reg, nil, "gpt-*")
	if !reflect.DeepEqual(got, []string{"gpt-4o", "gpt-5"}) {
		t.Errorf("expansion = %v, want [gpt-4o gpt-5]", got)
	}
	if auth := srv.header.Get("Authorization"); auth != "Bearer sk-test" {
		t.Errorf("Authorization = %q", auth)
	}
}

func TestRefresher_AnthropicShape(t *testing.T) {
	t.Parallel()
	srv := newListServer(t, "claude-opus-5", "claude-sonnet-5", "other")
	reg := testRegistry(t, config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: srv.URL, APIKey: "ak-test"})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)

	if got := expand(reg, nil, "claude-*"); !reflect.DeepEqual(got, []string{"claude-opus-5", "claude-sonnet-5"}) {
		t.Errorf("expansion = %v", got)
	}
	if srv.header.Get("x-api-key") != "ak-test" || srv.header.Get("anthropic-version") == "" {
		t.Errorf("anthropic headers = %v", srv.header)
	}
	if !strings.Contains(srv.query, "limit=1000") {
		t.Errorf("query = %q, want limit=1000", srv.query)
	}
}

func TestRefresher_DeploymentsIntersect(t *testing.T) {
	t.Parallel()
	a := newListServer(t, "gpt-5", "gpt-4o", "gpt-only-a")
	b := newListServer(t, "gpt-5", "gpt-4o", "gpt-only-b")
	reg := testRegistry(t, config.ModelConfig{
		Name: "gpt-*", Match: "prefix", Provider: "openai",
		Deployments: []config.DeploymentConfig{
			{Name: "a", Provider: "openai", BaseURL: a.URL, APIKey: "k"},
			{Name: "b", Provider: "openai", BaseURL: b.URL, APIKey: "k"},
		},
	})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)
	if got := expand(reg, nil, "gpt-*"); !reflect.DeepEqual(got, []string{"gpt-4o", "gpt-5"}) {
		t.Errorf("expansion = %v, want the ids both deployments serve", got)
	}
}

func TestRefresher_FailureKeepsLastGoodAndLogsFixedText(t *testing.T) {
	t.Parallel()
	srv := newListServer(t, "gpt-5")
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: srv.URL, APIKey: "sk-secret"})
	log, logs := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)

	srv.set(http.StatusInternalServerError)
	r.Refresh(context.Background(), true)
	r.Refresh(context.Background(), true)

	if got := expand(reg, nil, "gpt-*"); !reflect.DeepEqual(got, []string{"gpt-5"}) {
		t.Errorf("expansion after failure = %v, want the last good list", got)
	}
	out := logs.String()
	if strings.Count(out, "refresh failed") != 1 {
		t.Errorf("want one warning per failure streak, logs:\n%s", out)
	}
	for _, leak := range []string{"secret upstream text", srv.URL, "sk-secret"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q:\n%s", leak, out)
		}
	}

	srv.set(http.StatusOK, "gpt-5", "gpt-6")
	r.Refresh(context.Background(), true)
	if got := expand(reg, nil, "gpt-*"); !reflect.DeepEqual(got, []string{"gpt-5", "gpt-6"}) {
		t.Errorf("expansion after recovery = %v", got)
	}
}

func TestRefresher_CatalogFallbackUntilFirstSuccess(t *testing.T) {
	t.Parallel()
	srv := newListServer(t, "claude-brand-new")
	srv.set(http.StatusUnauthorized)
	reg := testRegistry(t, config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: srv.URL, APIKey: "k"})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	cat := testCatalog(t)

	r.Refresh(context.Background(), true)
	fallback := expand(reg, cat, "claude-*")
	if len(fallback) == 0 {
		t.Fatal("no catalog fallback while the upstream list fails")
	}
	for _, id := range fallback {
		if id == "claude-brand-new" {
			t.Fatal("fallback contains an id the catalog does not know")
		}
	}

	srv.set(http.StatusOK, "claude-brand-new")
	r.Refresh(context.Background(), true)
	if got := expand(reg, cat, "claude-*"); !reflect.DeepEqual(got, []string{"claude-brand-new"}) {
		t.Errorf("expansion after success = %v, want only the upstream list", got)
	}
}

func TestRefresher_SelfHostedWithoutListListsNothing(t *testing.T) {
	t.Parallel()
	srv := newListServer(t)
	srv.set(http.StatusInternalServerError)
	reg := testRegistry(t, config.ModelConfig{Name: "local-*", Match: "prefix", Provider: "vllm", BaseURL: srv.URL})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)
	if got := expand(reg, testCatalog(t), "local-*"); len(got) != 0 {
		t.Errorf("expansion = %v, want none", got)
	}

	srv.set(http.StatusOK, "local-a", "local-b", "x")
	r.Refresh(context.Background(), true)
	if got := expand(reg, testCatalog(t), "local-*"); !reflect.DeepEqual(got, []string{"local-a", "local-b"}) {
		t.Errorf("expansion = %v", got)
	}
}

func TestRefresher_RequestPathNeverFetches(t *testing.T) {
	t.Parallel()
	srv := newListServer(t, "gpt-5")
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: srv.URL})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	for i := 0; i < 5; i++ {
		expand(reg, testCatalog(t), "gpt-*")
		idsOf(r, reg, "gpt-*")
	}
	if n := srv.hits.Load(); n != 0 {
		t.Errorf("%d upstream requests from the read path, want 0", n)
	}
}

func TestRefresher_ChangedEntryIsRefetchedAndRemovedEntryForgotten(t *testing.T) {
	t.Parallel()
	one := newListServer(t, "gpt-one")
	two := newListServer(t, "gpt-two")
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: one.URL})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), false)
	r.Refresh(context.Background(), false)
	if n := one.hits.Load(); n != 1 {
		t.Errorf("unchanged entry fetched %d times, want 1", n)
	}

	reg.ReplaceModel("gpt-*", proxy.Model{Name: "gpt-*", Provider: "openai", Type: "chat", BaseURL: two.URL, MatchPrefix: true})
	r.Refresh(context.Background(), false)
	if got := expand(reg, nil, "gpt-*"); !reflect.DeepEqual(got, []string{"gpt-two"}) {
		t.Errorf("expansion after change = %v", got)
	}

	reg.RemoveModel("gpt-*")
	r.Refresh(context.Background(), false)
	if _, ok := idsOf(r, reg, "gpt-*"); ok {
		t.Error("removed entry still has a list")
	}
}

func TestRefresher_StartAndStop(t *testing.T) {
	t.Parallel()
	srv := newListServer(t, "gpt-5")
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: srv.URL})
	log, _ := quietLogger()
	r := New(reg, time.Hour, log)
	reg.SetUpstreamModels(r)
	stop := r.Start()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := idsOf(r, reg, "gpt-*"); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if _, ok := idsOf(r, reg, "gpt-*"); !ok {
		t.Error("no list after start")
	}
}

func TestRefresher_SignatureChangesTriggerRefetch(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(m *proxy.Model, other string)
		want   []string
	}{
		{"base url", func(m *proxy.Model, other string) { m.BaseURL = other }, []string{"gpt-b"}},
		{"api key", func(m *proxy.Model, _ string) { m.APIKey = "sk-new" }, []string{"gpt-a"}},
		{"provider", func(m *proxy.Model, _ string) { m.Provider = "vllm" }, []string{"gpt-a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := newListServer(t, "gpt-a")
			b := newListServer(t, "gpt-b")
			reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: a.URL, APIKey: "sk-old"})
			log, _ := quietLogger()
			r := New(reg, 0, log)
			reg.SetUpstreamModels(r)
			r.Refresh(context.Background(), false)
			before := r.Version()

			m, ok := reg.ResolveConfigured("gpt-*")
			if !ok {
				t.Fatal("entry not found")
			}
			tc.change(&m, b.URL)
			reg.ReplaceModel("gpt-*", m)
			hitsBefore := a.hits.Load() + b.hits.Load()
			r.Refresh(context.Background(), false)
			if a.hits.Load()+b.hits.Load() != hitsBefore+1 {
				t.Errorf("changed configuration was not fetched exactly once")
			}
			if got := expand(reg, nil, "gpt-*"); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("expansion = %v, want %v", got, tc.want)
			}
			if tc.name == "base url" && r.Version() == before {
				t.Error("version did not change although the visible list did")
			}

			// An unchanged registry is not fetched again.
			hitsBefore = a.hits.Load() + b.hits.Load()
			r.Refresh(context.Background(), false)
			if a.hits.Load()+b.hits.Load() != hitsBefore {
				t.Error("unchanged entry fetched again")
			}
		})
	}
}

func TestRefresher_StartRefetchesAfterRegistryChange(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the registry watch interval")
	}
	t.Parallel()
	one := newListServer(t, "gpt-one")
	two := newListServer(t, "gpt-two")
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: one.URL})
	log, _ := quietLogger()
	r := New(reg, time.Hour, log)
	reg.SetUpstreamModels(r)
	stop := r.Start()
	defer stop()

	waitFor := func(want []string) bool {
		deadline := time.Now().Add(watchInterval + 5*time.Second)
		for time.Now().Before(deadline) {
			if got, ok := idsOf(r, reg, "gpt-*"); ok && reflect.DeepEqual(got, want) {
				return true
			}
			time.Sleep(50 * time.Millisecond)
		}
		return false
	}
	if !waitFor([]string{"gpt-one"}) {
		t.Fatal("initial list never arrived")
	}
	reg.ReplaceModel("gpt-*", proxy.Model{Name: "gpt-*", Provider: "openai", Type: "chat", BaseURL: two.URL, MatchPrefix: true})
	if !waitFor([]string{"gpt-two"}) {
		t.Fatal("registry change did not trigger a refetch")
	}
}

func TestRefresher_WarnsOncePerFailureStreakWithoutLeaks(t *testing.T) {
	t.Parallel()
	srv := newListServer(t)
	srv.set(http.StatusBadGateway)
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: srv.URL, APIKey: "sk-leaky"})
	var buf lockedBuffer
	r := New(reg, 0, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	reg.SetUpstreamModels(r)

	for i := 0; i < 3; i++ {
		r.Refresh(context.Background(), true)
	}
	out := buf.String()
	if n := strings.Count(out, "level=WARN"); n != 1 {
		t.Fatalf("WARN count = %d, want 1:\n%s", n, out)
	}
	if !strings.Contains(out, "code=http_status") || !strings.Contains(out, "model=gpt-*") {
		t.Errorf("warning lacks fixed code or model: %s", out)
	}
	for _, leak := range []string{"secret upstream text", srv.URL, "127.0.0.1", "sk-leaky", "Bearer"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q:\n%s", leak, out)
		}
	}

	// Recovery ends the streak, a new failure logs again.
	srv.set(http.StatusOK, "gpt-5")
	r.Refresh(context.Background(), true)
	srv.set(http.StatusBadGateway)
	r.Refresh(context.Background(), true)
	r.Refresh(context.Background(), true)
	if n := strings.Count(buf.String(), "level=WARN"); n != 2 {
		t.Errorf("WARN count after second streak = %d, want 2", n)
	}
}

func TestRefresher_NetworkFailureLogsFixedCode(t *testing.T) {
	t.Parallel()
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: url, APIKey: "sk-leaky"})
	var buf lockedBuffer
	r := New(reg, 0, slog.New(slog.NewTextHandler(&buf, nil)))
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)
	out := buf.String()
	if !strings.Contains(out, "code=network") {
		t.Errorf("want code=network:\n%s", out)
	}
	for _, leak := range []string{url, "127.0.0.1", "sk-leaky", "refused"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q:\n%s", leak, out)
		}
	}
}

func TestRefresher_DoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = io.WriteString(w, `{"data":[{"id":"gpt-redirected"}]}`)
	}))
	t.Cleanup(target.Close)
	var sawAuth atomic.Value
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization"))
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(redirector.Close)

	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: redirector.URL, APIKey: "sk-test"})
	log, logs := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)

	if targetHits.Load() != 0 {
		t.Error("redirect target was contacted")
	}
	if _, ok := idsOf(r, reg, "gpt-*"); ok {
		t.Error("a redirect response produced a list")
	}
	if !strings.Contains(logs.String(), "code=http_status") {
		t.Errorf("redirect not reported as http_status: %s", logs.String())
	}
}

func TestRefresher_BodyCap(t *testing.T) {
	t.Parallel()
	// idsFor builds a JSON list body of roughly the requested size.
	body := func(size int) string {
		var b strings.Builder
		b.WriteString(`{"data":[{"id":"gpt-first"}`)
		for i := 0; b.Len() < size-10; i++ {
			fmt.Fprintf(&b, `,{"id":"gpt-%06d"}`, i)
		}
		b.WriteString(`]}`)
		return b.String()
	}
	tests := []struct {
		name     string
		size     int
		wantList bool
		wantCode string
	}{
		{"just under 1 MB parses", maxBodyBytes - 1024, true, ""},
		{"over 1 MB is rejected", maxBodyBytes + 4096, false, "code=too_large"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := body(tc.size)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, payload)
			}))
			t.Cleanup(srv.Close)
			reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: srv.URL})
			log, logs := quietLogger()
			r := New(reg, 0, log)
			reg.SetUpstreamModels(r)
			r.Refresh(context.Background(), true)
			ids, ok := idsOf(r, reg, "gpt-*")
			if ok != tc.wantList {
				t.Fatalf("list present = %v, want %v", ok, tc.wantList)
			}
			if tc.wantList && len(ids) < 1000 {
				t.Errorf("only %d ids parsed", len(ids))
			}
			if tc.wantCode != "" && !strings.Contains(logs.String(), tc.wantCode) {
				t.Errorf("logs lack %s: %s", tc.wantCode, logs.String())
			}
		})
	}
}

func TestRefresher_InvalidBodyAndIDs(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `not json`)
	}))
	t.Cleanup(srv.Close)
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: srv.URL})
	log, logs := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)
	if !strings.Contains(logs.String(), "code=invalid_data") {
		t.Errorf("logs: %s", logs.String())
	}
}

// lockedBuffer is a goroutine-safe log sink.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestRefresher_IDsRequireCurrentConfiguration(t *testing.T) {
	t.Parallel()
	a := newListServer(t, "gpt-a")
	b := newListServer(t, "gpt-b")
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: a.URL, APIKey: "sk-1"})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)
	if _, ok := idsOf(r, reg, "gpt-*"); !ok {
		t.Fatal("no list after refresh")
	}

	// The registry changes; the refresher has not run yet. The old list
	// belongs to the old configuration and must not be served.
	reg.ReplaceModel("gpt-*", proxy.Model{Name: "gpt-*", Provider: "openai", Type: "chat", BaseURL: b.URL, APIKey: "sk-1", MatchPrefix: true})
	if got, ok := idsOf(r, reg, "gpt-*"); ok {
		t.Errorf("list of the previous base URL served: %v", got)
	}
	reg.ReplaceModel("gpt-*", proxy.Model{Name: "gpt-*", Provider: "openai", Type: "chat", BaseURL: a.URL, APIKey: "sk-2", MatchPrefix: true})
	if _, ok := idsOf(r, reg, "gpt-*"); ok {
		t.Error("list of the previous key served")
	}
	r.Refresh(context.Background(), false)
	if _, ok := idsOf(r, reg, "gpt-*"); !ok {
		t.Error("no list after refetch")
	}
}

func TestRefresher_InFlightFetchOfSupersededConfigurationIsDropped(t *testing.T) {
	t.Parallel()
	b := newListServer(t, "gpt-b")
	var reg *proxy.Registry
	var once sync.Once
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() {
			reg.ReplaceModel("gpt-*", proxy.Model{Name: "gpt-*", Provider: "openai", Type: "chat", BaseURL: b.URL, MatchPrefix: true})
		})
		_, _ = io.WriteString(w, `{"data":[{"id":"gpt-stale"}]}`)
	}))
	t.Cleanup(slow.Close)
	reg = testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: slow.URL})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	before := r.Version()
	r.Refresh(context.Background(), true)

	if got, ok := idsOf(r, reg, "gpt-*"); ok {
		t.Errorf("stale in-flight list published: %v", got)
	}
	if r.Version() != before {
		t.Error("version changed for a dropped result")
	}
	r.Refresh(context.Background(), false)
	if got, ok := idsOf(r, reg, "gpt-*"); !ok || !reflect.DeepEqual(got, []string{"gpt-b"}) {
		t.Errorf("list after the next pass = %v, %v", got, ok)
	}
}

func TestRefresher_VersionChangesPerEntry(t *testing.T) {
	t.Parallel()
	a := newListServer(t, "gpt-a")
	c := newListServer(t, "claude-a")
	reg := testRegistry(t,
		config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: a.URL},
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "openai", BaseURL: c.URL},
	)
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	// Entries are fetched in name order, so "gpt-*" is fetched after
	// "claude-*": its fetch sees whether the first entry already bumped the
	// version.
	var observed atomic.Uint64
	a.Server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		observed.Store(r.Version())
		_, _ = io.WriteString(w, `{"data":[{"id":"gpt-a"}]}`)
	})
	r.Refresh(context.Background(), true)
	if observed.Load() == 0 {
		t.Error("version did not change before the second entry was fetched")
	}
	if r.Version() < 2 {
		t.Errorf("version = %d, want one bump per changed entry", r.Version())
	}
}

func TestRefresher_InvalidListKeepsLastGood(t *testing.T) {
	t.Parallel()
	bodies := []struct{ name, body string }{
		{"empty object", `{}`},
		{"null data", `{"data":null}`},
		{"data not an array", `{"data":{"id":"gpt-x"}}`},
		{"empty array", `{"data":[]}`},
		{"no valid ids", `{"data":[{"id":""},{"id":"bad id"}]}`},
	}
	for _, tc := range bodies {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			body := `{"data":[{"id":"gpt-good"}]}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(srv.Close)
			reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: srv.URL})
			log, logs := quietLogger()
			r := New(reg, 0, log)
			reg.SetUpstreamModels(r)
			r.Refresh(context.Background(), true)

			mu.Lock()
			body = tc.body
			mu.Unlock()
			r.Refresh(context.Background(), true)
			if got, ok := idsOf(r, reg, "gpt-*"); !ok || !reflect.DeepEqual(got, []string{"gpt-good"}) {
				t.Errorf("list = %v, %v; want the last good list", got, ok)
			}
			if !strings.Contains(logs.String(), "code=invalid_data") {
				t.Errorf("logs: %s", logs.String())
			}
		})
	}
}

func TestRefresher_InvalidFirstListFallsBackToCatalog(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	reg := testRegistry(t, config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: srv.URL, APIKey: "k"})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)
	if got := expand(reg, testCatalog(t), "claude-*"); len(got) == 0 {
		t.Error("no catalog fallback for an invalid list")
	}
}

func TestRefresher_AnthropicPagination(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var afterIDs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		afterIDs = append(afterIDs, r.URL.Query().Get("after_id"))
		mu.Unlock()
		switch r.URL.Query().Get("after_id") {
		case "":
			_, _ = io.WriteString(w, `{"data":[{"id":"claude-a"},{"id":"claude-b"}],"has_more":true,"last_id":"claude-b"}`)
		case "claude-b":
			_, _ = io.WriteString(w, `{"data":[{"id":"claude-c"}],"has_more":false,"last_id":"claude-c"}`)
		default:
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	reg := testRegistry(t, config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: srv.URL, APIKey: "k"})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)
	if got, ok := idsOf(r, reg, "claude-*"); !ok || !reflect.DeepEqual(got, []string{"claude-a", "claude-b", "claude-c"}) {
		t.Errorf("ids = %v, %v", got, ok)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(afterIDs, []string{"", "claude-b"}) {
		t.Errorf("after_id sequence = %v", afterIDs)
	}
}

func TestRefresher_PaginationIsBounded(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		fmt.Fprintf(w, `{"data":[{"id":"claude-%d"}],"has_more":true,"last_id":"cursor-%d"}`, n, n)
	}))
	t.Cleanup(srv.Close)
	reg := testRegistry(t, config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: srv.URL, APIKey: "k"})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)
	if n := hits.Load(); n != maxPages {
		t.Errorf("%d requests, want %d", n, maxPages)
	}
	if got, ok := idsOf(r, reg, "claude-*"); ok {
		t.Errorf("ids = %v, a list cut off at the page cap must not be published", got)
	}
}

func TestRefresher_GeminiList(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var headers []http.Header
	var paths, tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Clone())
		paths = append(paths, r.URL.Path)
		tokens = append(tokens, r.URL.Query().Get("pageToken"))
		mu.Unlock()
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-3-pro","supportedGenerationMethods":["generateContent"]},{"name":"models/embedding-001","supportedGenerationMethods":["embedContent"]}],"nextPageToken":"t2"}`)
			return
		}
		_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-3-flash","supportedGenerationMethods":["generateContent","countTokens"]},{"name":"models/bad id","supportedGenerationMethods":["generateContent"]}]}`)
	}))
	t.Cleanup(srv.Close)
	reg := testRegistry(t, config.ModelConfig{Name: "gemini-*", Match: "prefix", Provider: "gemini", BaseURL: srv.URL, APIKey: "g-key"})
	log, logs := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)

	if got := expand(reg, nil, "gemini-*"); !reflect.DeepEqual(got, []string{"gemini-3-flash", "gemini-3-pro"}) {
		t.Errorf("expansion = %v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(paths, []string{"/v1beta/models", "/v1beta/models"}) || !reflect.DeepEqual(tokens, []string{"", "t2"}) {
		t.Errorf("paths = %v tokens = %v", paths, tokens)
	}
	if headers[0].Get("x-goog-api-key") != "g-key" || headers[0].Get("Authorization") != "" {
		t.Errorf("headers = %v", headers[0])
	}
	if strings.Contains(logs.String(), "g-key") {
		t.Error("log leaks the key")
	}
}

func TestRefresher_VertexStaysCatalogOnly(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
	}))
	t.Cleanup(srv.Close)
	reg := testRegistry(t, config.ModelConfig{Name: "gemini-*", Match: "prefix", Provider: "vertex", BaseURL: srv.URL, APIKey: "k", GCPProject: "p", GCPLocation: "us-central1"})
	log, _ := quietLogger()
	r := New(reg, 0, log)
	reg.SetUpstreamModels(r)
	r.Refresh(context.Background(), true)
	if hits.Load() != 0 {
		t.Error("vertex provider was contacted")
	}
	if _, ok := idsOf(r, reg, "gemini-*"); ok {
		t.Error("vertex has an upstream list")
	}
}

func TestFingerprint_KeyChangeInvalidatesAndSignatureHasNoKey(t *testing.T) {
	t.Parallel()
	m := proxy.Model{Name: "gpt-*", Provider: "openai", BaseURL: "http://x", APIKey: "sk-secret-key"}
	fp := fingerprintOf(m)
	if strings.Contains(fp.sig, "secret") || len(fp.sig) != 64 {
		t.Errorf("signature = %q", fp.sig)
	}
	if !fp.equal(fingerprintOf(m)) {
		t.Error("identical configuration differs")
	}
	m2 := m
	m2.APIKey = "sk-other"
	if fp.equal(fingerprintOf(m2)) {
		t.Error("a key change does not invalidate the fingerprint")
	}
	if signature(m2) != fp.sig {
		t.Error("signature depends on the key")
	}
}

// TestRefresher_IncompleteListKeepsLastGood covers pagination that cannot be
// completed.
func TestRefresher_IncompleteListKeepsLastGood(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, page1, page2 string }{
		{"repeated cursor", `{"data":[{"id":"claude-x"}],"has_more":true,"last_id":"c"}`, `{"data":[{"id":"claude-y"}],"has_more":true,"last_id":"c"}`},
		{"missing last_id", `{"data":[{"id":"claude-x"}],"has_more":true}`, ``},
		{"empty later page", `{"data":[{"id":"claude-x"}],"has_more":true,"last_id":"c"}`, `{"data":[],"has_more":false}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var broken atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !broken.Load() {
					_, _ = io.WriteString(w, `{"data":[{"id":"claude-good"}],"has_more":false}`)
					return
				}
				if r.URL.Query().Get("after_id") == "" {
					_, _ = io.WriteString(w, tc.page1)
					return
				}
				_, _ = io.WriteString(w, tc.page2)
			}))
			t.Cleanup(srv.Close)
			reg := testRegistry(t, config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: srv.URL, APIKey: "k"})
			log, logs := quietLogger()
			r := New(reg, 0, log)
			reg.SetUpstreamModels(r)
			r.Refresh(context.Background(), true)
			broken.Store(true)
			r.Refresh(context.Background(), true)
			if got, ok := idsOf(r, reg, "claude-*"); !ok || !reflect.DeepEqual(got, []string{"claude-good"}) {
				t.Errorf("list = %v, %v; want the last good list", got, ok)
			}
			if !strings.Contains(logs.String(), "code=incomplete") {
				t.Errorf("logs: %s", logs.String())
			}
		})
	}
}

func TestRefresher_GeminiFiltersByGenerationMethod(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"models":[
			{"name":"models/gemini-chat","supportedGenerationMethods":["generateContent"]},
			{"name":"models/gemini-embed","supportedGenerationMethods":["embedContent"]},
			{"name":"models/gemini-batch","supportedGenerationMethods":["batchEmbedContents"]},
			{"name":"models/gemini-none"}]}`)
	}))
	t.Cleanup(srv.Close)
	for typ, want := range map[string][]string{
		"chat":      {"gemini-chat"},
		"embedding": {"gemini-batch", "gemini-embed"},
	} {
		reg := testRegistry(t, config.ModelConfig{Name: "gemini-*", Match: "prefix", Type: typ, Provider: "gemini", BaseURL: srv.URL, APIKey: "k"})
		log, _ := quietLogger()
		r := New(reg, 0, log)
		reg.SetUpstreamModels(r)
		r.Refresh(context.Background(), true)
		if got, ok := idsOf(r, reg, "gemini-*"); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: ids = %v, %v; want %v", typ, got, ok, want)
		}
	}
}
