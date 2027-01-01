package proxy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
)

const (
	lcMessageStart = `data: {"type":"message_start","message":{"id":"msg_lc","type":"message","role":"assistant","content":[],"model":"claude-test","usage":{"input_tokens":11,"output_tokens":0}}}`
	lcBlockStart   = `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`
	lcBlockDelta   = `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`
	lcBlockStop    = `data: {"type":"content_block_stop","index":0}`
	lcMessageDelta = `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":7}}`
	lcMessageStop  = `data: {"type":"message_stop"}`
	lcPing         = `data: {"type":"ping"}`
)

func TestAnthropicStreamLifecycle_FirstEvent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		line      string
		wantAbort bool
	}{
		{"content_block_start first aborts", lcBlockStart, true},
		{"content_block_delta first aborts", lcBlockDelta, true},
		{"message_delta first aborts", lcMessageDelta, true},
		{"message_stop first aborts", lcMessageStop, true},
		{"ping first does not abort", lcPing, false},
		{"content_block_stop first does not abort", lcBlockStop, false},
		{"unknown event first does not abort", `data: {"type":"brand_new_event"}`, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := &AnthropicAdapter{}
			out, err := a.TransformStreamLine([]byte(tc.line))
			if tc.wantAbort {
				if !errors.Is(err, errStreamTransformAborted) {
					t.Fatalf("err = %v, want errStreamTransformAborted", err)
				}
				if len(out) != 0 {
					t.Errorf("output = %q, want none on abort", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestAnthropicStreamLifecycle_MessageStartViolations(t *testing.T) {
	t.Parallel()

	const badStart = `data: {"type":"message_start","message":{"usage":{"input_tokens":"many"}}}`

	tests := []struct {
		name  string
		lines []string
		// abortAt lists the indices of lines that must each return
		// errStreamTransformAborted when fed to the same adapter in order.
		abortAt []int
	}{
		{"duplicate message_start aborts", []string{lcMessageStart, lcMessageStart}, []int{1}},
		{"message_start with non-object message aborts", []string{`data: {"type":"message_start","message":"oops"}`}, []int{0}},
		{"truncated JSON message_start aborts", []string{`data: {"type":"message_start","message":`}, []int{0}},
		{"message_start with wrong field types aborts", []string{badStart}, []int{0}},
		{"events after malformed message_start still abort", []string{badStart, lcBlockDelta, lcMessageDelta}, []int{0, 1, 2}},
		{"[DONE] before message_start aborts", []string{`data: [DONE]`}, []int{0}},
		{"non-JSON data line after message_start aborts", []string{lcMessageStart, `data: not json`}, []int{1}},
		{"error event before message_start aborts", []string{`data: {"type":"error","error":{"type":"overloaded_error","message":"x"}}`}, []int{0}},
		{"error event after message_start aborts", []string{lcMessageStart, lcBlockDelta, `data: {"type":"error","error":{"type":"overloaded_error","message":"x"}}`}, []int{2}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			want := make(map[int]bool, len(tc.abortAt))
			for _, i := range tc.abortAt {
				want[i] = true
			}
			a := &AnthropicAdapter{}
			for i, l := range tc.lines {
				out, err := a.TransformStreamLine([]byte(l))
				if want[i] {
					if !errors.Is(err, errStreamTransformAborted) {
						t.Fatalf("line %d: err = %v, want errStreamTransformAborted", i, err)
					}
					if len(out) != 0 {
						t.Errorf("line %d: output = %q, want none on abort", i, out)
					}
					continue
				}
				if err != nil {
					t.Fatalf("line %d: unexpected error: %v", i, err)
				}
			}
		})
	}
}

func TestAnthropicStreamLifecycle_PingThenNormalStream(t *testing.T) {
	t.Parallel()

	a := &AnthropicAdapter{}
	if _, err := a.TransformStreamLine([]byte(lcPing)); err != nil {
		t.Fatalf("ping: %v", err)
	}
	out, err := a.TransformStreamLine([]byte(lcMessageStart))
	if err != nil {
		t.Fatalf("message_start after ping: %v", err)
	}
	if len(out) != 1 || !strings.Contains(string(out[0]), `"role":"assistant"`) {
		t.Errorf("message_start output = %q, want one role chunk", out)
	}
	out, err = a.TransformStreamLine([]byte(lcBlockDelta))
	if err != nil {
		t.Fatalf("delta: %v", err)
	}
	if len(out) != 1 || !strings.Contains(string(out[0]), `"content":"hello"`) {
		t.Errorf("delta output = %q, want content chunk", out)
	}
}

func TestAnthropicStreamLifecycle_NormalStream(t *testing.T) {
	t.Parallel()

	a := &AnthropicAdapter{}
	var all []string
	for _, l := range []string{lcMessageStart, lcBlockStart, lcBlockDelta, lcBlockStop, lcMessageDelta, lcMessageStop} {
		out, err := a.TransformStreamLine([]byte(l))
		if err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		for _, o := range out {
			all = append(all, string(o))
		}
	}
	joined := strings.Join(all, "")
	if strings.Contains(joined, "msg_lc") {
		t.Errorf("output echoes the upstream message id\n%s", joined)
	}
	for _, want := range []string{`"role":"assistant"`, `"content":"hello"`, `"finish_reason":"stop"`, "[DONE]", "chatcmpl-"} {
		if !strings.Contains(joined, want) {
			t.Errorf("output missing %q\n%s", want, joined)
		}
	}
	u := a.StreamUsage()
	if u.PromptTokens != 11 || u.CompletionTokens != 7 || u.TotalTokens != 18 {
		t.Errorf("StreamUsage = %+v, want prompt 11 completion 7 total 18", u)
	}
}

func TestAnthropicStreamLifecycle_OneFinishReason(t *testing.T) {
	t.Parallel()

	const (
		noReason  = `data: {"type":"message_delta","delta":{},"usage":{"input_tokens":20,"output_tokens":3}}`
		nullDelta = `data: {"type":"message_delta","delta":{"stop_reason":null},"usage":{"input_tokens":20,"output_tokens":3}}`
		endTurn   = `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":20,"output_tokens":3}}`
		maxTokens = `data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"},"usage":{"output_tokens":9}}`
		usageOnly = `data: {"type":"message_delta","delta":{},"usage":{"output_tokens":9}}`
	)

	tests := []struct {
		name   string
		deltas []string
		want   string
		// wantAt is the index of the event that must produce the finish_reason;
		// len(deltas) stands for message_stop.
		wantAt         int
		wantCompletion int
	}{
		{"both carry a stop_reason, first wins", []string{endTurn, maxTokens}, "stop", 0, 9},
		{"only the first carries a stop_reason", []string{endTurn, usageOnly}, "stop", 0, 9},
		{"stop_reason missing, then set", []string{noReason, maxTokens}, "length", 1, 9},
		{"stop_reason null, then set", []string{nullDelta, maxTokens}, "length", 1, 9},
		{"no stop_reason at all", []string{noReason, usageOnly}, "stop", 2, 9},
		{"single delta without stop_reason", []string{noReason}, "stop", 1, 3},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := &AnthropicAdapter{includeUsage: true}
			for _, l := range []string{lcMessageStart, lcBlockStart, lcBlockDelta, lcBlockStop} {
				if _, err := a.TransformStreamLine([]byte(l)); err != nil {
					t.Fatalf("line %q: %v", l, err)
				}
			}

			var reasons, lines []string
			var at []int
			for i, l := range append(append([]string{}, tc.deltas...), lcMessageStop) {
				out, err := a.TransformStreamLine([]byte(l))
				if err != nil {
					t.Fatalf("line %q: %v", l, err)
				}
				for _, o := range out {
					lines = append(lines, string(o))
					if string(o) == "data: [DONE]" {
						continue
					}
					for _, ch := range parseChunk(t, o).Choices {
						if ch.FinishReason != nil {
							reasons = append(reasons, *ch.FinishReason)
							at = append(at, i)
						}
					}
				}
			}

			if len(reasons) != 1 {
				t.Fatalf("finish_reasons = %q, want exactly one", reasons)
			}
			if reasons[0] != tc.want || at[0] != tc.wantAt {
				t.Errorf("finish_reason = %q at event %d, want %q at event %d", reasons[0], at[0], tc.want, tc.wantAt)
			}
			// The finish chunk precedes the usage chunk, which precedes [DONE].
			if len(lines) != 3 || !strings.Contains(lines[0], `"finish_reason":"`) ||
				!strings.Contains(lines[1], `"usage":{`) || lines[2] != "data: [DONE]" {
				t.Errorf("lines = %q, want finish chunk, usage chunk, [DONE]", lines)
			}

			u := a.StreamUsage()
			if u.PromptTokens != 20 || u.CompletionTokens != tc.wantCompletion || u.TotalTokens != 20+tc.wantCompletion {
				t.Errorf("StreamUsage = %+v, want prompt 20 completion %d", u, tc.wantCompletion)
			}
		})
	}
}

// A stream without any message_delta gets no invented finish_reason.
func TestAnthropicStreamLifecycle_NoMessageDelta(t *testing.T) {
	t.Parallel()

	a := &AnthropicAdapter{startSeen: true}
	out, err := a.TransformStreamLine([]byte(lcMessageStop))
	if err != nil {
		t.Fatalf("message_stop: %v", err)
	}
	if len(out) != 1 || string(out[0]) != "data: [DONE]" {
		t.Errorf("output = %q, want only [DONE]", out)
	}
}

// lifecycleUpstream serves the given SSE data lines as an Anthropic stream.
func lifecycleUpstream(t *testing.T, lines []string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, l := range lines {
			fmt.Fprintf(w, "%s\n\n", l)
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// waitForLoggedUsage polls usage_events for the first row and returns its
// status code and prompt tokens.
func waitForLoggedUsage(t *testing.T, d *db.DB) (status, promptTokens int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		err := d.SQL().QueryRowContext(context.Background(),
			"SELECT status_code, prompt_tokens FROM usage_events ORDER BY rowid DESC LIMIT 1").
			Scan(&status, &promptTokens)
		if err == nil {
			return status, promptTokens
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("usage event was not logged within deadline")
	return 0, 0
}

func TestHandle_AnthropicStreamLifecycle(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		lines        []string
		wantStatus   int
		wantAbort    bool
		wantPromptGT int
	}{
		{
			name:       "missing message_start is recorded as 502",
			lines:      []string{lcBlockStart, lcBlockDelta, lcBlockStop, lcMessageDelta, lcMessageStop},
			wantStatus: http.StatusBadGateway,
			wantAbort:  true,
		},
		{
			name:       "[DONE] without message_start is recorded as 502",
			lines:      []string{`data: [DONE]`},
			wantStatus: http.StatusBadGateway,
			wantAbort:  true,
		},
		{
			name:         "normal stream is recorded as 200 with prompt tokens",
			lines:        []string{lcMessageStart, lcBlockStart, lcBlockDelta, lcBlockStop, lcMessageDelta, lcMessageStop},
			wantStatus:   http.StatusOK,
			wantPromptGT: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			upstream := lifecycleUpstream(t, tc.lines)
			reg, err := NewRegistry([]config.ModelConfig{{
				Name:     "lc-anthropic",
				Provider: "anthropic",
				BaseURL:  upstream.URL,
				APIKey:   "upstream-secret",
			}})
			if err != nil {
				t.Fatalf("NewRegistry: %v", err)
			}
			h, _, d := newTerminationTestHandler(t, reg)
			baseURL, rawKey := startAuthedTestServer(t, h, terminationKeyInfo("org-lc"))
			body := doStreamRequest(t, baseURL, rawKey, "lc-anthropic")

			if tc.wantAbort {
				if n := countSegmentsContaining(body, "stream_transform_aborted"); n != 1 {
					t.Errorf("abort segments = %d, want 1\noutput: %s", n, body)
				}
				if strings.Contains(body, "[DONE]") {
					t.Errorf("[DONE] present, want absent\noutput: %s", body)
				}
			} else {
				if strings.Contains(body, "stream_transform_aborted") {
					t.Errorf("unexpected abort event\noutput: %s", body)
				}
				if !strings.Contains(body, "[DONE]") {
					t.Errorf("[DONE] absent\noutput: %s", body)
				}
			}

			status, prompt := waitForLoggedUsage(t, d)
			if status != tc.wantStatus {
				t.Errorf("usage status_code = %d, want %d", status, tc.wantStatus)
			}
			if tc.wantStatus == http.StatusOK && prompt <= tc.wantPromptGT {
				t.Errorf("prompt_tokens = %d, want > %d", prompt, tc.wantPromptGT)
			}
		})
	}
}
