package proxy

import (
	"encoding/json"
	"strings"
	"testing"
)

// streamChunks feeds lines through the adapter and returns every produced JSON
// chunk (data: payloads other than [DONE]).
func streamChunks(t *testing.T, a Adapter, lines []string) []openAIChunk {
	t.Helper()
	var chunks []openAIChunk
	for _, l := range lines {
		out, err := a.TransformStreamLine([]byte(l))
		if err != nil {
			t.Fatalf("TransformStreamLine(%q): %v", l, err)
		}
		for _, o := range out {
			payload := strings.TrimPrefix(string(o), "data: ")
			if payload == "" || payload == "[DONE]" || !strings.HasPrefix(string(o), "data: ") {
				continue
			}
			var c openAIChunk
			if err := json.Unmarshal([]byte(payload), &c); err != nil {
				t.Fatalf("unmarshal chunk %q: %v", payload, err)
			}
			chunks = append(chunks, c)
		}
	}
	return chunks
}

func assertStableChunkIdentity(t *testing.T, chunks []openAIChunk, wantModel string) {
	t.Helper()
	if len(chunks) < 3 {
		t.Fatalf("got %d chunks, want at least 3", len(chunks))
	}
	first := chunks[0]
	if !strings.HasPrefix(first.ID, "chatcmpl-") {
		t.Fatalf("id = %q, want chatcmpl- prefix", first.ID)
	}
	if first.Created == nil || *first.Created <= 0 {
		t.Fatalf("created = %v, want a unix timestamp", first.Created)
	}
	for i, c := range chunks {
		if c.ID != first.ID {
			t.Errorf("chunk %d id = %q, want %q", i, c.ID, first.ID)
		}
		if c.Created == nil || *c.Created != *first.Created {
			t.Errorf("chunk %d created = %v, want %d", i, c.Created, *first.Created)
		}
		if c.Model == nil || *c.Model != wantModel {
			t.Errorf("chunk %d model = %v, want %q", i, c.Model, wantModel)
		}
	}
}

func TestAnthropicStream_StableIDCreatedModel(t *testing.T) {
	t.Parallel()

	a := &AnthropicAdapter{}
	if _, err := a.TransformRequest([]byte(`{"model":"claude-x","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`), Model{}); err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	chunks := streamChunks(t, a, []string{
		`data: {"type":"message_start","message":{"id":"msg_upstream_1","usage":{"input_tokens":5}}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"a"}}`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"b"}}`,
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		`data: {"type":"message_stop"}`,
	})
	assertStableChunkIdentity(t, chunks, "claude-x")
	for _, c := range chunks {
		if strings.Contains(c.ID, "msg_upstream_1") {
			t.Errorf("upstream id echoed: %q", c.ID)
		}
	}
	if last := chunks[len(chunks)-1]; last.Usage == nil {
		t.Error("last chunk is not the usage chunk")
	}
}

func TestAnthropicIDsDifferPerRequest(t *testing.T) {
	t.Parallel()

	ids := map[string]bool{}
	for i := 0; i < 2; i++ {
		a := &AnthropicAdapter{}
		if _, err := a.TransformRequest([]byte(`{"model":"claude-x","messages":[{"role":"user","content":"hi"}]}`), Model{}); err != nil {
			t.Fatalf("TransformRequest: %v", err)
		}
		out, err := a.TransformResponse([]byte(`{"id":"msg_up","content":[{"type":"text","text":"x"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
		if err != nil {
			t.Fatalf("TransformResponse: %v", err)
		}
		var r struct {
			ID      string `json:"id"`
			Created int64  `json:"created"`
		}
		if err := json.Unmarshal(out, &r); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(r.ID, "chatcmpl-") || r.Created <= 0 {
			t.Errorf("id = %q created = %d, want chatcmpl- id and timestamp", r.ID, r.Created)
		}
		ids[r.ID] = true
	}
	if len(ids) != 2 {
		t.Errorf("ids = %v, want two distinct ids across requests", ids)
	}
}

func TestGeminiStream_StableIDCreatedModel(t *testing.T) {
	t.Parallel()

	a := &GeminiAdapter{}
	if _, err := a.TransformRequest([]byte(`{"model":"gemini-x","stream":true,"messages":[{"role":"user","content":"hi"}]}`), Model{}); err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	chunks := streamChunks(t, a, []string{
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"a"}]}}]}`,
		"",
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"b"}]}}]}`,
		"",
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"c"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":3}}`,
		"",
	})
	assertStableChunkIdentity(t, chunks, "gemini-x")
}

func TestGeminiNonStream_MintedIDAndCreated(t *testing.T) {
	t.Parallel()

	a := &GeminiAdapter{}
	if _, err := a.TransformRequest([]byte(`{"model":"gemini-x","messages":[{"role":"user","content":"hi"}]}`), Model{}); err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	wantID, wantCreated := a.meta.id, a.meta.created
	out, err := a.TransformResponse([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`))
	if err != nil {
		t.Fatalf("TransformResponse: %v", err)
	}
	var r struct {
		ID      string `json:"id"`
		Created int64  `json:"created"`
		Model   string `json:"model"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.ID, "chatcmpl-") || r.ID != wantID {
		t.Errorf("id = %q, want minted %q", r.ID, wantID)
	}
	if r.Created == 0 || r.Created != wantCreated {
		t.Errorf("created = %d, want non-zero minted %d", r.Created, wantCreated)
	}
	if r.Model != "gemini-x" {
		t.Errorf("model = %q", r.Model)
	}
}

func TestBedrockNonStream_CreatedAndMintedID(t *testing.T) {
	t.Parallel()

	a := &BedrockAdapter{}
	if _, err := a.TransformRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`), Model{}); err != nil {
		t.Fatalf("TransformRequest: %v", err)
	}
	out, err := a.TransformResponse([]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"hello"}]}},"stopReason":"end_turn","usage":{"inputTokens":3,"outputTokens":2,"totalTokens":5}}`))
	if err != nil {
		t.Fatalf("TransformResponse: %v", err)
	}
	var r struct {
		ID      string `json:"id"`
		Created int64  `json:"created"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatal(err)
	}
	if r.ID != a.responseID || !strings.HasPrefix(r.ID, "chatcmpl-") || r.Created == 0 || r.Created != a.created {
		t.Errorf("id = %q created = %d, want minted %q / %d", r.ID, r.Created, a.responseID, a.created)
	}
}

func TestBedrockStream_EveryChunkHasCreatedAndModel(t *testing.T) {
	t.Parallel()

	a := &BedrockAdapter{responseID: "chatcmpl-9", created: 1700000000, modelName: "m"}
	lines, err := bsFeed(a, bsStart, bsText(0, "Hel"), bsText(0, "lo"), bsBlkStop, bsStop, bsMeta)
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	chunks := bsChunks(t, lines)
	if len(chunks) < 3 {
		t.Fatalf("chunks = %d", len(chunks))
	}
	for i, c := range chunks {
		if c["id"] != "chatcmpl-9" || c["created"] != float64(1700000000) || c["model"] != "m" {
			t.Errorf("chunk %d = %v, want id chatcmpl-9, created 1700000000, model m", i, c)
		}
	}
}
