package proxy

// Streams as the providers send them must reach the client completely and
// unchanged but for the restored values, and only upstream trouble may count
// against the circuit breaker.

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/circuitbreaker"
	"github.com/voidmind-io/voidllm/internal/pii"
)

// echoed stands in upstream events for the value the request carried: the
// upstream writes the pseudonym it received there, or the value itself when
// nothing was replaced.
const echoed = "§V§"

const streamMail = "jens.quellhorst@piiprop.example"

// streamThrough sends a chat or completion request through the proxy to an
// upstream that answers with events, and returns the data payloads the client
// read. cuts splits the echoed value across events.
func streamThrough(t *testing.T, provider, path, content string, events []string) (payloads []string, raw string, replaced *bool) {
	t.Helper()
	replaced = new(bool)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read: %v", err)
		}
		value := streamMail
		if p := anyPseudonymRe.FindString(string(body)); p != "" {
			value, *replaced = p, true
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			// echoed0 to echoed2 are the thirds of the value.
			e = strings.NewReplacer(echoed, value, "§0§", value[:2], "§1§", value[2:len(value)/2], "§2§", value[len(value)/2:]).Replace(e)
			if strings.HasPrefix(e, ":") || strings.HasPrefix(e, "event:") {
				writeUpstream(t, w, "%s\n", e)
				continue
			}
			writeUpstream(t, w, "data: %s\n\n", e)
		}
	}))
	t.Cleanup(upstream.Close)

	m := &Model{Name: "s-model", Provider: provider, BaseURL: upstream.URL, APIKey: "k", AzureDeployment: "d", AzureAPIVersion: "2024-10-21"}
	reg := &Registry{models: map[string]*Model{m.Name: m}, aliases: map[string]string{}}
	reg.rebuildSorted()
	h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.PIIEngine = pii.NewEngine(piiTestSecret, propertyDetectors(t))

	body := marshalString(obj{"model": "s-model", "stream": true, "messages": []any{userMsg(content)}})
	if path == "/v1/completions" {
		body = marshalString(obj{"model": "s-model", "stream": true, "prompt": content})
	}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := testApp(t, h).Test(req, testTimeout)
	if err != nil {
		t.Fatalf("app.Test: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			payloads = append(payloads, data)
		}
	}
	return payloads, string(out), replaced
}

// merge folds one chunk into what a client has assembled: text fields are
// joined, identifiers kept, list elements matched by their index.
func merge(into, from any, key string) any {
	switch v := from.(type) {
	case nil:
		return into
	case string:
		old, _ := into.(string)
		switch key {
		case "role", "type", "id", "name", "object", "finish_reason", "service_tier", "system_fingerprint", "obfuscation":
			if v == "" {
				return into
			}
			return v
		}
		if old+v == "" {
			return into
		}
		return old + v
	case map[string]any:
		m, _ := into.(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		for k, e := range v {
			if merged := merge(m[k], e, k); merged != nil {
				m[k] = merged
			}
		}
		if len(m) == 0 {
			return into
		}
		return m
	case []any:
		list, _ := into.([]any)
		for _, e := range v {
			element, isObject := e.(map[string]any)
			if isObject {
				if idx, has := element["index"]; has {
					found := false
					for i, old := range list {
						if o, ok := old.(map[string]any); ok && o["index"] == idx {
							list[i], found = merge(old, e, key), true
							break
						}
					}
					if !found {
						list = append(list, merge(nil, e, key))
					}
					continue
				}
			}
			list = append(list, e)
		}
		if len(list) == 0 {
			return into
		}
		return list
	}
	return from
}

// assemble merges the payloads of a stream and reports whether it ended with
// [DONE] and without an error.
func assemble(t *testing.T, payloads []string) (map[string]any, bool) {
	t.Helper()
	var out any
	done := false
	for _, p := range payloads {
		if p == "[DONE]" {
			done = true
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(p), &chunk); err != nil {
			t.Fatalf("event is not JSON: %v: %q", err, p)
		}
		if chunk["error"] != nil {
			return nil, false
		}
		// The proxy names the model itself and ids of translated streams are
		// made up per request.
		delete(chunk, "model")
		delete(chunk, "created")
		delete(chunk, "id")
		out = merge(out, chunk, "")
	}
	m, _ := out.(map[string]any)
	return m, done
}

func chunkOf(choices string, extra ...string) string {
	s := `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"up","choices":` + choices
	for _, e := range extra {
		s += "," + e
	}
	return s + "}"
}

func delta(d string) string {
	return chunkOf(`[{"index":0,"delta":` + d + `,"finish_reason":null}]`)
}

func finish(reason string) string {
	return chunkOf(`[{"index":0,"delta":{},"finish_reason":"` + reason + `"}]`)
}

type streamShape struct {
	name     string
	provider string
	path     string
	events   []string
}

func toolHeader(i int, id, name string) string {
	return fmt.Sprintf(`{"tool_calls":[{"index":%d,"id":%q,"type":"function","function":{"name":%q,"arguments":""}}]}`, i, id, name)
}

func toolArgs(i int, args string) string {
	b, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf(`{"tool_calls":[{"index":%d,"function":{"arguments":%s}}]}`, i, b)
}

var streamShapes = []streamShape{
	{name: "openai text with usage chunk", provider: "openai", events: []string{
		chunkOf(`[{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}]`, `"service_tier":"default"`, `"system_fingerprint":"fp_1"`, `"obfuscation":"abc"`, `"usage":null`),
		delta(`{"content":"Mail an §0§"}`), delta(`{"content":"§1§"}`), delta(`{"content":"§2§ senden. P"}`),
		finish("stop"),
		chunkOf(`[]`, `"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7,"prompt_tokens_details":{"cached_tokens":1}}`),
		"[DONE]",
	}},
	{name: "openai logprobs", provider: "openai", events: []string{
		chunkOf(`[{"index":0,"delta":{"content":"Hallo"},"logprobs":{"content":[{"token":"Hallo","logprob":-0.1,"bytes":[72],"top_logprobs":[]}],"refusal":null},"finish_reason":null}]`),
		finish("stop"), "[DONE]",
	}},
	{name: "openai parallel tool calls", provider: "openai", events: []string{
		delta(`{"role":"assistant","content":null}`),
		delta(toolHeader(0, "call_a", "send")), delta(toolArgs(0, `{"to":"`)), delta(toolArgs(0, `§0§§1§`)), delta(toolArgs(0, `§2§"}`)),
		delta(toolHeader(1, "call_b", "log")), delta(toolArgs(1, `{"m":"§0§`)), delta(toolArgs(1, `§1§§2§"}`)),
		finish("tool_calls"), "[DONE]",
	}},
	{name: "openai text then tool call", provider: "openai", events: []string{
		delta(`{"role":"assistant","content":"Ich sende an §0§"}`), delta(`{"content":"§1§§2§."}`),
		delta(toolHeader(0, "call_a", "send")), delta(toolArgs(0, `{}`)), finish("tool_calls"), "[DONE]",
	}},
	{name: "openai refusal", provider: "openai", events: []string{
		delta(`{"role":"assistant","content":null,"refusal":""}`), delta(`{"refusal":"Nicht an §0§"}`), delta(`{"refusal":"§1§§2§"}`), finish("stop"), "[DONE]",
	}},
	{name: "openai several choices", provider: "openai", events: []string{
		chunkOf(`[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null},{"index":1,"delta":{"role":"assistant","content":""},"finish_reason":null}]`),
		chunkOf(`[{"index":1,"delta":{"content":"B §0§"},"finish_reason":null}]`),
		chunkOf(`[{"index":0,"delta":{"content":"A §0§§1§"},"finish_reason":null},{"index":1,"delta":{"content":"§1§"},"finish_reason":null}]`),
		chunkOf(`[{"index":0,"delta":{"content":"§2§"},"finish_reason":"length"}]`),
		chunkOf(`[{"index":1,"delta":{"content":"§2§"},"finish_reason":null}]`),
		chunkOf(`[{"index":1,"delta":{},"finish_reason":"content_filter"}]`),
		"[DONE]",
	}},
	{name: "openai keep-alive and empty delta", provider: "openai", events: []string{
		": keep-alive", delta(`{}`), delta(`{"content":null}`), delta(`{"content":""}`), delta(`{"content":"§0§"}`), ": keep-alive", delta(`{"content":"§1§§2§"}`), finish("stop"), "[DONE]",
	}},
	{name: "vllm reasoning content", provider: "vllm", events: []string{
		delta(`{"role":"assistant","content":""}`),
		delta(`{"reasoning_content":"Der Nutzer nennt §0§"}`), delta(`{"reasoning_content":"§1§§2§ PII","content":null}`),
		delta(`{"content":"Ok §0§"}`), delta(`{"content":"§1§§2§"}`),
		chunkOf(`[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop","stop_reason":null}]`, `"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}`),
		"[DONE]",
	}},
	{name: "vllm reasoning field and continuous usage", provider: "vllm", events: []string{
		chunkOf(`[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]`, `"usage":{"prompt_tokens":3,"completion_tokens":0,"total_tokens":3}`, `"prompt_token_ids":null`),
		chunkOf(`[{"index":0,"delta":{"reasoning":"§0§"},"finish_reason":null,"token_ids":null}]`, `"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}`),
		chunkOf(`[{"index":0,"delta":{"reasoning":"§1§§2§"},"finish_reason":null}]`, `"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}`),
		chunkOf(`[{"index":0,"delta":{"tool_calls":[{"id":"chatcmpl-tool-ab12","type":"function","index":0,"function":{"name":"send"}}]},"finish_reason":null}]`),
		delta(toolArgs(0, `{"to":"§0§§1§§2§"}`)),
		chunkOf(`[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":""}}]},"finish_reason":"tool_calls","stop_reason":null}]`),
		chunkOf(`[]`, `"usage":{"prompt_tokens":3,"completion_tokens":9,"total_tokens":12}`), "[DONE]",
	}},
	{name: "vllm completions", provider: "vllm", path: "/v1/completions", events: []string{
		`{"id":"cmpl-1","object":"text_completion","created":1,"model":"up","choices":[{"index":0,"text":"x §0§","logprobs":null,"finish_reason":null}]}`,
		`{"id":"cmpl-1","object":"text_completion","created":1,"model":"up","choices":[{"index":0,"text":"§1§§2§ P","logprobs":null,"finish_reason":"stop","stop_reason":null}]}`,
		"[DONE]",
	}},
	{name: "azure content filter results", provider: "azure", events: []string{
		`{"choices":[],"created":0,"id":"","model":"","object":"","prompt_filter_results":[{"prompt_index":0,"content_filter_results":{"hate":{"filtered":false,"severity":"safe"}}}]}`,
		chunkOf(`[{"content_filter_results":{},"delta":{"content":"","role":"assistant"},"finish_reason":null,"index":0,"logprobs":null}]`, `"system_fingerprint":"fp_az"`),
		chunkOf(`[{"content_filter_results":{"hate":{"filtered":false,"severity":"safe"}},"delta":{"content":"§0§§1§"},"finish_reason":null,"index":0}]`),
		chunkOf(`[{"content_filter_results":{"hate":{"filtered":false,"severity":"safe"}},"delta":{"content":"§2§"},"finish_reason":null,"index":0}]`),
		chunkOf(`[{"content_filter_results":{},"delta":{},"finish_reason":"stop","index":0}]`),
		"[DONE]",
	}},
	{name: "azure annotations after the finish", provider: "azure", events: []string{
		delta(`{"role":"assistant","content":"§0§§1§§2§"}`), finish("stop"),
		chunkOf(`[{"index":0,"delta":{},"finish_reason":null,"content_filter_results":{"hate":{"filtered":false,"severity":"safe"}},"content_filter_offsets":{"check_offset":1,"start_offset":0,"end_offset":9}}]`),
		"[DONE]",
	}},
	{name: "mistral text", provider: "custom", events: []string{
		delta(`{"role":"assistant","content":""}`), delta(`{"content":"§0§§1§§2§"}`),
		chunkOf(`[{"index":0,"delta":{"content":""},"finish_reason":"stop"}]`, `"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}`), "[DONE]",
	}},
	{name: "mistral tool call in one chunk", provider: "custom", events: []string{
		delta(`{"role":"assistant","content":""}`),
		chunkOf(`[{"index":0,"delta":{"tool_calls":[{"id":"D681PevKs","type":"function","function":{"name":"send","arguments":"{\"to\": \"§0§§1§§2§\"}"},"index":0}]},"finish_reason":"tool_calls"}]`, `"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}`),
		"[DONE]",
	}},
	{name: "anthropic text", provider: "anthropic", events: []string{
		"event: message_start",
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[],"stop_reason":null,"usage":{"input_tokens":3,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"ping"}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Mail §0§"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"§1§§2§ P"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	}},
	{name: "anthropic text and tool use", provider: "anthropic", events: []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[],"usage":{"input_tokens":3,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Ich sende an §0§§1§§2§."}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"send","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"to\": \"§0§"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"§1§§2§\"}"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	}},
	{name: "anthropic tool use without input", provider: "anthropic", events: []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude","content":[],"usage":{"input_tokens":3,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"now","input":{}}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
		`{"type":"message_stop"}`,
	}},
}

// checkShape streams a shape with and without a replaced value and returns why
// the two differ.
func checkShape(t *testing.T, s streamShape) string {
	t.Helper()
	path := s.path
	if path == "" {
		path = "/v1/chat/completions"
	}
	plain, plainRaw, _ := streamThrough(t, s.provider, path, "Hallo zusammen", s.events)
	// Without a replaced value the request holds nothing to restore, so the
	// upstream writes the value itself.
	want, wantDone := assemble(t, plain)
	if !wantDone {
		return "the unfiltered stream did not complete: " + plainRaw
	}
	masked, raw, replaced := streamThrough(t, s.provider, path, "Mail "+streamMail, s.events)
	got, done := assemble(t, masked)
	if !done {
		return "stream was cut off:\n" + raw
	}
	if !*replaced {
		return "the value was not replaced, the comparison proves nothing"
	}
	if strings.Contains(raw, "PII_EM_") {
		return "a pseudonym reached the client:\n" + raw
	}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		return fmt.Sprintf("differs\n got %s\nwant %s", g, w)
	}
	return ""
}

func TestChatStream_ProviderShapes(t *testing.T) {
	t.Parallel()
	for _, s := range streamShapes {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			if why := checkShape(t, s); why != "" {
				t.Error(why)
			}
		})
	}
}

// TestChatStream_RandomChunking streams an answer and tool arguments cut at
// random places.
func TestChatStream_RandomChunking(t *testing.T) {
	t.Parallel()
	seed := uint64(propertyEnv(t, "PII_PROPERTY_SEED", 20261224))
	r := rand.New(rand.NewPCG(seed, 3))
	cut := func(s string) []string {
		var out []string
		runes := []rune(s)
		for from := 0; from < len(runes); {
			to := min(len(runes), from+1+r.IntN(12))
			out = append(out, string(runes[from:to]))
			from = to
		}
		return out
	}
	for round := range propertyEnv(t, "PII_PROPERTY_STREAM_ROUNDS", 25) {
		// The value itself stands for the echo, so that the fragments can cut
		// the pseudonym anywhere.
		events := []string{delta(`{"role":"assistant","content":""}`)}
		for _, f := range cut("Schreib an " + echoed + " oder " + echoed + ". PII P " + echoed) {
			events = append(events, delta(`{"content":`+marshalString(f)+`}`))
		}
		events = append(events, delta(toolHeader(0, "call_a", "send")))
		for _, f := range cut(`{"to":"` + echoed + `","cc":["` + echoed + `"]}`) {
			events = append(events, delta(toolArgs(0, f)))
		}
		events = append(events, finish("tool_calls"), "[DONE]")
		if why := checkEcho(t, events); why != "" {
			t.Fatalf("seed=%d round=%d: %s", seed, round, why)
		}
	}
}

// checkEcho cuts the pseudonym itself: fragments of the placeholder are
// replaced by fragments of the pseudonym.
func checkEcho(t *testing.T, events []string) string {
	t.Helper()
	return checkShape(t, streamShape{provider: "openai", events: spreadEcho(events)})
}

// spreadEcho turns a placeholder that was cut across events back into thirds of
// the value.
func spreadEcho(events []string) []string {
	out := make([]string, len(events))
	part := 0
	thirds := []string{"§0§", "§1§", "§2§"}
	for i, e := range events {
		var b strings.Builder
		for _, c := range e {
			// The placeholder is three characters: § V §.
			switch {
			case c == '§' && part == 0:
				b.WriteString(thirds[0])
				part = 1
			case c == 'V' && part == 1:
				b.WriteString(thirds[1])
				part = 2
			case c == '§' && part == 2:
				b.WriteString(thirds[2])
				part = 0
			default:
				b.WriteRune(c)
			}
		}
		out[i] = b.String()
	}
	return out
}

func TestStream_BreakerOutcome(t *testing.T) {
	t.Parallel()

	chatStart := []string{delta(`{"role":"assistant","content":"halb"}`)}
	msgStart := []string{
		`{"type":"message_start","message":{"id":"m","content":[],"usage":{"input_tokens":1,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
	}
	respStart := []string{`{"type":"response.created","response":{"id":"r"}}`}
	endpoints := []struct {
		name, path, provider, body string
		start                      []string
		errorEvent, refused        string
	}{
		{"chat", "/v1/chat/completions", "openai", `{"model":"s-model","stream":true,"messages":[{"role":"user","content":"Mail ` + streamMail + `"}]}`,
			chatStart, `{"error":{"message":"overloaded"}}`, `[1]`},
		{"messages", "/v1/messages", "anthropic", `{"model":"s-model","stream":true,"max_tokens":5,"messages":[{"role":"user","content":"Mail ` + streamMail + `"}]}`,
			msgStart, `{"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"audio_delta","data":"x"}}`},
		{"responses", "/v1/responses", "openai", `{"model":"s-model","stream":true,"input":"Mail ` + streamMail + `"}`,
			respStart, `{"type":"error","message":"overloaded"}`, `{"type":"response.audio.delta","output_index":0,"delta":"x"}`},
	}
	endings := []struct {
		name string
		want circuitbreaker.State
	}{
		{"error event", circuitbreaker.Open},
		{"no end", circuitbreaker.Open},
		{"read error", circuitbreaker.Open},
		{"refused by the filter", circuitbreaker.Closed},
	}
	for _, ep := range endpoints {
		for _, end := range endings {
			t.Run(ep.name+"/"+end.name, func(t *testing.T) {
				t.Parallel()
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", "text/event-stream")
					for _, e := range ep.start {
						writeUpstream(t, w, "data: %s\n\n", e)
					}
					switch end.name {
					case "error event":
						writeUpstream(t, w, "data: %s\n\n", ep.errorEvent)
					case "refused by the filter":
						writeUpstream(t, w, "data: %s\n\n", ep.refused)
					case "read error":
						if err := http.NewResponseController(w).Flush(); err != nil {
							t.Errorf("flush: %v", err)
						}
						panic(http.ErrAbortHandler)
					}
				}))
				t.Cleanup(upstream.Close)
				m := &Model{Name: "s-model", Provider: ep.provider, BaseURL: upstream.URL, APIKey: "k"}
				reg := &Registry{models: map[string]*Model{m.Name: m}, aliases: map[string]string{}}
				reg.rebuildSorted()
				h := NewProxyHandler(reg, slog.New(slog.NewTextHandler(io.Discard, nil)))
				h.PIIEngine = newTestPIIEngine(t)
				h.CircuitBreakers = newTestCircuitBreakers(1)

				req := httptest.NewRequest(http.MethodPost, ep.path, strings.NewReader(ep.body))
				req.Header.Set("Content-Type", "application/json")
				resp, err := testApp(t, h).Test(req, testTimeout)
				if err != nil {
					t.Fatalf("app.Test: %v", err)
				}
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatalf("read: %v", err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d: %s", resp.StatusCode, body)
				}
				if got := h.CircuitBreakers.Get("s-model").CurrentState(); got != end.want {
					t.Errorf("breaker = %v, want %v; client read %q", got, end.want, body)
				}
			})
		}
	}
}

// writeUpstream writes one piece of a fake upstream stream. A failed write is
// only logged: the client may have closed the connection, and the assertions
// judge what arrived.
func writeUpstream(t *testing.T, w io.Writer, format string, args ...any) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		t.Logf("write upstream stream: %v", err)
	}
}
