package proxy_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// streamedCounts are the token counts of one request, as recorded or as sent.
type streamedCounts struct {
	prompt, completion, total, cachedRead, cacheWrite int
}

// clientStreamCounts returns the counts of every usage chunk in an OpenAI
// format SSE body.
func clientStreamCounts(t *testing.T, body string) []streamedCounts {
	t.Helper()
	var out []streamedCounts
	for _, line := range strings.Split(body, "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok || !strings.Contains(data, `"usage":{`) {
			continue
		}
		var chunk struct {
			Usage struct {
				PromptTokens     int `json:"prompt_tokens"`
				CompletionTokens int `json:"completion_tokens"`
				TotalTokens      int `json:"total_tokens"`
				Details          struct {
					CachedTokens        int `json:"cached_tokens"`
					CacheCreationTokens int `json:"cache_creation_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
		}
		if err := jsonx.Unmarshal([]byte(data), &chunk); err != nil {
			t.Fatalf("usage chunk: %v", err)
		}
		u := chunk.Usage
		out = append(out, streamedCounts{u.PromptTokens, u.CompletionTokens, u.TotalTokens,
			u.Details.CachedTokens, u.Details.CacheCreationTokens})
	}
	return out
}

func TestHandle_AnthropicStreamUsageRecordedAsSent(t *testing.T) {
	t.Parallel()

	event := func(data string) string { return "data: " + data + "\n\n" }
	start := event(`{"type":"message_start","message":{"id":"msg_h","usage":{"input_tokens":100,"cache_read_input_tokens":40,"cache_creation_input_tokens":20,"output_tokens":1}}}`)
	text := event(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + replyMarker + `"}}`)
	delta := event(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":150,"cache_read_input_tokens":60,"cache_creation_input_tokens":"30","output_tokens":7}}`)
	lastDelta := event(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":0}}`)
	stop := event(`{"type":"message_stop"}`)

	want := streamedCounts{prompt: 230, completion: 7, total: 237, cachedRead: 60, cacheWrite: 20}

	tests := []struct {
		name       string
		events     string
		wantStatus int
		wantSent   bool
	}{
		{"complete stream", start + text + delta + lastDelta + stop, http.StatusOK, true},
		{"stream breaks after message_delta", start + text + delta, http.StatusBadGateway, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			up := seqStreamUpstream(t, tc.events)
			env := newNHEnv(t, nhOpts{models: []config.ModelConfig{anthModel("au", up.srv.URL)}})
			status, body := env.post(t, "/v1/chat/completions", fmt.Sprintf(
				`{"model":"au","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":%q}]}`, promptMarker))
			if status != http.StatusOK {
				t.Fatalf("status %d body %s", status, body)
			}

			rows := env.waitRows(t, 1)
			got := streamedCounts{prompt: rows[0].prompt, completion: rows[0].completion, total: rows[0].total}
			if err := env.d.SQL().QueryRowContext(context.Background(),
				"SELECT cached_read_tokens, cache_write_tokens FROM usage_events").
				Scan(&got.cachedRead, &got.cacheWrite); err != nil {
				t.Fatalf("query cache tokens: %v", err)
			}
			if got != want {
				t.Errorf("recorded = %+v, want %+v", got, want)
			}
			if rows[0].status != tc.wantStatus {
				t.Errorf("usage status = %d, want %d", rows[0].status, tc.wantStatus)
			}

			sent := clientStreamCounts(t, body)
			if !tc.wantSent {
				if len(sent) != 0 || strings.Contains(body, "[DONE]") {
					t.Errorf("broken stream sent usage %+v or [DONE]: %s", sent, body)
				}
				return
			}
			if len(sent) != 1 || sent[0] != got {
				t.Errorf("client usage = %+v, want one chunk equal to the record %+v", sent, got)
			}
		})
	}
}

func TestNativeHandler_MessagesStreamUsageFromMessageDelta(t *testing.T) {
	t.Parallel()

	events := msgStart + msgDelta +
		"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":150,"cache_read_input_tokens":60,"cache_creation_input_tokens":30,"output_tokens":9}}` + "\n\n" +
		"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	up := seqStreamUpstream(t, events)
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{anthModel("nu", up.srv.URL)}})

	status, body := env.post(t, "/v1/messages", messagesBody("nu", true))
	if status != http.StatusOK || body != events {
		t.Fatalf("status %d body %q, want 200 with the upstream stream untouched", status, body)
	}
	rows := env.waitRows(t, 1)
	if rows[0].prompt != 240 || rows[0].completion != 9 || rows[0].total != 249 {
		t.Errorf("usage row = %+v, want 240/9/249 tokens", rows[0])
	}
}
