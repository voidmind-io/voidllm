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

func mixedModel(name string, maxRetries int, deps ...config.DeploymentConfig) config.ModelConfig {
	return config.ModelConfig{Name: name, Provider: "openai", Strategy: "priority", MaxRetries: maxRetries, Deployments: deps}
}

func TestUnsupportedEndpoint_RouterFiltersBeforeRetryLimit(t *testing.T) {
	t.Parallel()

	// The incompatible deployment is ranked first and MaxRetries 1 allows only
	// two attempts. Without filtering before the router it would take one of
	// the two slots and the third (compatible) deployment would be unreachable.
	anth := jsonUpstream(t, http.StatusOK, `{}`)
	oai1 := jsonUpstream(t, http.StatusInternalServerError, `{"error":"boom"}`)
	oai2 := jsonUpstream(t, http.StatusOK, `{"data":[{"embedding":[0.1]}]}`)
	m := mixedModel("mixed", 1,
		config.DeploymentConfig{Name: "anth", Provider: "anthropic", BaseURL: anth.srv.URL, APIKey: upstreamSecret, Priority: 1},
		config.DeploymentConfig{Name: "oai1", Provider: "openai", BaseURL: oai1.srv.URL, APIKey: upstreamSecret, Priority: 2},
		config.DeploymentConfig{Name: "oai2", Provider: "openai", BaseURL: oai2.srv.URL, APIKey: upstreamSecret, Priority: 3},
	)
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{m}, useRouter: true})

	status, body := env.post(t, "/v1/embeddings", `{"model":"mixed","input":"x"}`)
	if status != http.StatusOK || !strings.Contains(body, "embedding") {
		t.Fatalf("status %d body %s, want 200 from the third deployment", status, body)
	}
	if anth.hits.Load() != 0 || oai1.hits.Load() != 1 || oai2.hits.Load() != 1 {
		t.Errorf("hits anth/oai1/oai2 = %d/%d/%d, want 0/1/1", anth.hits.Load(), oai1.hits.Load(), oai2.hits.Load())
	}
}

func TestUnsupportedEndpoint_CompatibleRetryableErrorNotReplaced(t *testing.T) {
	t.Parallel()

	// The only compatible deployment answers 503: that real error reaches the
	// client, not a 400 from the incompatible deployment.
	anth := jsonUpstream(t, http.StatusOK, `{}`)
	oai := jsonUpstream(t, http.StatusServiceUnavailable, `{"error":"compatible down"}`)
	m := mixedModel("mixed", 0,
		config.DeploymentConfig{Name: "oai", Provider: "openai", BaseURL: oai.srv.URL, APIKey: upstreamSecret, Priority: 1},
		config.DeploymentConfig{Name: "anth", Provider: "anthropic", BaseURL: anth.srv.URL, APIKey: upstreamSecret, Priority: 2},
	)
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{m}, useRouter: true})

	status, body := env.post(t, "/v1/embeddings", `{"model":"mixed","input":"x"}`)
	if status != http.StatusServiceUnavailable || !strings.Contains(body, "compatible down") {
		t.Fatalf("status %d body %s, want the compatible deployment's 503", status, body)
	}
	if anth.hits.Load() != 0 {
		t.Errorf("anthropic hits = %d, want 0", anth.hits.Load())
	}
}

func TestUnsupportedEndpoint_AllDeploymentsIncompatible(t *testing.T) {
	t.Parallel()

	a := jsonUpstream(t, http.StatusOK, `{}`)
	g := jsonUpstream(t, http.StatusOK, `{}`)
	m := mixedModel("mixed", 0,
		config.DeploymentConfig{Name: "a", Provider: "anthropic", BaseURL: a.srv.URL, APIKey: upstreamSecret},
		config.DeploymentConfig{Name: "g", Provider: "gemini", BaseURL: g.srv.URL, APIKey: upstreamSecret},
	)
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{m}, useRouter: true})
	status, body := env.post(t, "/v1/embeddings", `{"model":"mixed","input":"x"}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "endpoint not supported for this model") {
		t.Fatalf("status %d body %s, want 400", status, body)
	}
}

func TestUnsupportedEndpoint_ThreeHopChain(t *testing.T) {
	t.Parallel()

	// primary (openai, 500) -> skipped (anthropic) -> good (openai). The skip
	// consumes no depth (FallbackMaxDepth 2 would otherwise be spent) and the
	// real 500 of the primary is never replaced by a 400.
	primary := jsonUpstream(t, http.StatusInternalServerError, `{"error":"primary down"}`)
	skipped := jsonUpstream(t, http.StatusOK, `{}`)
	good := jsonUpstream(t, http.StatusOK, `{"data":[{"embedding":[0.2]}]}`)
	pm := oaiModel("primary", "openai", primary.srv.URL)
	pm.Fallback = "skipped"
	sm := oaiModel("skipped", "anthropic", skipped.srv.URL)
	sm.Fallback = "good"
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{pm, sm, oaiModel("good", "openai", good.srv.URL)}, fallbackDepth: 1})

	status, body := env.post(t, "/v1/embeddings", `{"model":"primary","input":"x"}`)
	if status != http.StatusOK || !strings.Contains(body, "embedding") {
		t.Fatalf("status %d body %s, want 200 from the third hop", status, body)
	}
	if skipped.hits.Load() != 0 || good.hits.Load() != 1 {
		t.Errorf("skipped/good hits = %d/%d, want 0/1", skipped.hits.Load(), good.hits.Load())
	}

	// Without a capable target the primary's real error survives.
	primary2 := jsonUpstream(t, http.StatusInternalServerError, `{"error":"primary down"}`)
	skipped2 := jsonUpstream(t, http.StatusOK, `{}`)
	pm2 := oaiModel("primary", "openai", primary2.srv.URL)
	pm2.Fallback = "skipped"
	env2 := newNHEnv(t, nhOpts{models: []config.ModelConfig{pm2, oaiModel("skipped", "anthropic", skipped2.srv.URL)}, fallbackDepth: 3})
	status, body = env2.post(t, "/v1/embeddings", `{"model":"primary","input":"x"}`)
	if status != http.StatusInternalServerError || !strings.Contains(body, "primary down") {
		t.Fatalf("status %d body %s, want the primary's 500", status, body)
	}
	if skipped2.hits.Load() != 0 {
		t.Errorf("skipped hits = %d, want 0", skipped2.hits.Load())
	}
}

func TestUnsupportedEndpoint_NativePrimaryIncompatibleFallbackServes(t *testing.T) {
	t.Parallel()

	prim := jsonUpstream(t, http.StatusOK, `{"should":"never"}`)
	good := jsonUpstream(t, http.StatusOK, messagesJSON(3, 4))
	pm := oaiModel("primary", "vllm", prim.srv.URL)
	pm.Fallback = "fb"
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{pm, oaiModel("fb", "anthropic", good.srv.URL)}, fallbackDepth: 1})

	status, body := env.post(t, "/v1/messages", messagesBody("primary", false))
	if status != http.StatusOK {
		t.Fatalf("status %d body %s, want 200 from the compatible fallback", status, body)
	}
	if prim.hits.Load() != 0 || good.hits.Load() != 1 {
		t.Errorf("primary/fallback hits = %d/%d, want 0/1", prim.hits.Load(), good.hits.Load())
	}

	// With no depth for a hop the early 400 stays.
	env2 := newNHEnv(t, nhOpts{models: []config.ModelConfig{pm, oaiModel("fb", "anthropic", good.srv.URL)}, fallbackDepth: 0})
	status, _ = env2.post(t, "/v1/messages", messagesBody("primary", false))
	if status != http.StatusBadRequest {
		t.Errorf("status %d, want 400 when no fallback hop is allowed", status)
	}
}

func TestUnsupportedEndpoint_RoundRobinNotSkewedByMixedTraffic(t *testing.T) {
	t.Parallel()

	// Two embedding-capable deployments and one chat-only deployment. With one
	// shared counter, alternating chat/embedding requests would pin the
	// embedding requests to a single capable deployment.
	oai1 := jsonUpstream(t, http.StatusOK, `{"data":[{"embedding":[0.1]}],"choices":[]}`)
	oai2 := jsonUpstream(t, http.StatusOK, `{"data":[{"embedding":[0.1]}],"choices":[]}`)
	anth := jsonUpstream(t, http.StatusOK, `{"id":"m","type":"message","content":[{"type":"text","text":"x"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	m := config.ModelConfig{Name: "rr", Provider: "openai", Strategy: "round-robin", Deployments: []config.DeploymentConfig{
		{Name: "oai1", Provider: "openai", BaseURL: oai1.srv.URL, APIKey: upstreamSecret},
		{Name: "anth", Provider: "anthropic", BaseURL: anth.srv.URL, APIKey: upstreamSecret},
		{Name: "oai2", Provider: "openai", BaseURL: oai2.srv.URL, APIKey: upstreamSecret},
	}}
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{m}, useRouter: true})

	const rounds = 6
	for i := 0; i < rounds; i++ {
		env.post(t, "/v1/chat/completions", `{"model":"rr","messages":[{"role":"user","content":"hi"}]}`)
		if status, body := env.post(t, "/v1/embeddings", `{"model":"rr","input":"x"}`); status != http.StatusOK {
			t.Fatalf("embeddings #%d: status %d body %s", i, status, body)
		}
	}
	if oai1.hits.Load() == 0 || oai2.hits.Load() == 0 {
		t.Errorf("embedding hits oai1/oai2 = %d/%d, want both deployments used", oai1.hits.Load(), oai2.hits.Load())
	}
}
