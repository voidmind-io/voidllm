package proxy

import "testing"

func TestGeminiStreamUsage_UsesTotalTokenCount(t *testing.T) {
	t.Parallel()
	a := &GeminiAdapter{}
	// Total includes 30 thinking tokens the candidates count omits.
	transformLine1(a, []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":10,"totalTokenCount":45}}`))
	got := a.StreamUsage()
	if got.PromptTokens != 5 || got.CompletionTokens != 10 || got.TotalTokens != 45 {
		t.Errorf("usage = %+v, want 5/10/45", got)
	}
}

func TestGeminiStreamUsage_FallsBackToPromptPlusCandidates(t *testing.T) {
	t.Parallel()
	a := &GeminiAdapter{}
	transformLine1(a, []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":10}}`))
	if got := a.StreamUsage().TotalTokens; got != 15 {
		t.Errorf("TotalTokens = %d, want 15", got)
	}
}

func TestGeminiStreamUsage_EarlierCountsSurviveChunkWithoutUsage(t *testing.T) {
	t.Parallel()
	a := &GeminiAdapter{}
	transformLine1(a, []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]}}],"usageMetadata":{"promptTokenCount":7,"cachedContentTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":9}}`))
	// A terminal chunk without usage, then one with zero usage.
	transformLine1(a, []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"b"}]},"finishReason":"STOP"}]}`))
	transformLine1(a, []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"c"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0,"totalTokenCount":0}}`))
	got := a.StreamUsage()
	if got.PromptTokens != 7 || got.CompletionTokens != 2 || got.TotalTokens != 9 || got.CachedReadTokens != 3 {
		t.Errorf("usage = %+v, want 7/2/9 with 3 cached", got)
	}
}
