package proxy_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestUnsupportedEndpoint_TranslatingAdaptersReject(t *testing.T) {
	t.Parallel()

	paths := []string{"/v1/completions", "/v1/embeddings", "/v1/images/generations", "/v1/audio/transcriptions", "/v1/rerank", "/v1/score"}
	for _, prov := range []string{"anthropic", "gemini", "vertex", "bedrock"} {
		for _, path := range paths {
			t.Run(prov+path, func(t *testing.T) {
				t.Parallel()
				up := jsonUpstream(t, http.StatusOK, `{}`)
				env := newNHEnv(t, nhOpts{models: []config.ModelConfig{oaiModel("m", prov, up.srv.URL)}})
				status, body := env.post(t, path, `{"model":"m","input":"x","messages":[]}`)
				if status != http.StatusBadRequest || !strings.Contains(body, "endpoint not supported for this model") {
					t.Fatalf("status %d body %s, want 400 endpoint not supported", status, body)
				}
				if up.hits.Load() != 0 {
					t.Errorf("upstream hits = %d, want 0", up.hits.Load())
				}
			})
		}
	}
}

func TestUnsupportedEndpoint_PassthroughUnchanged(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, `{"data":[]}`)
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{oaiModel("m", "openai", up.srv.URL)}})
	status, body := env.post(t, "/v1/embeddings", `{"model":"m","input":"x"}`)
	if status != http.StatusOK {
		t.Fatalf("status %d body %s, want 200", status, body)
	}
	if up.hits.Load() != 1 {
		t.Errorf("upstream hits = %d, want 1", up.hits.Load())
	}
}

func TestUnsupportedEndpoint_FallbackToCapableModel(t *testing.T) {
	t.Parallel()

	for _, useRouter := range []bool{false, true} {
		name := "no router"
		if useRouter {
			name = "router"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ant := jsonUpstream(t, http.StatusOK, `{"should":"never be called"}`)
			oai := jsonUpstream(t, http.StatusOK, `{"data":[{"embedding":[0.1]}],"usage":{"prompt_tokens":3,"total_tokens":3}}`)
			pm := oaiModel("primary", "anthropic", ant.srv.URL)
			pm.Fallback = "fb"
			fb := oaiModel("fb", "openai", oai.srv.URL)
			env := newNHEnv(t, nhOpts{models: []config.ModelConfig{pm, fb}, fallbackDepth: 3, useRouter: useRouter})

			status, body := env.post(t, "/v1/embeddings", `{"model":"primary","input":"x"}`)
			if status != http.StatusOK || !strings.Contains(body, "embedding") {
				t.Fatalf("status %d body %s, want 200 from fallback", status, body)
			}
			if ant.hits.Load() != 0 {
				t.Errorf("anthropic hits = %d, want 0", ant.hits.Load())
			}
			if oai.hits.Load() != 1 {
				t.Errorf("fallback hits = %d, want 1", oai.hits.Load())
			}
			if got := oai.lastReq(); !strings.Contains(got.Body, `"model":"fb"`) {
				t.Errorf("fallback body model not rewritten: %s", got.Body)
			}
		})
	}
}

func TestUnsupportedEndpoint_FallbackChainAllIncapable(t *testing.T) {
	t.Parallel()

	a := jsonUpstream(t, http.StatusOK, `{}`)
	b := jsonUpstream(t, http.StatusOK, `{}`)
	pm := oaiModel("primary", "anthropic", a.srv.URL)
	pm.Fallback = "fb"
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{pm, oaiModel("fb", "gemini", b.srv.URL)}, fallbackDepth: 3})
	status, body := env.post(t, "/v1/embeddings", `{"model":"primary","input":"x"}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "endpoint not supported for this model") {
		t.Fatalf("status %d body %s, want 400", status, body)
	}
	if a.hits.Load()+b.hits.Load() != 0 {
		t.Errorf("upstreams were contacted")
	}
}
