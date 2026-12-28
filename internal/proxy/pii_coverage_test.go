// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package proxy

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// An endpoint that skips providers it cannot serve walks further down a
// fallback chain than the chat route. The coverage must count those targets.
func TestPIIModelCoverage_NativeChainReachesDeeper(t *testing.T) {
	t.Parallel()
	off := false
	reg, err := NewRegistry([]config.ModelConfig{
		{Name: "first", Provider: "openai", BaseURL: "https://a.example.com/v1", Fallback: "second"},
		{Name: "second", Provider: "openai", BaseURL: "https://b.example.com/v1", Fallback: "third"},
		{Name: "third", Provider: "anthropic", BaseURL: "https://c.example.com", PIIFilter: &off},
	})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	p := NewProxyHandler(reg, slog.New(slog.DiscardHandler))
	p.FallbackMaxDepth = 1

	byName := map[string]PIIModelCoverage{}
	for _, c := range p.PIIModelCoverage("org") {
		byName[c.Name] = c
	}
	first := byName["first"]
	if first.Coverage != PIIPreviewCoveragePartial || first.Targets != 3 || first.UnfilteredTargets != 1 {
		t.Errorf("first = %+v", first)
	}
	if !slices.Equal(first.FallbackModels, []string{"second", "third"}) {
		t.Errorf("fallback models = %v", first.FallbackModels)
	}
	if !slices.Equal(first.UnfilteredReasons, []string{PIIPreviewReasonFilterOff}) {
		t.Errorf("reasons = %v", first.UnfilteredReasons)
	}

	p.FallbackMaxDepth = 0
	for _, c := range p.PIIModelCoverage("org") {
		if c.Name == "first" && (c.Coverage != PIIPreviewCoverageAll || c.Targets != 1 || len(c.FallbackModels) != 0) {
			t.Errorf("without fallbacks: %+v", c)
		}
	}
}

func TestPIIModelCoverage_NoRegistry(t *testing.T) {
	t.Parallel()
	if got := (&ProxyHandler{}).PIIModelCoverage("org"); len(got) != 0 {
		t.Errorf("coverage = %v", got)
	}
}

// Without a target nothing is claimed to be anonymized.
func TestPIICoverageOf_NoTarget(t *testing.T) {
	t.Parallel()
	coverage, reason, unfiltered := piiCoverageOf(nil)
	if coverage != PIIPreviewCoverageNotReachable || reason != PIIPreviewReasonNoTarget || unfiltered != 0 {
		t.Errorf("got %s %s %d", coverage, reason, unfiltered)
	}
}

// The listing for the report does not expand wildcard entries.
func TestAvailableEntries_NoExamples(t *testing.T) {
	t.Parallel()
	reg, err := NewRegistry([]config.ModelConfig{{Name: "claude-*", Provider: "anthropic", Match: config.MatchPrefix}})
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	got := availableEntries(reg, nil, nil, "org", "", "")
	if len(got) != 1 || got[0].Examples != nil || !got[0].Pattern {
		t.Errorf("entries = %+v", got)
	}
}

// Every proxied path that forwards prompt text is covered.
func TestPIICoverageEndpoints_AllTextPaths(t *testing.T) {
	t.Parallel()
	got := PIICoverageEndpoints()
	for _, path := range got {
		if !isAllowedPath(path) {
			t.Errorf("%q is not a proxied path", path)
		}
	}
	for _, path := range []string{"chat/completions", "completions", "embeddings", "rerank", "score", "messages", messagesCountTokensPath, "responses"} {
		if !slices.Contains(got, path) {
			t.Errorf("%q is not covered", path)
		}
	}
}
