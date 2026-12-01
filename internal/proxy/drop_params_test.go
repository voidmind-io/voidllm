package proxy_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func chatBodyWithSampling(model string) string {
	return `{"model":"` + model + `","max_tokens":16,"temperature":0.7,"top_p":0.9,"messages":[{"role":"user","content":"hello"}]}`
}

func upstreamKeys(t *testing.T, body string) map[string]json.RawMessage {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("upstream body is not JSON: %v", err)
	}
	return doc
}

func TestDropParams_ChatCompletionAnthropicStripsParams(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, messagesJSON(5, 6))
	mc := anthModel("claude-drop", up.srv.URL)
	mc.DropParams = []string{"temperature", "top_p"}
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{mc}})

	status, body := env.post(t, "/v1/chat/completions", chatBodyWithSampling("claude-drop"))
	if status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	got := upstreamKeys(t, up.lastReq().Body)
	for _, k := range []string{"temperature", "top_p"} {
		if _, ok := got[k]; ok {
			t.Errorf("upstream body still contains %q", k)
		}
	}
	if _, ok := got["max_tokens"]; !ok {
		t.Error("upstream body lost max_tokens")
	}
}

func TestDropParams_EmptyListForwardsParams(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, messagesJSON(5, 6))
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{anthModel("claude-keep", up.srv.URL)}})

	status, body := env.post(t, "/v1/chat/completions", chatBodyWithSampling("claude-keep"))
	if status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	got := upstreamKeys(t, up.lastReq().Body)
	if _, ok := got["temperature"]; !ok {
		t.Error("upstream body lost temperature without drop_params")
	}
}

func TestDropParams_NativeMessagesStripsParams(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, messagesJSON(5, 6))
	mc := anthModel("claude-native", up.srv.URL)
	mc.DropParams = []string{"temperature", "top_k"}
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{mc}})

	in := strings.Replace(messagesBody("claude-native", false), `"max_tokens":16,`, `"max_tokens":16,"temperature":1,"top_k":5,`, 1)
	if status, body := env.post(t, "/v1/messages", in); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	got := upstreamKeys(t, up.lastReq().Body)
	for _, k := range []string{"temperature", "top_k"} {
		if _, ok := got[k]; ok {
			t.Errorf("upstream body still contains %q", k)
		}
	}
}

func TestDropParams_EmptyListKeepsBodyBytesIdentical(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, `{"id":"c1","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{oaiModel("plain", "openai", up.srv.URL)}})

	in := `{ "model": "plain",  "temperature": 0.7, "messages": [{"role":"user","content":"hello"}] }`
	if status, body := env.post(t, "/v1/chat/completions", in); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	if got := up.lastReq().Body; got != in {
		t.Errorf("upstream body changed:\n got %q\nwant %q", got, in)
	}
}
