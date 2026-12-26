package proxy

import (
	"bytes"
	"errors"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

func TestAnthropicStreamUsage_InputAndCacheFromMessageDelta(t *testing.T) {
	t.Parallel()

	const (
		start = `data: {"type":"message_start","message":{"id":"msg_u","usage":{"input_tokens":100,"cache_read_input_tokens":40,"cache_creation_input_tokens":20,"output_tokens":1}}}`
		text  = `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"invented words"}}`
		stop  = `data: {"type":"message_stop"}`
	)
	delta := func(usage string) string {
		return `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":` + usage + `}`
	}
	want := func(input, read, write, output int) UsageInfo {
		prompt := input + read + write
		return UsageInfo{
			PromptTokens:     prompt,
			CompletionTokens: output,
			TotalTokens:      prompt + output,
			CachedReadTokens: read,
			CacheWriteTokens: write,
		}
	}

	tests := []struct {
		name   string
		events []string
		want   UsageInfo
	}{
		{
			name: "delta higher",
			events: []string{start, text,
				delta(`{"input_tokens":150,"cache_read_input_tokens":60,"cache_creation_input_tokens":30,"output_tokens":7}`), stop},
			want: want(150, 60, 30, 7),
		},
		{
			name: "delta equal",
			events: []string{start, text,
				delta(`{"input_tokens":100,"cache_read_input_tokens":40,"cache_creation_input_tokens":20,"output_tokens":7}`), stop},
			want: want(100, 40, 20, 7),
		},
		{
			name: "delta lower",
			events: []string{start, text,
				delta(`{"input_tokens":1,"cache_read_input_tokens":2,"cache_creation_input_tokens":0,"output_tokens":7}`), stop},
			want: want(100, 40, 20, 7),
		},
		{
			name:   "delta values missing",
			events: []string{start, text, delta(`{"output_tokens":7}`), stop},
			want:   want(100, 40, 20, 7),
		},
		{
			name: "delta values null",
			events: []string{start, text,
				delta(`{"input_tokens":null,"cache_read_input_tokens":null,"cache_creation_input_tokens":null,"output_tokens":7}`), stop},
			want: want(100, 40, 20, 7),
		},
		{
			name:   "delta usage null",
			events: []string{start, text, delta(`null`), stop},
			want:   want(100, 40, 20, 0),
		},
		{
			name: "several deltas keep the highest input and the last output",
			events: []string{start, text,
				delta(`{"input_tokens":150,"cache_read_input_tokens":40,"output_tokens":3}`),
				delta(`{"input_tokens":120,"cache_creation_input_tokens":35,"output_tokens":5}`),
				delta(`{"output_tokens":9}`), stop},
			want: want(150, 40, 35, 9),
		},
		{
			name: "cache only",
			events: []string{
				`data: {"type":"message_start","message":{"id":"msg_u","usage":{"input_tokens":100,"output_tokens":1}}}`,
				text,
				delta(`{"cache_read_input_tokens":500,"cache_creation_input_tokens":200,"output_tokens":7}`), stop},
			want: want(100, 500, 200, 7),
		},
		{
			name: "string input count, other counts readable",
			events: []string{start, text,
				delta(`{"input_tokens":"150","cache_read_input_tokens":60,"cache_creation_input_tokens":30,"output_tokens":7}`), stop},
			want: want(100, 60, 30, 7),
		},
		{
			name: "fractional cache read, other counts readable",
			events: []string{start, text,
				delta(`{"input_tokens":150,"cache_read_input_tokens":1.5,"cache_creation_input_tokens":30,"output_tokens":7}`), stop},
			want: want(150, 40, 30, 7),
		},
		{
			name: "object as cache write, other counts readable",
			events: []string{start, text,
				delta(`{"input_tokens":150,"cache_read_input_tokens":60,"cache_creation_input_tokens":{},"output_tokens":7}`), stop},
			want: want(150, 60, 20, 7),
		},
		{
			name: "string output count",
			events: []string{start, text,
				delta(`{"input_tokens":150,"output_tokens":"7"}`), stop},
			want: want(150, 40, 20, 0),
		},
		{
			name:   "usage is not an object",
			events: []string{start, text, delta(`"none"`), stop},
			want:   want(100, 40, 20, 0),
		},
		{
			name: "second delta without output",
			events: []string{start, text, delta(`{"output_tokens":7}`),
				delta(`{"input_tokens":150}`), stop},
			want: want(150, 40, 20, 7),
		},
		{
			name: "second delta with null output",
			events: []string{start, text, delta(`{"output_tokens":7}`),
				delta(`{"output_tokens":null}`), stop},
			want: want(100, 40, 20, 7),
		},
		{
			name: "second delta with zero output",
			events: []string{start, text, delta(`{"output_tokens":7}`),
				delta(`{"output_tokens":0}`), stop},
			want: want(100, 40, 20, 7),
		},
		{
			name: "negative values in delta",
			events: []string{start, text, delta(`{"output_tokens":7}`),
				delta(`{"input_tokens":-5,"cache_read_input_tokens":-5,"cache_creation_input_tokens":-5,"output_tokens":-5}`), stop},
			want: want(100, 40, 20, 7),
		},
		{
			name: "negative values in start",
			events: []string{
				`data: {"type":"message_start","message":{"id":"msg_u","usage":{"input_tokens":100,"cache_read_input_tokens":-40,"cache_creation_input_tokens":-20}}}`,
				text, delta(`{"output_tokens":7}`), stop},
			want: want(100, 0, 0, 7),
		},
		{
			name: "negative values in start, aborted before message_delta",
			events: []string{
				`data: {"type":"message_start","message":{"id":"msg_u","usage":{"input_tokens":100,"cache_read_input_tokens":-40,"cache_creation_input_tokens":-20}}}`,
				text},
			want: want(100, 0, 0, 0),
		},
		{
			name:   "aborted before message_delta",
			events: []string{start, text},
			want:   want(100, 40, 20, 0),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := &AnthropicAdapter{}
			if _, err := a.TransformRequest([]byte(`{"model":"claude-test","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`), Model{}); err != nil {
				t.Fatalf("TransformRequest: %v", err)
			}
			var out [][]byte
			for _, ev := range tc.events {
				lines, err := a.TransformStreamLine([]byte(ev))
				if err != nil {
					t.Fatalf("TransformStreamLine(%s): %v", ev, err)
				}
				out = append(out, lines...)
			}

			got := a.StreamUsage()
			if got != tc.want {
				t.Errorf("StreamUsage() = %+v, want %+v", got, tc.want)
			}

			// The usage chunk sent to the client must agree with the recorded
			// usage. An aborted stream sends none.
			var sent []UsageInfo
			for _, line := range out {
				if bytes.Contains(line, []byte(`"usage":{`)) {
					sent = append(sent, extractUsage(bytes.TrimPrefix(line, []byte("data: "))))
				}
			}
			if tc.events[len(tc.events)-1] != stop {
				if len(sent) != 0 {
					t.Errorf("usage chunks = %d, want none", len(sent))
				}
				return
			}
			if len(sent) != 1 {
				t.Fatalf("usage chunks = %d, want 1", len(sent))
			}
			if sent[0] != tc.want {
				gotJSON, err := jsonx.Marshal(sent[0])
				if err != nil {
					t.Fatalf("marshal: %v", err)
				}
				t.Errorf("client usage = %s, want %+v", gotJSON, tc.want)
			}
		})
	}
}

func TestAnthropicStreamUsage_UnreadableMessageDelta(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		delta string
	}{
		{"not JSON", `data: {"type":"message_delta",`},
		{"number as stop_reason", `data: {"type":"message_delta","delta":{"stop_reason":5},"usage":{"output_tokens":7}}`},
		{"number as stop_reason and string count", `data: {"type":"message_delta","delta":{"stop_reason":5},"usage":{"input_tokens":"1"}}`},
		{"string as delta", `data: {"type":"message_delta","delta":"end_turn","usage":{"output_tokens":7}}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a := &AnthropicAdapter{startSeen: true}
			out, err := a.TransformStreamLine([]byte(tc.delta))
			if !errors.Is(err, errStreamTransformAborted) {
				t.Fatalf("err = %v, want errStreamTransformAborted", err)
			}
			if len(out) != 0 {
				t.Errorf("output = %q, want none on abort", out)
			}
		})
	}
}
