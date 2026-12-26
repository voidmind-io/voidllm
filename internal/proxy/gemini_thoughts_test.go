package proxy

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// Thinking tokens are billed as output and reported beside
// candidatesTokenCount, so both belong to the completion tokens.
func TestGeminiThoughtTokensAreCompletionTokens(t *testing.T) {
	t.Parallel()

	const usage = `"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"thoughtsTokenCount":100,"totalTokenCount":115}`

	for _, providerName := range []string{"gemini", "vertex"} {
		t.Run(providerName+" response", func(t *testing.T) {
			t.Parallel()
			a := &GeminiAdapter{}
			out, err := a.TransformResponse([]byte(`{"candidates":[{"content":{"parts":[{"text":"a"}]},"finishReason":"STOP"}],` + usage + `}`))
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Usage openAIUsage `json:"usage"`
			}
			if err := jsonx.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if got.Usage.PromptTokens != 10 || got.Usage.CompletionTokens != 105 || got.Usage.TotalTokens != 115 {
				t.Errorf("usage = %+v, want 10/105/115", got.Usage)
			}
		})
	}

	for name, lines := range map[string][]string{
		"one chunk": {
			`data: {"candidates":[{"content":{"parts":[{"text":"a"}]},"finishReason":"STOP"}],` + usage + `}`,
		},
		// Thoughts come first, the final chunk need not repeat them.
		"counts in different chunks": {
			`data: {"candidates":[{"content":{"parts":[{"text":"a"}]}}],"usageMetadata":{"promptTokenCount":10,"thoughtsTokenCount":100}}`,
			`data: {"candidates":[{"content":{"parts":[{"text":"b"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":115}}`,
		},
	} {
		t.Run("stream "+name, func(t *testing.T) {
			t.Parallel()
			a := &GeminiAdapter{}
			for _, line := range lines {
				if _, err := a.TransformStreamLine([]byte(line)); err != nil {
					t.Fatal(err)
				}
			}
			if got := a.StreamUsage(); got.PromptTokens != 10 || got.CompletionTokens != 105 || got.TotalTokens != 115 {
				t.Errorf("usage = %+v, want 10/105/115", got)
			}
		})
	}
}

// Negative counts from the upstream count as none, streamed or not.
func TestGeminiNegativeTokenCounts(t *testing.T) {
	t.Parallel()

	const body = `{"candidates":[{"content":{"parts":[{"text":"a"}]},"finishReason":"STOP"}],` +
		`"usageMetadata":{"promptTokenCount":-10,"cachedContentTokenCount":-3,"candidatesTokenCount":-5,"thoughtsTokenCount":7,"totalTokenCount":-8}}`

	out, err := (&GeminiAdapter{}).TransformResponse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Usage openAIUsage `json:"usage"`
	}
	if err := jsonx.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	want := openAIUsage{PromptTokens: 0, CompletionTokens: 7, TotalTokens: 7}
	if got.Usage != want {
		t.Errorf("response usage = %+v, want %+v", got.Usage, want)
	}

	a := &GeminiAdapter{}
	if _, err := a.TransformStreamLine([]byte("data: " + body)); err != nil {
		t.Fatal(err)
	}
	if u := a.StreamUsage(); u.PromptTokens != 0 || u.CompletionTokens != 7 || u.TotalTokens != 7 || u.CachedReadTokens != 0 {
		t.Errorf("stream usage = %+v, want 0/7/7", u)
	}
}
