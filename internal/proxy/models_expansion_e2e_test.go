package proxy

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
)

// fakeUpstream is a controllable UpstreamModelSource.
type fakeUpstream struct {
	mu      sync.Mutex
	lists   map[string][]string
	version uint64
}

func newFakeUpstream(lists map[string][]string) *fakeUpstream {
	return &fakeUpstream{lists: lists}
}

func (f *fakeUpstream) IDs(m *Model) ([]string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids, ok := f.lists[m.Name]
	return ids, ok
}

func (f *fakeUpstream) Version() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.version
}

func (f *fakeUpstream) set(entry string, ids []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists[entry] = ids
	f.version++
}

func listModelIDs(t *testing.T, h *ProxyHandler, key auth.KeyInfo) []string {
	t.Helper()
	app, raw := testAppWithAuth(t, h, key)
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+raw)
	resp, err := app.Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body %s", resp.StatusCode, b)
	}
	var body modelsResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	out := make([]string, len(body.Data))
	for i, d := range body.Data {
		out[i] = d.ID
	}
	return out
}

func newE2EHandler(t *testing.T, up *fakeUpstream, models ...config.ModelConfig) (*ProxyHandler, *Registry) {
	t.Helper()
	reg := expansionRegistry(t, models...)
	reg.SetUpstreamModels(up)
	h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PriceCatalog = staticCatalog{expansionCatalog(t, claudeEntries())}
	h.AccessCache = NewModelAccessCache()
	h.AccessCache.SetPatternResolver(reg.IsPatternEntry)
	return h, reg
}

func TestModelsHandler_UpstreamListExpansion(t *testing.T) {
	t.Parallel()
	up := newFakeUpstream(map[string][]string{
		// Includes an id the catalog does not know and one it knows as another type.
		"claude-*":  {"claude-zeta", "claude-alpha", "claude-opus-5", "claude-special", "claude-sp-alias", "other"},
		"gpt-*":     {"gpt-5", "gpt-image-1", "gpt-new"},
		"claude-s*": {"claude-special", "claude-sonnet-5"},
	})
	h, _ := newE2EHandler(t, up,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "claude-s*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "claude-special", Provider: "anthropic", BaseURL: "http://localhost:1", Aliases: []string{"claude-sp-alias"}},
		config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "local-*", Match: "prefix", Provider: "vllm", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "mine", Provider: "vllm", BaseURL: "http://localhost:1"},
	)
	member := auth.KeyInfo{ID: "key-1", OrgID: "org-1", Role: auth.RoleMember}

	want := []string{
		// claude-*: upstream ids minus the exact entry, its alias and what claude-s* serves.
		// claude-s*: the longer pattern wins for claude-sonnet-5; claude-special is the exact entry.
		// The list as a whole is sorted by id.
		"claude-alpha", "claude-opus-5", "claude-sonnet-5", "claude-special", "claude-zeta",
		// gpt-*: gpt-image-1 is known to the catalog as an image model and left out.
		"gpt-5", "gpt-new",
		"mine",
	}
	got := listModelIDs(t, h, member)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("list = %v\nwant   %v", got, want)
	}
	for _, id := range got {
		if id == "claude-*" || id == "gpt-*" || id == "local-*" || id == "claude-s*" {
			t.Errorf("literal pattern %q is listed", id)
		}
	}
	seen := map[string]bool{}
	for _, id := range got {
		if seen[id] {
			t.Errorf("duplicate id %q", id)
		}
		seen[id] = true
	}
}

func TestModelsHandler_UpstreamListAccessFiltering(t *testing.T) {
	t.Parallel()
	lists := map[string][]string{"claude-*": {"claude-opus-5", "claude-sonnet-5", "claude-old"}}

	tests := []struct {
		name  string
		allow []string
		want  []string
	}{
		{"no allowlist lists everything", nil, []string{"claude-old", "claude-opus-5", "claude-sonnet-5", "mine"}},
		{"pattern grant lists the whole expansion", []string{"claude-*"}, []string{"claude-old", "claude-opus-5", "claude-sonnet-5"}},
		{"concrete grant lists only that id", []string{"claude-opus-5"}, []string{"claude-opus-5"}},
		{"concrete grants plus exact entry", []string{"claude-old", "claude-sonnet-5", "mine"}, []string{"claude-old", "claude-sonnet-5", "mine"}},
		{"grant for another entry denies the pattern", []string{"mine"}, []string{"mine"}},
		{"concrete grant outside the upstream list is still served", []string{"claude-future"}, []string{"claude-future"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			up := newFakeUpstream(map[string][]string{"claude-*": lists["claude-*"]})
			h, _ := newE2EHandler(t, up,
				config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
				config.ModelConfig{Name: "mine", Provider: "vllm", BaseURL: "http://localhost:1"},
			)
			key := auth.KeyInfo{ID: "key-1", OrgID: "org-1", Role: auth.RoleMember}
			if tc.allow != nil {
				h.AccessCache.Load(nil, nil, map[string][]string{key.ID: tc.allow})
			}
			if got := listModelIDs(t, h, key); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("list = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestModelsHandler_UpstreamListOrgAndTeamAllowlistsIntersect(t *testing.T) {
	t.Parallel()
	up := newFakeUpstream(map[string][]string{"claude-*": {"claude-opus-5", "claude-sonnet-5", "claude-old"}})
	h, _ := newE2EHandler(t, up,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
	)
	h.AccessCache.Load(
		map[string][]string{"org-1": {"claude-*"}},
		map[string][]string{"team-1": {"claude-opus-5", "claude-old"}},
		map[string][]string{"key-1": {"claude-opus-5", "claude-sonnet-5"}},
	)
	key := auth.KeyInfo{ID: "key-1", OrgID: "org-1", TeamID: "team-1", Role: auth.RoleMember}
	if got := listModelIDs(t, h, key); !reflect.DeepEqual(got, []string{"claude-opus-5"}) {
		t.Errorf("list = %v, want only the id every level grants", got)
	}
}

func TestModelsHandler_SelfHostedPatternListsNothingUntilFirstFetch(t *testing.T) {
	t.Parallel()
	up := newFakeUpstream(map[string][]string{})
	h, _ := newE2EHandler(t, up,
		config.ModelConfig{Name: "local-*", Match: "prefix", Provider: "vllm", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "mine", Provider: "vllm", BaseURL: "http://localhost:1"},
	)
	key := auth.KeyInfo{ID: "key-1", OrgID: "org-1", Role: auth.RoleMember}
	if got := listModelIDs(t, h, key); !reflect.DeepEqual(got, []string{"mine"}) {
		t.Errorf("before first fetch = %v, want only the exact entry", got)
	}
	up.set("local-*", []string{"local-b", "local-a", "unrelated"})
	if got := listModelIDs(t, h, key); !reflect.DeepEqual(got, []string{"local-a", "local-b", "mine"}) {
		t.Errorf("after fetch = %v", got)
	}
	// An upstream version bump replaces the cached expansion.
	up.set("local-*", []string{"local-c"})
	if got := listModelIDs(t, h, key); !reflect.DeepEqual(got, []string{"local-c", "mine"}) {
		t.Errorf("after refresh = %v", got)
	}
}

func TestModelsHandler_CatalogFallbackBeforeFirstUpstreamList(t *testing.T) {
	t.Parallel()
	up := newFakeUpstream(map[string][]string{})
	h, _ := newE2EHandler(t, up,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
	)
	key := auth.KeyInfo{ID: "key-1", OrgID: "org-1", Role: auth.RoleMember}
	want := []string{"claude-old", "claude-opus-5", "claude-sonnet-5", "claude-special"}
	if got := listModelIDs(t, h, key); !reflect.DeepEqual(got, want) {
		t.Errorf("fallback list = %v, want %v", got, want)
	}
	up.set("claude-*", []string{"claude-fresh"})
	if got := listModelIDs(t, h, key); !reflect.DeepEqual(got, []string{"claude-fresh"}) {
		t.Errorf("list after upstream = %v", got)
	}
}

func TestModelsHandler_ScopedAliasShadowedIdsAreNotListed(t *testing.T) {
	t.Parallel()
	up := newFakeUpstream(map[string][]string{"claude-*": {"claude-opus-5", "claude-sonnet-5", "claude-old"}})
	h, reg := newE2EHandler(t, up,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "mine", Provider: "vllm", BaseURL: "http://localhost:1"},
	)
	// The key may use the claude-* pattern only, not "mine"; a team alias
	// sends "claude-opus-5" to "mine".
	h.AccessCache.Load(nil, nil, map[string][]string{"key-1": {"claude-*"}})
	h.AliasCache = NewAliasCache()
	h.AliasCache.Load(nil, map[string]map[string]string{"team-1": {"claude-opus-5": "mine"}})

	key := auth.KeyInfo{ID: "key-1", OrgID: "org-1", TeamID: "team-1", Role: auth.RoleMember}
	if got := listModelIDs(t, h, key); !reflect.DeepEqual(got, []string{"claude-old", "claude-sonnet-5"}) {
		t.Errorf("/v1/models = %v, want the shadowed id left out", got)
	}
	// Another team does not have the alias.
	other := auth.KeyInfo{ID: "key-1", OrgID: "org-1", TeamID: "team-2", Role: auth.RoleMember}
	if got := listModelIDs(t, h, other); !reflect.DeepEqual(got, []string{"claude-old", "claude-opus-5", "claude-sonnet-5"}) {
		t.Errorf("other team = %v", got)
	}

	got := ListAvailableModels(reg, h.AccessCache, h.AliasCache, expansionCatalog(t, claudeEntries()), "org-1", "team-1", "key-1")
	for _, m := range got {
		for _, ex := range m.Examples {
			if ex == "claude-opus-5" {
				t.Errorf("examples of %q list the shadowed id: %v", m.Name, m.Examples)
			}
		}
	}
}

func TestExpandAll_ConcurrentReadersAndChanges(t *testing.T) {
	t.Parallel()
	up := newFakeUpstream(map[string][]string{"claude-*": {"claude-a", "claude-b"}})
	reg := expansionRegistry(t, config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"})
	reg.SetUpstreamModels(up)
	cat := expansionCatalog(t, claudeEntries())

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if got := reg.ExpandAll(cat)["claude-*"]; len(got) == 0 {
					t.Error("empty expansion")
					return
				}
			}
		}()
	}
	for j := 0; j < 50; j++ {
		up.set("claude-*", []string{"claude-a", "claude-b", "claude-c"})
		reg.AddModel(Model{Name: "extra", Provider: "vllm", BaseURL: "http://localhost:1"})
		reg.RemoveModel("extra")
	}
	wg.Wait()
	if got := ids(reg.ExpandAll(cat)["claude-*"]); !reflect.DeepEqual(got, []string{"claude-a", "claude-b", "claude-c"}) {
		t.Errorf("final expansion = %v", got)
	}
}
