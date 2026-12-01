package proxy_test

import (
	"net/http"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestDropParams_FallbackHopAppliesOnlyFallbackList(t *testing.T) {
	t.Parallel()

	primary := jsonUpstream(t, http.StatusInternalServerError, `{"error":{"message":"down"}}`)
	fb := jsonUpstream(t, http.StatusOK, `{"id":"c1","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)

	pm := oaiModel("primary", "openai", primary.srv.URL)
	pm.Fallback = "fb"
	fm := oaiModel("fb", "openai", fb.srv.URL)
	fm.DropParams = []string{"Temperature"}
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{pm, fm}, fallbackDepth: 2})

	status, body := env.post(t, "/v1/chat/completions", chatBodyWithSampling("primary"))
	if status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}

	pk := upstreamKeys(t, primary.lastReq().Body)
	if _, ok := pk["temperature"]; !ok {
		t.Error("primary hop lost temperature though primary has no drop_params")
	}
	fk := upstreamKeys(t, fb.lastReq().Body)
	if _, ok := fk["temperature"]; ok {
		t.Error("fallback hop still contains temperature")
	}
	if _, ok := fk["top_p"]; !ok {
		t.Error("fallback hop lost unlisted top_p")
	}
	if string(fk["model"]) != `"fb"` {
		t.Errorf("fallback model field = %s, want \"fb\"", fk["model"])
	}
}

func TestDropParams_ResponsesStripsParam(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, responsesJSON(3, 4))
	mc := oaiModel("resp-drop", "openai", up.srv.URL)
	mc.DropParams = []string{"temperature", "seed"}
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{mc}})

	in := `{"model":"resp-drop","input":"hi","temperature":0.2,"top_p":0.5}`
	if status, body := env.post(t, "/v1/responses", in); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	got := upstreamKeys(t, up.lastReq().Body)
	if _, ok := got["temperature"]; ok {
		t.Error("temperature still present on /v1/responses")
	}
	if _, ok := got["top_p"]; !ok {
		t.Error("top_p wrongly removed")
	}
	if _, ok := got["input"]; !ok {
		t.Error("input lost")
	}
}

func TestDropParams_ListedParamAbsentIsNoError(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, `{"id":"c1","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	mc := oaiModel("absent", "openai", up.srv.URL)
	mc.DropParams = []string{"temperature", "top_k", "seed"}
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{mc}})

	in := `{"model":"absent","messages":[{"role":"user","content":"hello"}]}`
	if status, body := env.post(t, "/v1/chat/completions", in); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	got := upstreamKeys(t, up.lastReq().Body)
	for _, k := range []string{"temperature", "top_k", "seed"} {
		if _, ok := got[k]; ok {
			t.Errorf("absent param %q was added", k)
		}
	}
	if _, ok := got["messages"]; !ok {
		t.Error("messages lost")
	}
}

// TestDropParams_MalformedBodyUnchanged verifies a configured drop list does
// not alter how invalid or non-object bodies are handled: status and the bytes
// reaching the upstream (if any) match a model without drop_params.
func TestDropParams_MalformedBodyUnchanged(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
	}{
		{"invalid json", `not-json`},
		{"truncated object", `{"model":"m","temperature":`},
		{"array", `[1,2,3]`},
		{"string", `"hello"`},
		{"model only object", `{"model":"m"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			run := func(drop []string) (int, string, int) {
				up := jsonUpstream(t, http.StatusOK, `{"id":"c1","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
				mc := oaiModel("m", "openai", up.srv.URL)
				mc.DropParams = drop
				env := newNHEnv(t, nhOpts{models: []config.ModelConfig{mc}})
				status, _ := env.post(t, "/v1/chat/completions", tc.body)
				return status, up.lastReq().Body, int(up.hits.Load())
			}
			wantStatus, wantBody, wantHits := run(nil)
			gotStatus, gotBody, gotHits := run([]string{"temperature", "top_p"})
			if gotStatus != wantStatus || gotBody != wantBody || gotHits != wantHits {
				t.Errorf("with drop_params: status=%d hits=%d body=%q; without: status=%d hits=%d body=%q",
					gotStatus, gotHits, gotBody, wantStatus, wantHits, wantBody)
			}
		})
	}
}
