package proxy

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// modelConfigs is a helper that returns a minimal valid slice of ModelConfig
// values to avoid repetition across tests.
func modelConfigs(mcs ...config.ModelConfig) []config.ModelConfig {
	return mcs
}

func mc(name, provider, baseURL, apiKey string, aliases ...string) config.ModelConfig {
	return config.ModelConfig{
		Name:     name,
		Provider: provider,
		BaseURL:  baseURL,
		APIKey:   apiKey,
		Aliases:  aliases,
	}
}

// TestNewRegistry_Valid verifies that a well-formed set of model configs
// produces a registry without error.
func TestNewRegistry_Valid(t *testing.T) {
	cfgs := modelConfigs(
		mc("gpt-4o", "openai", "https://api.openai.com", "sk-test", "gpt4o", "gpt-4o-latest"),
		mc("claude-3-5-sonnet", "anthropic", "https://api.anthropic.com", "ant-test"),
	)

	r, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r == nil {
		t.Fatal("registry is nil")
	}
}

// TestNewRegistry_DuplicateName verifies that registering two models with the
// same name returns an error that mentions "duplicate model name".
func TestNewRegistry_DuplicateName(t *testing.T) {
	cfgs := modelConfigs(
		mc("gpt-4o", "openai", "https://api.openai.com", "sk-1"),
		mc("gpt-4o", "openai", "https://api.openai.com", "sk-2"),
	)

	_, err := NewRegistry(cfgs)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if want := "duplicate model name"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain %q", err.Error(), want)
	}
}

// TestNewRegistry_DuplicateAlias verifies that the same alias appearing twice
// across different models returns an error that mentions "duplicate alias".
func TestNewRegistry_DuplicateAlias(t *testing.T) {
	cfgs := modelConfigs(
		mc("gpt-4o", "openai", "https://api.openai.com", "sk-1", "latest"),
		mc("gpt-4o-mini", "openai", "https://api.openai.com", "sk-2", "latest"),
	)

	_, err := NewRegistry(cfgs)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if want := "duplicate alias"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain %q", err.Error(), want)
	}
}

// TestNewRegistry_AliasCollidesWithName verifies that an alias matching an
// existing model's canonical name returns an error mentioning "collides with model name".
func TestNewRegistry_AliasCollidesWithName(t *testing.T) {
	cfgs := modelConfigs(
		mc("gpt-4o", "openai", "https://api.openai.com", "sk-1"),
		mc("gpt-4o-mini", "openai", "https://api.openai.com", "sk-2", "gpt-4o"),
	)

	_, err := NewRegistry(cfgs)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if want := "collides with model name"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain %q", err.Error(), want)
	}
}

// TestNewRegistry_AliasCollidesWithLaterName verifies that an alias colliding
// with a model name defined LATER in the slice is also detected. This exercises
// the two-pass registration logic.
func TestNewRegistry_AliasCollidesWithLaterName(t *testing.T) {
	// Model A has alias "clash"; model B is named "clash". In a single-pass
	// implementation the collision would be missed because "clash" is not yet in
	// r.models when model A's aliases are processed.
	cfgs := modelConfigs(
		mc("model-a", "openai", "https://api.openai.com", "sk-1", "clash"),
		mc("clash", "openai", "https://api.openai.com", "sk-2"),
	)

	_, err := NewRegistry(cfgs)
	if err == nil {
		t.Fatal("expected error for alias colliding with later model name, got nil")
	}
	if want := "collides with model name"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not contain %q", err.Error(), want)
	}
}

// TestResolve_ByCanonicalName verifies that Resolve returns the correct model
// when queried by its canonical name.
func TestResolve_ByCanonicalName(t *testing.T) {
	cfgs := modelConfigs(
		mc("gpt-4o", "openai", "https://api.openai.com/v1", "sk-test"),
	)
	r, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	m, err := r.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	if m.Name != "gpt-4o" {
		t.Errorf("Name = %q, want %q", m.Name, "gpt-4o")
	}
	if m.Provider != "openai" {
		t.Errorf("Provider = %q, want %q", m.Provider, "openai")
	}
	if m.BaseURL != "https://api.openai.com/v1" {
		t.Errorf("BaseURL = %q, want %q", m.BaseURL, "https://api.openai.com/v1")
	}
}

// TestResolve_ByAlias verifies that Resolve returns equivalent model values
// whether queried by canonical name or by an alias.
func TestResolve_ByAlias(t *testing.T) {
	cfgs := modelConfigs(
		mc("gpt-4o", "openai", "https://api.openai.com/v1", "sk-test", "gpt4o", "gpt-4o-latest"),
	)
	r, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	canonical, err := r.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("Resolve canonical: %v", err)
	}

	for _, alias := range []string{"gpt4o", "gpt-4o-latest"} {
		byAlias, err := r.Resolve(alias)
		if err != nil {
			t.Fatalf("Resolve %q: %v", alias, err)
		}
		if byAlias.Name != canonical.Name {
			t.Errorf("alias %q resolved to Name %q, want %q", alias, byAlias.Name, canonical.Name)
		}
		if byAlias.Provider != canonical.Provider {
			t.Errorf("alias %q resolved to Provider %q, want %q", alias, byAlias.Provider, canonical.Provider)
		}
		if byAlias.BaseURL != canonical.BaseURL {
			t.Errorf("alias %q resolved to BaseURL %q, want %q", alias, byAlias.BaseURL, canonical.BaseURL)
		}
	}
}

// TestResolve_ReturnsCopy verifies that mutating the Aliases slice on a
// resolved Model does not affect subsequent Resolve calls.
func TestResolve_ReturnsCopy(t *testing.T) {
	cfgs := modelConfigs(
		mc("gpt-4o", "openai", "https://api.openai.com/v1", "sk-test", "gpt4o"),
	)
	r, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	first, err := r.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("Resolve first: %v", err)
	}
	first.Aliases[0] = "mutated"

	second, err := r.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("Resolve second: %v", err)
	}
	if len(second.Aliases) > 0 && second.Aliases[0] == "mutated" {
		t.Error("Resolve() returned a shared Aliases slice; mutation affected the registry")
	}
}

// TestResolve_Unknown verifies that resolving an unregistered name wraps
// ErrModelNotFound.
func TestResolve_Unknown(t *testing.T) {
	r, err := NewRegistry(nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	_, err = r.Resolve("does-not-exist")
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !errors.Is(err, ErrModelNotFound) {
		t.Errorf("errors.Is(err, ErrModelNotFound) = false; err = %v", err)
	}
}

// TestList_SortedByName verifies that List returns all models ordered
// lexicographically by name.
func TestList_SortedByName(t *testing.T) {
	cfgs := modelConfigs(
		mc("zmodel", "openai", "https://api.openai.com/v1", "sk-z"),
		mc("amodel", "openai", "https://api.openai.com/v1", "sk-a"),
		mc("mmodel", "openai", "https://api.openai.com/v1", "sk-m"),
	)
	r, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	list := r.List()
	if len(list) != 3 {
		t.Fatalf("List() len = %d, want 3", len(list))
	}

	wantOrder := []string{"amodel", "mmodel", "zmodel"}
	for i, m := range list {
		if m.Name != wantOrder[i] {
			t.Errorf("List()[%d].Name = %q, want %q", i, m.Name, wantOrder[i])
		}
	}
}

// TestList_ReturnsCopy verifies that mutating the slice returned by List does
// not affect subsequent calls to List.
func TestList_ReturnsCopy(t *testing.T) {
	cfgs := modelConfigs(
		mc("gpt-4o", "openai", "https://api.openai.com/v1", "sk-test"),
	)
	r, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	first := r.List()
	first[0].Name = "mutated" // mutate the copy

	second := r.List()
	if second[0].Name == "mutated" {
		t.Error("List() returned elements that share state with the registry; mutation affected subsequent calls")
	}
}

// TestList_AliasesCopied verifies that mutating the Aliases slice of a model
// returned by List does not affect subsequent calls.
func TestList_AliasesCopied(t *testing.T) {
	cfgs := modelConfigs(
		mc("gpt-4o", "openai", "https://api.openai.com/v1", "sk-test", "gpt4o"),
	)
	r, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	first := r.List()
	first[0].Aliases[0] = "mutated"

	second := r.List()
	if len(second[0].Aliases) > 0 && second[0].Aliases[0] == "mutated" {
		t.Error("List() returned a shared Aliases slice; mutation affected the registry")
	}
}

// TestEmptyRegistry verifies that a registry built from nil or an empty slice
// returns ErrModelNotFound on Resolve and an empty (non-nil) slice from List.
func TestEmptyRegistry(t *testing.T) {
	r, err := NewRegistry(nil)
	if err != nil {
		t.Fatalf("NewRegistry(nil): %v", err)
	}

	_, err = r.Resolve("anything")
	if !errors.Is(err, ErrModelNotFound) {
		t.Errorf("Resolve on empty registry: errors.Is(err, ErrModelNotFound) = false; err = %v", err)
	}

	list := r.List()
	if list == nil {
		t.Error("List() returned nil, want empty non-nil slice")
	}
	if len(list) != 0 {
		t.Errorf("List() len = %d, want 0", len(list))
	}
}

// TestAzureFields verifies that AzureDeployment and AzureAPIVersion are
// preserved faithfully when building a registry entry.
func TestAzureFields(t *testing.T) {
	cfgs := []config.ModelConfig{
		{
			Name:            "gpt-4o-azure",
			Provider:        "azure",
			BaseURL:         "https://my-resource.openai.azure.com",
			APIKey:          "azure-key",
			AzureDeployment: "gpt4o-deployment",
			AzureAPIVersion: "2024-02-01",
		},
	}
	r, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	m, err := r.Resolve("gpt-4o-azure")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	if m.AzureDeployment != "gpt4o-deployment" {
		t.Errorf("AzureDeployment = %q, want %q", m.AzureDeployment, "gpt4o-deployment")
	}
	if m.AzureAPIVersion != "2024-02-01" {
		t.Errorf("AzureAPIVersion = %q, want %q", m.AzureAPIVersion, "2024-02-01")
	}
}

// TestPricingField verifies that Pricing is copied from ModelConfig into the
// resolved Model.
func TestPricingField(t *testing.T) {
	cfgs := []config.ModelConfig{
		{
			Name:     "gpt-4o",
			Provider: "openai",
			BaseURL:  "https://api.openai.com/v1",
			APIKey:   "sk-test",
			Pricing: config.PricingConfig{
				InputPer1M:  5.00,
				OutputPer1M: 15.00,
			},
		},
	}
	r, err := NewRegistry(cfgs)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}

	m, err := r.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	if m.Pricing.InputPer1M != 5.00 {
		t.Errorf("Pricing.InputPer1M = %v, want 5.00", m.Pricing.InputPer1M)
	}
	if m.Pricing.OutputPer1M != 15.00 {
		t.Errorf("Pricing.OutputPer1M = %v, want 15.00", m.Pricing.OutputPer1M)
	}
}

// TestModelLogValue verifies that the slog.LogValuer implementation on Model
// redacts the API key and that the api_key attribute is present.
func TestModelLogValue(t *testing.T) {
	m := Model{
		Name:     "gpt-4o",
		Provider: "openai",
		BaseURL:  "https://api.openai.com/v1",
		APIKey:   "super-secret-key",
	}

	val := m.LogValue()
	found := false
	for _, attr := range val.Group() {
		if attr.Key == "api_key" {
			found = true
			if attr.Value.String() != "[REDACTED]" {
				t.Errorf("api_key in LogValue = %q, want \"[REDACTED]\"", attr.Value.String())
			}
		}
	}
	if !found {
		t.Error("LogValue() missing api_key attribute")
	}
}

// TestRegistry_FallbackGate checks that a closed gate hides a fallback from
// every way of writing an entry, and that opening it brings the configured
// fallback back without rewriting anything.
func TestRegistry_FallbackGate(t *testing.T) {
	t.Parallel()

	reg, err := NewRegistry([]config.ModelConfig{
		{Name: "a", Provider: "openai", BaseURL: "http://127.0.0.1:1", Fallback: "b"},
		{Name: "b", Provider: "openai", BaseURL: "http://127.0.0.1:1"},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	var allowed atomic.Bool
	reg.SetFallbackGate(allowed.Load)

	check := func(step, name string) {
		t.Helper()
		for _, open := range []bool{false, true} {
			allowed.Store(open)
			if _, ok := reg.FallbackFor(name, map[string]bool{}); ok != open {
				t.Errorf("%s: gate open = %v, fallback found = %v", step, open, ok)
			}
		}
		if m, _ := reg.Entry(name); m.FallbackModelName != "b" {
			t.Errorf("%s: configured fallback = %q, want b", step, m.FallbackModelName)
		}
	}

	check("config load", "a")
	m, _ := reg.Entry("a")
	reg.AddModel(m)
	check("add", "a")
	m.Name = "c"
	reg.ReplaceModel("a", m)
	check("replace", "c")
}

// ---- Bedrock base URL resolution -------------------------------------------

func TestNewRegistry_BedrockBaseURLResolution(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		cfg          config.ModelConfig
		wantBaseURL  string
		wantDestPriv bool
	}{
		{
			name:        "empty base_url derives regional endpoint",
			cfg:         config.ModelConfig{Name: "m", Provider: "bedrock", Region: "eu-central-1", BedrockModelID: "x-v1:0"},
			wantBaseURL: "https://bedrock-runtime.eu-central-1.amazonaws.com",
		},
		{
			name:        "gov region derives",
			cfg:         config.ModelConfig{Name: "m", Provider: "bedrock", Region: "us-gov-west-1", BedrockModelID: "x-v1:0"},
			wantBaseURL: "https://bedrock-runtime.us-gov-west-1.amazonaws.com",
		},
		{
			name:        "override kept verbatim",
			cfg:         config.ModelConfig{Name: "m", Provider: "bedrock", BaseURL: "https://bedrock-runtime-fips.us-east-1.amazonaws.com/", Region: "us-east-1", BedrockModelID: "x-v1:0"},
			wantBaseURL: "https://bedrock-runtime-fips.us-east-1.amazonaws.com/",
		},
		{
			name:         "loopback override is private",
			cfg:          config.ModelConfig{Name: "m", Provider: "bedrock", BaseURL: "http://127.0.0.1:9", Region: "us-east-1", BedrockModelID: "x-v1:0"},
			wantBaseURL:  "http://127.0.0.1:9",
			wantDestPriv: true,
		},
		{
			name:        "other provider with empty base_url is not derived",
			cfg:         config.ModelConfig{Name: "m", Provider: "openai", Region: "eu-central-1"},
			wantBaseURL: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg, err := NewRegistry([]config.ModelConfig{tc.cfg})
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			m, err := reg.Resolve("m")
			if err != nil {
				t.Fatal(err)
			}
			if m.BaseURL != tc.wantBaseURL {
				t.Errorf("BaseURL = %q, want %q", m.BaseURL, tc.wantBaseURL)
			}
			if m.destPrivate != tc.wantDestPriv {
				t.Errorf("destPrivate = %v, want %v", m.destPrivate, tc.wantDestPriv)
			}
			if m.Region != tc.cfg.Region || m.BedrockModelID != tc.cfg.BedrockModelID {
				t.Errorf("bedrock fields not carried: %+v", m)
			}
		})
	}
}

func TestNewRegistry_BedrockDeploymentsResolved(t *testing.T) {
	t.Parallel()

	reg, err := NewRegistry([]config.ModelConfig{{
		Name: "m", Provider: "bedrock", Strategy: "priority",
		Deployments: []config.DeploymentConfig{
			{Name: "derived", Provider: "bedrock", Region: "eu-central-1", BedrockModelID: "eu.a-v1:0", Priority: 1},
			{Name: "override", Provider: "bedrock", BaseURL: "http://localhost:1", Region: "us-east-1", BedrockModelID: "us.b-v1:0", Priority: 2},
			{Name: "plain", Provider: "openai", BaseURL: "https://api.openai.com/v1", Priority: 3},
		},
	}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	m, err := reg.Resolve("m")
	if err != nil {
		t.Fatal(err)
	}
	d := m.Deployments
	if d[0].BaseURL != "https://bedrock-runtime.eu-central-1.amazonaws.com" || d[0].destPrivate {
		t.Errorf("derived deployment = %+v", d[0])
	}
	if d[0].Region != "eu-central-1" || d[0].BedrockModelID != "eu.a-v1:0" {
		t.Errorf("derived deployment fields = %+v", d[0])
	}
	if d[1].BaseURL != "http://localhost:1" || !d[1].destPrivate || d[1].BedrockModelID != "us.b-v1:0" {
		t.Errorf("override deployment = %+v", d[1])
	}
	if d[2].BaseURL != "https://api.openai.com/v1" || d[2].destPrivate {
		t.Errorf("plain deployment = %+v", d[2])
	}
}

func TestRegistry_AddModel_BedrockBaseURLResolution(t *testing.T) {
	t.Parallel()

	reg, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	reg.AddModel(Model{
		Name: "single", Provider: "bedrock", Type: "chat", Region: "ap-southeast-2", BedrockModelID: "apac.m-v1:0",
	})
	reg.AddModel(Model{
		Name: "multi", Provider: "bedrock", Type: "chat", Strategy: "priority",
		Deployments: []Deployment{
			{Name: "d1", Provider: "bedrock", Region: "eu-west-1", BedrockModelID: "eu.m-v1:0"},
			{Name: "d2", Provider: "bedrock", BaseURL: "https://gw.internal.example", Region: "eu-west-1", BedrockModelID: "eu.m-v1:0"},
		},
	})
	reg.AddModel(Model{Name: "invalid-region", Provider: "bedrock", Type: "chat", Region: "eu-central-1.evil.com", BedrockModelID: "m"})

	single, err := reg.Resolve("single")
	if err != nil {
		t.Fatal(err)
	}
	if single.BaseURL != "https://bedrock-runtime.ap-southeast-2.amazonaws.com" || single.destPrivate {
		t.Errorf("single = %+v", single)
	}
	multi, err := reg.Resolve("multi")
	if err != nil {
		t.Fatal(err)
	}
	if multi.Deployments[0].BaseURL != "https://bedrock-runtime.eu-west-1.amazonaws.com" || multi.Deployments[0].destPrivate {
		t.Errorf("d1 = %+v", multi.Deployments[0])
	}
	if multi.Deployments[1].BaseURL != "https://gw.internal.example" {
		t.Errorf("d2 = %+v", multi.Deployments[1])
	}
	bad, err := reg.Resolve("invalid-region")
	if err != nil {
		t.Fatal(err)
	}
	if bad.BaseURL != "" {
		t.Errorf("invalid region must not produce a derived URL, got %q", bad.BaseURL)
	}
}

func TestRegistry_ResolvedCopyDropParamsIsIsolated(t *testing.T) {
	t.Parallel()

	reg, err := NewRegistry([]config.ModelConfig{{
		Name: "m", Provider: "openai", BaseURL: "https://api.openai.com/v1",
		DropParams: []string{"temperature", "top_p"},
	}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	m, err := reg.Resolve("m")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	m.DropParams[0] = "seed"

	again, err := reg.Resolve("m")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if again.DropParams[0] != "temperature" {
		t.Errorf("registry DropParams mutated through copy: %v", again.DropParams)
	}
}

func TestRegistry_ReplaceModelMovesNameAndAliases(t *testing.T) {
	t.Parallel()

	reg, err := NewRegistry([]config.ModelConfig{{
		Name: "old", Provider: "openai", BaseURL: "https://api.openai.com/v1", Aliases: []string{"a1"},
	}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	reg.ReplaceModel("old", Model{
		Name: "new", Provider: "openai", Type: "chat", BaseURL: "https://api.openai.com/v1", Aliases: []string{"a2"},
	})

	for _, gone := range []string{"old", "a1"} {
		if _, err := reg.Resolve(gone); err == nil {
			t.Errorf("%q still resolves", gone)
		}
	}
	for _, here := range []string{"new", "a2"} {
		m, err := reg.Resolve(here)
		if err != nil || m.Name != "new" {
			t.Errorf("Resolve(%q) = %v, %v", here, m.Name, err)
		}
	}
	if got := len(reg.List()); got != 1 {
		t.Errorf("List len = %d, want 1", got)
	}
}

// TestRegistry_FallbackForConcurrentWrites runs lookups beside writes of the
// same entry, for the race detector.
func TestRegistry_FallbackForConcurrentWrites(t *testing.T) {
	t.Parallel()

	reg, err := NewRegistry([]config.ModelConfig{
		{Name: "a", Provider: "openai", BaseURL: "http://127.0.0.1:1", Fallback: "b"},
		{Name: "b", Provider: "openai", BaseURL: "http://127.0.0.1:1"},
	})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	var allowed atomic.Bool
	reg.SetFallbackGate(allowed.Load)
	m, _ := reg.Entry("a")

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 200 {
			allowed.Store(i%2 == 0)
			reg.AddModel(m)
		}
	}()
	go func() {
		defer wg.Done()
		for range 200 {
			if next, ok := reg.FallbackFor("a", map[string]bool{}); ok && next.Name != "b" {
				t.Errorf("fallback = %q, want b", next.Name)
			}
		}
	}()
	wg.Wait()
}
