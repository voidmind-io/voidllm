package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

const foreignPseudonym = "PII_EM_0123456789abcdef01234567"

// addFallback makes the rig's primary model fall back to a second Anthropic
// model that does not anonymize and is served by handler.
func addFallback(t *testing.T, rig *nativeRig, provider string, handler http.Handler) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	no := false
	rig.h.Registry.models["native-model"].FallbackModelName = "fb-model"
	rig.h.Registry.models["fb-model"] = &Model{
		Name: "fb-model", Provider: provider, BaseURL: srv.URL, APIKey: "k", PIIFilter: &no,
	}
	rig.h.Registry.rebuildSorted()
	rig.h.FallbackMaxDepth = 1
}

// TestNativePII_FallbackWithoutAnonymizationIsNotRestored checks that the hop
// that answered decides on restoration: the fallback received the original, so
// its response is passed on as is, even when it holds text shaped like a
// pseudonym.
func TestNativePII_FallbackWithoutAnonymizationIsNotRestored(t *testing.T) {
	t.Parallel()
	var primary, fallback upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primary.record(r)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)
	addFallback(t, rig, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallback.record(r)
		if strings.Contains(r.Header.Get("Accept"), "event-stream") || strings.Contains(fallback.lastBody(), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			sseWrite(w, "message_start", `{"type":"message_start","message":{"id":"m","content":[],"usage":{"input_tokens":2,"output_tokens":1}}}`)
			sseWrite(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"literal `+foreignPseudonym+`"}}`)
			sseWrite(w, "message_stop", `{"type":"message_stop"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"literal `+foreignPseudonym+`"}],"usage":{"input_tokens":2,"output_tokens":1}}`)
	}))

	for _, stream := range []bool{false, true} {
		status, _, body := rig.do(t, http.MethodPost, "/v1/messages", nativePIIMessagesBody(stream), map[string]string{"x-api-key": rig.key})
		if status != http.StatusOK || !strings.Contains(body, "literal "+foreignPseudonym) {
			t.Errorf("stream=%t: status = %d, body = %s", stream, status, body)
		}
		if strings.Contains(body, "withheld") {
			t.Errorf("stream=%t: false PII abort: %s", stream, body)
		}
	}
	if got := primary.lastBody(); strings.Contains(got, piiTestEmail) {
		t.Errorf("anonymizing primary received the original: %s", got)
	}
	if got := fallback.lastBody(); !strings.Contains(got, piiTestEmail) {
		t.Errorf("non-anonymizing fallback must receive the original: %s", got)
	}
}

func TestNativePII_CompactionIsRejectedWithClearMessage(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { spy.record(r) }))
	rig.h.PIIEngine = newTestPIIEngine(t)
	status, _, body := rig.do(t, http.MethodPost, "/v1/messages",
		`{"model":"native-model","messages":[{"role":"user","content":"hi"}],"context_management":{"edits":[{"type":"compact_20260112"}]}}`,
		map[string]string{"x-api-key": rig.key})
	if status != http.StatusUnprocessableEntity || !strings.Contains(body, "context compaction is not supported while PII anonymization is active") {
		t.Errorf("status = %d, body = %s", status, body)
	}
	if spy.calls.Load() != 0 {
		t.Errorf("upstream was contacted")
	}
}

func TestNativePII_ResponsesItemShapes(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		spy.record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)
	args := `{\"to\":\"` + `\\u0061lice@example.com` + `\"}`
	body := `{"model":"native-model","input":[` +
		`{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"from ` + piiTestEmail + `"}]},` +
		`{"type":"custom_tool_call","call_id":"c2","name":"apply_patch","input":"add ` + piiTestEmail + `"},` +
		`{"type":"custom_tool_call_output","call_id":"c2","output":"done ` + piiTestEmail + `"},` +
		`{"type":"function_call","call_id":"c3","name":"send","arguments":"` + args + `"}]}`
	status, _, resp := rig.do(t, http.MethodPost, "/v1/responses", body, map[string]string{"Authorization": "Bearer " + rig.key})
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, resp)
	}
	got := spy.lastBody()
	if strings.Contains(got, piiTestEmail) || strings.Contains(strings.ToLower(got), "alice@example") || strings.Contains(got, "0061lice") {
		t.Errorf("upstream received an original: %s", got)
	}
	if strings.Count(got, "PII_EM_") != 4 || !jsonx.Valid([]byte(got)) {
		t.Errorf("want 4 pseudonyms in valid JSON: %s", got)
	}
}

// TestNativePII_ResponsesTerminalKinds checks that response.failed and
// response.incomplete pass through the restorer as terminal events, restored and
// with the right usage status.
func TestNativePII_ResponsesTerminalKinds(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"failed", "incomplete"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var spy upstreamSpy
			rig := newNativeRig(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p := pseudonymIn(t, spy.record(r))
				w.Header().Set("Content-Type", "text/event-stream")
				sseWrite(w, "response.created", `{"type":"response.created","response":{"id":"r","output":[]}}`)
				sseWrite(w, "response."+kind, `{"type":"response.`+kind+`","response":{"id":"r","error":{"message":"bad `+p+`"},"usage":{"input_tokens":4,"output_tokens":2}}}`)
			}))
			rig.h.PIIEngine = newTestPIIEngine(t)
			_, _, body := rig.do(t, http.MethodPost, "/v1/responses",
				`{"model":"native-model","stream":true,"input":"Write to `+piiTestEmail+`"}`,
				map[string]string{"Authorization": "Bearer " + rig.key})
			if strings.Contains(body, "PII_") || !strings.Contains(body, "bad "+piiTestEmail) || strings.Contains(body, "withheld") {
				t.Errorf("body = %s", body)
			}
			rows := rig.rows(t)
			if len(rows) != 1 || rows[0].status != http.StatusBadGateway || rows[0].prompt != 4 {
				t.Errorf("usage rows = %+v", rows)
			}
		})
	}
}

// TestNativePII_StreamWithoutTrailingBlankLine checks that the last event of a
// stream that ends without its blank separator is still delivered, and that the
// stream is classified by it.
func TestNativePII_StreamWithoutTrailingBlankLine(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "anthropic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := pseudonymIn(t, spy.record(r))
		w.Header().Set("Content-Type", "text/event-stream")
		sseWrite(w, "message_start", `{"type":"message_start","message":{"id":"m","content":[],"usage":{"input_tokens":3,"output_tokens":1}}}`)
		sseWrite(w, "content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"mail `+p+`"}}`)
		sseWrite(w, "content_block_stop", `{"type":"content_block_stop","index":0}`)
		// The terminal event ends without a blank line.
		_, _ = fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n")
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)
	_, _, body := rig.do(t, http.MethodPost, "/v1/messages", nativePIIMessagesBody(true), map[string]string{"x-api-key": rig.key})
	if !strings.Contains(body, "mail "+piiTestEmail) || !strings.HasSuffix(body, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n") {
		t.Errorf("last event not delivered: %q", body)
	}
	if strings.Contains(body, "withheld") || strings.Contains(body, "stream aborted") {
		t.Errorf("stream wrongly aborted: %q", body)
	}
	if rows := rig.rows(t); len(rows) != 1 || rows[0].status != http.StatusOK {
		t.Errorf("usage rows = %+v", rows)
	}
}

func TestNativePII_PromptTemplateIsRejected(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { spy.record(r) }))
	rig.h.PIIEngine = newTestPIIEngine(t)
	status, _, body := rig.do(t, http.MethodPost, "/v1/responses",
		`{"model":"native-model","input":"hi","prompt":{"id":"pmpt_1","variables":{"f":{"type":"input_file","file_data":"data:application/pdf;base64,AAAA"}}}}`,
		map[string]string{"Authorization": "Bearer " + rig.key})
	if status != http.StatusUnprocessableEntity || spy.calls.Load() != 0 {
		t.Errorf("status = %d, upstream calls = %d, body = %s", status, spy.calls.Load(), body)
	}
}

func TestNativePII_UppercasePseudonymAndLogprobs(t *testing.T) {
	t.Parallel()
	var spy upstreamSpy
	rig := newNativeRig(t, "openai", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := pseudonymIn(t, spy.record(r))
		up := p[:7] + strings.ToUpper(p[7:])
		w.Header().Set("Content-Type", "text/event-stream")
		sseWrite(w, "response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":1,"item_id":"i","output_index":0,"content_index":0,"delta":"to `+up[:12]+`","logprobs":[{"token":"x"}]}`)
		sseWrite(w, "response.output_text.delta", `{"type":"response.output_text.delta","sequence_number":2,"item_id":"i","output_index":0,"content_index":0,"delta":"`+up[12:]+`","logprobs":[{"token":"y"}]}`)
		sseWrite(w, "response.completed", `{"type":"response.completed","sequence_number":3,"response":{"output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`)
	}))
	rig.h.PIIEngine = newTestPIIEngine(t)
	_, _, body := rig.do(t, http.MethodPost, "/v1/responses",
		`{"model":"native-model","stream":true,"input":"Write to `+piiTestEmail+`"}`,
		map[string]string{"Authorization": "Bearer " + rig.key})
	if strings.Contains(strings.ToUpper(body), "PII_") || !strings.Contains(body, piiTestEmail) || strings.Count(body, `"logprobs":[]`) != 2 || strings.Contains(body, `"token"`) {
		t.Errorf("body = %s", body)
	}
}
