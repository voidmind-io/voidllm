package proxy

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func patternRegistry(t *testing.T, models ...config.ModelConfig) *Registry {
	t.Helper()
	r, err := NewRegistry(models)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return r
}

func TestRegistry_ResolvePrecedence(t *testing.T) {
	t.Parallel()

	r := patternRegistry(t,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://a"},
		config.ModelConfig{Name: "claude-opus-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://b"},
		config.ModelConfig{Name: "claude-exact", Provider: "anthropic", BaseURL: "http://c", Aliases: []string{"claude-short"}},
	)

	tests := []struct {
		id           string
		wantName     string
		wantUpstream string
		wantBase     string
	}{
		{"claude-exact", "claude-exact", "claude-exact", "http://c"},
		{"claude-short", "claude-exact", "claude-exact", "http://c"},
		{"claude-opus-7", "claude-opus-*", "claude-opus-7", "http://b"},
		{"claude-haiku-2", "claude-*", "claude-haiku-2", "http://a"},
	}
	for _, tt := range tests {
		m, err := r.Resolve(tt.id)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", tt.id, err)
		}
		if m.Name != tt.wantName || m.UpstreamID() != tt.wantUpstream || m.BaseURL != tt.wantBase {
			t.Errorf("Resolve(%q) = name %q upstream %q base %q; want %q %q %q",
				tt.id, m.Name, m.UpstreamID(), m.BaseURL, tt.wantName, tt.wantUpstream, tt.wantBase)
		}
		wantConcrete := tt.wantUpstream
		if m.ConcreteID() != wantConcrete {
			t.Errorf("Resolve(%q) concrete = %q, want %q", tt.id, m.ConcreteID(), wantConcrete)
		}
	}
}

func TestRegistry_ResolveRejectsInvalidAndPatternNames(t *testing.T) {
	t.Parallel()

	r := patternRegistry(t, config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://a"})
	for _, id := range []string{"claude-*", "claude- x", "claude-é", "gpt-4", "", "claude-" + strings.Repeat("x", 130)} {
		if _, err := r.Resolve(id); !errors.Is(err, ErrModelNotFound) {
			t.Errorf("Resolve(%q) error = %v, want ErrModelNotFound", id, err)
		}
	}
}

func TestRegistry_PatternOnUnsupportedProviderNeverResolves(t *testing.T) {
	t.Parallel()

	r := patternRegistry(t,
		config.ModelConfig{Name: "bed-*", Match: "prefix", Provider: "bedrock", Region: "us-east-1", BedrockModelID: "x"},
		config.ModelConfig{Name: "az-*", Match: "prefix", Provider: "azure", BaseURL: "http://a", AzureDeployment: "d"},
		config.ModelConfig{Name: "mixed-*", Match: "prefix", Provider: "openai", Strategy: "round-robin", Deployments: []config.DeploymentConfig{
			{Name: "a", Provider: "openai", BaseURL: "http://a"},
			{Name: "b", Provider: "azure", BaseURL: "http://b", AzureDeployment: "d"},
		}},
	)
	for _, id := range []string{"bed-1", "az-1", "mixed-1"} {
		if _, err := r.Resolve(id); !errors.Is(err, ErrModelNotFound) {
			t.Errorf("Resolve(%q) error = %v, want ErrModelNotFound", id, err)
		}
	}
}

func TestRegistry_PatternAddRemoveAndFallbackTarget(t *testing.T) {
	t.Parallel()

	r := patternRegistry(t, config.ModelConfig{Name: "exact", Provider: "openai", BaseURL: "http://a", Fallback: "gpt-*"})
	if _, err := r.Resolve("gpt-4"); err == nil {
		t.Fatal("pattern resolved before it was added")
	}
	r.AddModel(Model{Name: "gpt-*", MatchPrefix: true, Provider: "openai", BaseURL: "http://b"})
	if _, err := r.Resolve("gpt-4"); err != nil {
		t.Fatalf("Resolve after add: %v", err)
	}
	if _, ok := r.FallbackFor("exact", map[string]bool{}); ok {
		t.Error("a pattern entry must not be served as a fallback target")
	}
	infos := r.ListInfo()
	var found bool
	for _, i := range infos {
		if i.Name == "gpt-*" {
			found = i.Pattern
		}
	}
	if !found {
		t.Error("ListInfo does not flag the pattern entry")
	}
	r.RemoveModel("gpt-*")
	if _, err := r.Resolve("gpt-4"); err == nil {
		t.Error("pattern still resolves after removal")
	}
}

func TestRegistry_ResolveConfiguredIgnoresPatterns(t *testing.T) {
	t.Parallel()

	r := patternRegistry(t,
		config.ModelConfig{Name: "claude-*", Match: "prefix", Provider: "anthropic", BaseURL: "http://a"},
		config.ModelConfig{Name: "plain", Provider: "openai", BaseURL: "http://a", Aliases: []string{"p"}},
	)
	if _, ok := r.ResolveConfigured("claude-9"); ok {
		t.Error("ResolveConfigured matched through a pattern")
	}
	if m, ok := r.ResolveConfigured("p"); !ok || m.Name != "plain" {
		t.Errorf("ResolveConfigured(alias) = %q, %v", m.Name, ok)
	}
	if m, ok := r.Entry("claude-*"); !ok || !m.IsPattern() {
		t.Errorf("Entry(pattern) = %q, %v", m.Name, ok)
	}
}

func TestRegistry_WarnWildcardNames(t *testing.T) {
	t.Parallel()

	r := patternRegistry(t, config.ModelConfig{Name: "plain", Provider: "openai", BaseURL: "http://a"})
	r.AddModel(Model{Name: "legacy-*", Provider: "openai", BaseURL: "http://b"})
	r.AddModel(Model{Name: "mid*dle", Provider: "openai", BaseURL: "http://b"})

	var buf strings.Builder
	r.WarnWildcardNames(slog.New(slog.NewTextHandler(&buf, nil)))
	out := buf.String()
	for _, want := range []string{"legacy-*", "mid*dle"} {
		if !strings.Contains(out, want) {
			t.Errorf("warning output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "plain") {
		t.Errorf("warning output names an exact entry:\n%s", out)
	}
}
