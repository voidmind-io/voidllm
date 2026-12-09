package proxy

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/auth"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pricing"
)

// expansionCatalog builds a catalog with a few anthropic, openai and vertex
// models; every other provider gets one filler entry.
func expansionCatalog(t *testing.T, anthropic map[string]pricing.Entry) *pricing.Catalog {
	t.Helper()
	out := func(v float64) *float64 { return &v }
	filler := map[string]pricing.Entry{"x": {Input: 1, Output: out(1)}}
	cat, err := pricing.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), nil, map[string]map[string]pricing.Entry{
		pricing.ProviderAnthropic: anthropic,
		pricing.ProviderOpenAI: {
			"gpt-5":                  {Input: 1, Output: out(2), ReleaseDate: "2026-01-01"},
			"text-embedding-3-small": {Input: 1, Type: "embedding", ReleaseDate: "2025-01-01"},
			"gpt-image-1":            {Input: 1, Output: out(2), Type: "image"},
		},
		pricing.ProviderGemini:   {"gemini-2": {Input: 1, Output: out(2), ReleaseDate: "2026-02-01"}},
		pricing.ProviderVertex:   {"gemini-3@default": {Input: 1, Output: out(2), ReleaseDate: "2026-03-01"}},
		pricing.ProviderBedrock:  filler,
		pricing.ProviderAzure:    filler,
		pricing.ProviderMistral:  filler,
		pricing.ProviderDeepSeek: filler,
		pricing.ProviderXAI:      filler,
		pricing.ProviderGroq:     filler,
	})
	if err != nil {
		t.Fatalf("pricing.New: %v", err)
	}
	return cat
}

func claudeEntries() map[string]pricing.Entry {
	out := func(v float64) *float64 { return &v }
	return map[string]pricing.Entry{
		"claude-opus-5":   {Input: 5, Output: out(25), ReleaseDate: "2026-06-01"},
		"claude-sonnet-5": {Input: 3, Output: out(15), ReleaseDate: "2026-09-01"},
		"claude-old":      {Input: 3, Output: out(15)},
		"claude-special":  {Input: 3, Output: out(15), ReleaseDate: "2026-10-01"},
		"other-model":     {Input: 1, Output: out(1)},
	}
}

func expansionRegistry(t *testing.T, models ...config.ModelConfig) *Registry {
	t.Helper()
	reg, err := NewRegistry(models)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return reg
}

func ids(xs []ExpandedModel) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = x.ID
	}
	return out
}

func TestExpandPattern(t *testing.T) {
	t.Parallel()
	cat := expansionCatalog(t, claudeEntries())
	reg := expansionRegistry(t,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "claude-special", Provider: "anthropic", BaseURL: "http://localhost:1", Aliases: []string{"sp"}},
		config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "text-embedding-*", Match: "prefix", Provider: "openai", Type: "embedding", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "local-*", Match: "prefix", Provider: "vllm", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "gemini-*", Match: "prefix", Provider: "vertex", GCPProject: "p", GCPLocation: "l"},
	)

	tests := []struct {
		entry string
		want  []string
	}{
		{"claude-*", []string{"claude-sonnet-5", "claude-opus-5", "claude-old"}},
		{"gpt-*", []string{"gpt-5"}},
		{"text-embedding-*", []string{"text-embedding-3-small"}},
		{"local-*", nil},
		{"gemini-*", []string{"gemini-3@default", "gemini-2"}},
		{"claude-special", nil},
		{"unknown", nil},
	}
	for _, tt := range tests {
		got := ids(reg.ExpandPattern(cat, tt.entry))
		if len(got) == 0 {
			got = nil
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("ExpandPattern(%q) = %v, want %v", tt.entry, got, tt.want)
		}
	}
	if got := reg.ExpandPattern(nil, "claude-*"); got != nil {
		t.Errorf("nil catalog expansion = %v", got)
	}
}

func TestExpandPattern_LongerPatternWins(t *testing.T) {
	t.Parallel()
	cat := expansionCatalog(t, claudeEntries())
	reg := expansionRegistry(t,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "claude-opus-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
	)
	if got := ids(reg.ExpandPattern(cat, "claude-*")); !reflect.DeepEqual(got, []string{"claude-special", "claude-sonnet-5", "claude-old"}) {
		t.Errorf("claude-* = %v", got)
	}
	if got := ids(reg.ExpandPattern(cat, "claude-opus-*")); !reflect.DeepEqual(got, []string{"claude-opus-5"}) {
		t.Errorf("claude-opus-* = %v", got)
	}
}

func TestExpandPattern_InvalidatedByRegistryAndCatalogChange(t *testing.T) {
	t.Parallel()
	cat := expansionCatalog(t, claudeEntries())
	reg := expansionRegistry(t,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
	)
	if len(reg.ExpandPattern(cat, "claude-*")) != 4 {
		t.Fatal("unexpected initial expansion")
	}

	// A new exact entry takes its id out of the expansion.
	reg.AddModel(Model{Name: "claude-old", Provider: "anthropic", BaseURL: "http://localhost:1", Type: "chat"})
	if got := ids(reg.ExpandPattern(cat, "claude-*")); !reflect.DeepEqual(got, []string{"claude-special", "claude-sonnet-5", "claude-opus-5"}) {
		t.Errorf("after AddModel = %v", got)
	}

	// A new catalog snapshot is expanded again.
	out := func(v float64) *float64 { return &v }
	next := expansionCatalog(t, map[string]pricing.Entry{"claude-new": {Input: 1, Output: out(1), ReleaseDate: "2026-12-01"}})
	if got := ids(reg.ExpandPattern(next, "claude-*")); !reflect.DeepEqual(got, []string{"claude-new"}) {
		t.Errorf("after catalog change = %v", got)
	}

	reg.RemoveModel("claude-*")
	if got := reg.ExpandPattern(next, "claude-*"); len(got) != 0 {
		t.Errorf("after RemoveModel = %v", got)
	}
}

type staticCatalog struct{ cat *pricing.Catalog }

func (s staticCatalog) Catalog() *pricing.Catalog { return s.cat }

func TestModelsHandler_ExpandsPatterns(t *testing.T) {
	t.Parallel()
	cat := expansionCatalog(t, claudeEntries())
	reg := expansionRegistry(t,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "claude-special", Provider: "anthropic", BaseURL: "http://localhost:1", Aliases: []string{"sp"}},
		config.ModelConfig{Name: "local-*", Match: "prefix", Provider: "vllm", BaseURL: "http://localhost:1"},
		config.ModelConfig{Name: "mine", Provider: "vllm", BaseURL: "http://localhost:1"},
	)
	h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PriceCatalog = staticCatalog{cat}

	accessKeyID := "key-1"
	h.AccessCache = NewModelAccessCache()
	app, key := testAppWithAuth(t, h, auth.KeyInfo{ID: accessKeyID, OrgID: "org-1", Role: auth.RoleMember})

	list := func() []string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := app.Test(req, testTimeout)
		if err != nil {
			t.Fatalf("app.Test: %v", err)
		}
		defer resp.Body.Close()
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

	want := []string{"claude-old", "claude-opus-5", "claude-sonnet-5", "claude-special", "mine"}
	if got := list(); !reflect.DeepEqual(got, want) {
		t.Errorf("unrestricted list = %v, want %v", got, want)
	}

	h.AccessCache.Load(nil, nil, map[string][]string{accessKeyID: {"claude-opus-5", "mine"}})
	if got := list(); !reflect.DeepEqual(got, []string{"claude-opus-5", "mine"}) {
		t.Errorf("restricted list = %v", got)
	}
}

func TestNameMatchesKind(t *testing.T) {
	t.Parallel()
	chat := []string{"gpt-5.4-nano", "gpt-5.3-codex", "gpt-5-search-api", "claude-haiku-5-5"}
	nonChat := []string{
		"gpt-4o-mini-tts", "gpt-4o-mini-tts-2025-12-15", "gpt-4o-mini-transcribe", "gpt-live-transcribe",
		"gpt-transcribe", "gpt-audio", "gpt-audio-mini", "gpt-image-1", "gpt-realtime-mini",
		"gpt-realtime-whisper", "gpt-realtime-translate", "dall-e-3", "whisper-1", "omni-moderation-latest",
		"text-embedding-3-small",
	}
	for _, id := range chat {
		if !nameMatchesKind(id, pricing.KindChat) {
			t.Errorf("chat id %q dropped from chat entry", id)
		}
		if nameMatchesKind(id, pricing.KindEmbedding) {
			t.Errorf("chat id %q kept in embedding entry", id)
		}
	}
	for _, id := range nonChat {
		if nameMatchesKind(id, pricing.KindChat) {
			t.Errorf("non-chat id %q kept in chat entry", id)
		}
	}
	if !nameMatchesKind("text-embedding-3-small", pricing.KindEmbedding) || !nameMatchesKind("nomic-embed-text", pricing.KindEmbedding) {
		t.Error("embedding ids dropped from embedding entry")
	}
}

func TestUpstreamCandidatesNameHeuristic(t *testing.T) {
	t.Parallel()
	out := func(v float64) *float64 { return &v }
	filler := map[string]pricing.Entry{"x": {Input: 1, Output: out(1)}}
	// Catalog entries without an explicit type, as the embedded catalog stores
	// gpt-audio, gpt-audio-mini and gpt-audio-1.5.
	cat, err := pricing.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), nil, map[string]map[string]pricing.Entry{
		pricing.ProviderOpenAI: {
			"gpt-audio":              {Input: 1, Output: out(2)},
			"gpt-audio-mini":         {Input: 1, Output: out(2)},
			"gpt-4o-mini-tts":        {Input: 1, Output: out(2)},
			"gpt-5.4-nano":           {Input: 1, Output: out(2)},
			"gpt-realtime-mini":      {Input: 1, Output: out(2), Type: "realtime"},
			"text-embedding-3-small": {Input: 1, Type: "embedding"},
		},
		pricing.ProviderAnthropic: filler, pricing.ProviderGemini: filler, pricing.ProviderVertex: filler,
		pricing.ProviderBedrock: filler, pricing.ProviderAzure: filler, pricing.ProviderMistral: filler,
		pricing.ProviderDeepSeek: filler, pricing.ProviderXAI: filler, pricing.ProviderGroq: filler,
	})
	if err != nil {
		t.Fatalf("pricing.New: %v", err)
	}
	ids := []string{
		"gpt-4o-mini-tts", "gpt-4o-mini-tts-2025-12-15", "gpt-4o-mini-transcribe", "gpt-live-transcribe",
		"gpt-transcribe", "gpt-audio", "gpt-audio-mini", "gpt-image-1", "gpt-realtime-mini",
		"gpt-realtime-whisper", "gpt-realtime-translate", "gpt-5.4-nano", "gpt-5.3-codex",
		"gpt-5-search-api", "text-embedding-3-small",
	}
	got := func(kind string) []string {
		var r []string
		for _, l := range upstreamCandidates(cat, pricing.ProviderOpenAI, "", kind, ids) {
			r = append(r, l.ModelID)
		}
		sort.Strings(r)
		return r
	}
	if want := []string{"gpt-5-search-api", "gpt-5.3-codex", "gpt-5.4-nano"}; !reflect.DeepEqual(got(pricing.KindChat), want) {
		t.Errorf("chat = %v, want %v", got(pricing.KindChat), want)
	}
	if want := []string{"text-embedding-3-small"}; !reflect.DeepEqual(got(pricing.KindEmbedding), want) {
		t.Errorf("embedding = %v, want %v", got(pricing.KindEmbedding), want)
	}
}
