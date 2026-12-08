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
		r.IDs("gpt-*")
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
	if _, ok := r.IDs("gpt-*"); ok {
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
		if _, ok := r.IDs("gpt-*"); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if _, ok := r.IDs("gpt-*"); !ok {
		t.Error("no list after start")
	}
}
