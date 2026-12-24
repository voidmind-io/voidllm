package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/circuitbreaker"
	"github.com/voidmind-io/voidllm/internal/pii"
)

var issuedPseudonymRe = regexp.MustCompile(`PII_[A-Z]{2}_[0-9a-f]{24}`)

// rulesPIIHandler returns a handler whose engine runs the rule and name
// detectors, in front of an external upstream at url.
func rulesPIIHandler(t *testing.T, url string) *ProxyHandler {
	t.Helper()
	rules, err := pii.NewRulesDetector(pii.RulesOptions{Checksums: true, GermanIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	names, err := pii.NewNameDetector(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := piiHandler(t, piiRegistryExternal(t, url))
	h.PIIEngine = pii.NewEngine(piiTestSecret, []pii.Detector{rules, names})
	return h
}

func postSerialized(t *testing.T, h *ProxyHandler, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := testApp(t, h).Test(req, testTimeout)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(out)
}

// TestPIIChat_SerializedToolResultAndAnswer sends a serialized tool result and
// repeats a pseudonym of a value with tabs in the answer.
func TestPIIChat_SerializedToolResultAndAnswer(t *testing.T) {
	t.Parallel()
	var received string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		received = string(b)
		var iban string
		for _, p := range issuedPseudonymRe.FindAllString(received, -1) {
			if strings.HasPrefix(p, "PII_IB_") {
				iban = p
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":"IBAN %s"},"finish_reason":"stop"}]}`, iban)
	}))
	t.Cleanup(upstream.Close)

	toolResult, err := json.Marshal(map[string]string{"notiz": "Karte:\n4111111111111111\nJens Schwarzkopf"})
	if err != nil {
		t.Fatal(err)
	}
	const iban = "DE89\t3704\t0044\t0532\t0130\t00"
	body, err := json.Marshal(map[string]any{"model": "ext-model", "messages": []any{
		map[string]any{"role": "user", "content": "IBAN: " + iban},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": string(toolResult)},
	}})
	if err != nil {
		t.Fatal(err)
	}

	status, answer := postSerialized(t, rulesPIIHandler(t, upstream.URL), string(body))
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, answer)
	}
	for _, v := range []string{"4111111111111111", "Jens Schwarzkopf", "0532"} {
		if strings.Contains(received, v) {
			t.Errorf("upstream received %q: %s", v, received)
		}
	}
	var got struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(answer), &got); err != nil {
		t.Fatalf("answer: %v: %s", err, answer)
	}
	if got.Choices[0].Message.Content != "IBAN "+iban {
		t.Errorf("content = %q", got.Choices[0].Message.Content)
	}
}

// TestPIIStream_BreakerVerdict checks what a stream the client does not get to
// see completely means for the circuit breaker: nothing when the PII filter
// ended it, a failure when the upstream did.
func TestPIIStream_BreakerVerdict(t *testing.T) {
	t.Parallel()
	const chunk = `{"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":%q},"finish_reason":null}]}`
	tests := []struct {
		name   string
		events func(pseudonym string) []string
		want   circuitbreaker.State
	}{
		{"filter: truncated pseudonym", func(p string) []string { return []string{fmt.Sprintf(chunk, p[:12]), "[DONE]"} }, circuitbreaker.Closed},
		{"filter: refused event", func(string) []string { return []string{"[1]", "[DONE]"} }, circuitbreaker.Closed},
		{"upstream: broken JSON", func(string) []string { return []string{"{broken", "[DONE]"} }, circuitbreaker.Open},
		{"no error: empty error member", func(string) []string {
			return []string{`{"id":"c","choices":[],"error":{}}`, `{"id":"c","choices":[],"error":false}`, "[DONE]"}
		}, circuitbreaker.Closed},
		{"upstream: error event", func(string) []string { return []string{`{"error":{"message":"overloaded"}}`} }, circuitbreaker.Open},
		{"upstream: no end", func(string) []string { return []string{fmt.Sprintf(chunk, "half an ans")} }, circuitbreaker.Open},
		{"trailing capital", func(string) []string { return []string{fmt.Sprintf(chunk, "use HTTP"), "[DONE]"} }, circuitbreaker.Closed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				for _, e := range tt.events(issuedPseudonymRe.FindString(string(b))) {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", e)
				}
			}))
			t.Cleanup(upstream.Close)
			h := rulesPIIHandler(t, upstream.URL)
			h.CircuitBreakers = newTestCircuitBreakers(1)

			postSerialized(t, h, `{"model":"ext-model","stream":true,"messages":[{"role":"user","content":"Mail `+piiTestEmail+`"}]}`)
			if state := h.CircuitBreakers.Get("ext-model").CurrentState(); state != tt.want {
				t.Errorf("breaker state = %v, want %v", state, tt.want)
			}
		})
	}
}

// TestPIINativeStream_AbortLeavesBreakerClosed ends a native stream with an
// event the restorer refuses.
func TestPIINativeStream_AbortLeavesBreakerClosed(t *testing.T) {
	t.Parallel()
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		sseWrite(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"audio_delta","data":"x"}}`)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.CircuitBreakers = newTestCircuitBreakers(1)

	_, _, body := rig.do(t, http.MethodPost, "/v1/messages", nativePIIMessagesBody(true), map[string]string{"x-api-key": rig.key})
	if !strings.Contains(body, "response withheld by PII policy") {
		t.Fatalf("stream was not ended by the filter: %q", body)
	}
	if state := rig.h.CircuitBreakers.Get("native-model").CurrentState(); state != circuitbreaker.Closed {
		t.Errorf("breaker state = %v, want closed", state)
	}
}

// TestPIINativeStream_BrokenJSONOpensBreaker sends a native event that is not
// JSON.
func TestPIINativeStream_BrokenJSONOpensBreaker(t *testing.T) {
	t.Parallel()
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		sseWrite(w, "content_block_delta", `{broken`)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)
	rig.h.CircuitBreakers = newTestCircuitBreakers(1)

	_, _, body := rig.do(t, http.MethodPost, "/v1/messages", nativePIIMessagesBody(true), map[string]string{"x-api-key": rig.key})
	if !strings.Contains(body, "response withheld by PII policy") {
		t.Fatalf("stream was not ended: %q", body)
	}
	if state := rig.h.CircuitBreakers.Get("native-model").CurrentState(); state != circuitbreaker.Open {
		t.Errorf("breaker state = %v, want open", state)
	}
}

// TestPIIStream_BrokenLastLineOpensBreaker ends a stream in the middle of an
// event, without the blank line that would close it.
func TestPIIStream_BrokenLastLineOpensBreaker(t *testing.T) {
	t.Parallel()
	upstreamBody := func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"type":"response.output_text.delta","outp`)
	}
	for _, tt := range []struct{ name, provider, path, body string }{
		{"messages", "anthropic", "/v1/messages", nativePIIMessagesBody(true)},
		{"responses", "openai", "/v1/responses", `{"model":"native-model","stream":true,"input":"Mail ` + piiTestEmail + `"}`},
		{"chat", "openai", "/v1/chat/completions", `{"model":"native-model","stream":true,"messages":[{"role":"user","content":"Mail ` + piiTestEmail + `"}]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rig := newNativeRig(t, tt.provider, http.HandlerFunc(upstreamBody))
			rig.h.PIIEngine = newTestPIIEngine(t)
			rig.h.CircuitBreakers = newTestCircuitBreakers(1)

			rig.do(t, http.MethodPost, tt.path, tt.body, map[string]string{"x-api-key": rig.key, "Authorization": "Bearer " + rig.key})
			if state := rig.h.CircuitBreakers.Get("native-model").CurrentState(); state != circuitbreaker.Open {
				t.Errorf("breaker state = %v, want open", state)
			}
		})
	}
}
