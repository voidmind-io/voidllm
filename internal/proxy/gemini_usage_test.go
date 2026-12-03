package proxy

import (
	"encoding/json"
	"testing"
)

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

func TestGeminiStreamUsage_SmallerTotalNeverUndercounts(t *testing.T) {
	t.Parallel()
	a := &GeminiAdapter{}
	transformLine1(a, []byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":10,"totalTokenCount":8}}`))
	if got := a.StreamUsage().TotalTokens; got != 15 {
		t.Errorf("stream TotalTokens = %d, want 15", got)
	}
}

func TestGeminiTransformResponse_SmallerTotalNeverUndercounts(t *testing.T) {
	t.Parallel()
	a := &GeminiAdapter{}
	out, err := a.TransformResponse([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"x"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":10,"totalTokenCount":8}}`))
	if err != nil {
		t.Fatalf("TransformResponse: %v", err)
	}
	var resp struct {
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Usage.TotalTokens != 15 {
		t.Errorf("total_tokens = %d, want 15", resp.Usage.TotalTokens)
	}
}

func TestMergeStreamUsage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name               string
		adapter, extracted UsageInfo
		want               UsageInfo
	}{
		{"adapter with counts wins", UsageInfo{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7}, UsageInfo{PromptTokens: 1, TotalTokens: 1}, UsageInfo{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7}},
		{"extractor replaces empty adapter", UsageInfo{}, UsageInfo{PromptTokens: 4, CompletionTokens: 1, TotalTokens: 5}, UsageInfo{PromptTokens: 4, CompletionTokens: 1, TotalTokens: 5}},
		{"total-only adapter survives empty extractor", UsageInfo{TotalTokens: 90}, UsageInfo{}, UsageInfo{TotalTokens: 90}},
		{"larger adapter total is kept", UsageInfo{TotalTokens: 90}, UsageInfo{PromptTokens: 4, CompletionTokens: 1, TotalTokens: 5}, UsageInfo{PromptTokens: 4, CompletionTokens: 1, TotalTokens: 90}},
		{"larger extractor total wins", UsageInfo{TotalTokens: 3}, UsageInfo{PromptTokens: 4, CompletionTokens: 1, TotalTokens: 5}, UsageInfo{PromptTokens: 4, CompletionTokens: 1, TotalTokens: 5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := mergeStreamUsage(tt.adapter, tt.extracted); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}
