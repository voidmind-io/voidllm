package proxy_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/pkg/crypto"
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

// TestModelFromDB_LoadBalancedModelRoutesToDeployment builds a registry entry
// from database rows through the shared helper and proves a proxied request
// reaches the deployment upstream with the model's drop list applied.
func TestModelFromDB_LoadBalancedModelRoutesToDeployment(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, `{"id":"c1","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	env := newNHEnv(t, nhOpts{useRouter: true})
	ctx := context.Background()

	strategy := "round-robin"
	m, err := env.d.CreateModel(ctx, db.CreateModelParams{
		Name: "lb", Provider: "openai", BaseURL: "http://unused.invalid/v1", Source: "api",
		Strategy: &strategy, DropParams: []string{"temperature"},
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	encKey := bytes.Repeat([]byte{7}, 32)
	dep, err := env.d.CreateDeployment(ctx, db.CreateDeploymentParams{
		ModelID: m.ID, Name: "d1", Provider: "openai", BaseURL: up.srv.URL, Weight: 1,
	})
	if err != nil {
		t.Fatalf("CreateDeployment: %v", err)
	}
	enc, err := crypto.EncryptString("dep-secret", encKey, []byte("deployment:"+dep.ID))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if _, err := env.d.UpdateDeployment(ctx, dep.ID, db.UpdateDeploymentParams{APIKeyEncrypted: &enc}); err != nil {
		t.Fatalf("UpdateDeployment: %v", err)
	}

	entry, err := proxy.ModelFromDB(ctx, env.d, encKey, m, "", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("ModelFromDB: %v", err)
	}
	if entry.Strategy != "round-robin" || len(entry.Deployments) != 1 || entry.Deployments[0].APIKey != "dep-secret" {
		t.Fatalf("entry = strategy %q, deployments %+v", entry.Strategy, entry.Deployments)
	}
	env.h.Registry.AddModel(entry)

	status, body := env.post(t, "/v1/chat/completions", chatBodyWithSampling("lb"))
	if status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	if up.hits.Load() != 1 {
		t.Fatalf("deployment upstream hits = %d, want 1", up.hits.Load())
	}
	if _, ok := upstreamKeys(t, up.lastReq().Body)["temperature"]; ok {
		t.Error("upstream body still contains temperature")
	}
}

func nestedKeys(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if len(raw) == 0 {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("nested object: %v", err)
	}
	return out
}

func TestDropParams_BedrockChatCompletionOmitsDroppedFromInferenceConfig(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, `{"output":{"message":{"role":"assistant","content":[{"text":"pong"}]}},"stopReason":"end_turn","usage":{"inputTokens":4,"outputTokens":2,"totalTokens":6}}`)
	mc := config.ModelConfig{
		Name: "bedrock-drop", Provider: "bedrock", BaseURL: up.srv.URL, APIKey: upstreamSecret,
		Region: "eu-central-1", BedrockModelID: "eu.anthropic.claude-sonnet-4-5-20250929-v1:0",
		DropParams: []string{"temperature", "top_p", "stop"},
	}
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{mc}})

	in := `{"model":"bedrock-drop","max_tokens":16,"temperature":0.7,"top_p":0.9,"stop":["x"],"messages":[{"role":"user","content":"hello"}]}`
	if status, body := env.post(t, "/v1/chat/completions", in); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	ic := nestedKeys(t, upstreamKeys(t, up.lastReq().Body)["inferenceConfig"])
	if _, ok := ic["maxTokens"]; !ok {
		t.Errorf("inferenceConfig lost maxTokens: %v", ic)
	}
	for _, k := range []string{"temperature", "topP", "stopSequences"} {
		if _, ok := ic[k]; ok {
			t.Errorf("inferenceConfig still contains %q", k)
		}
	}
}

func TestDropParams_GeminiChatCompletionOmitsDroppedFromGenerationConfig(t *testing.T) {
	t.Parallel()

	up := jsonUpstream(t, http.StatusOK, `{"candidates":[{"content":{"role":"model","parts":[{"text":"pong"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}}`)
	mc := config.ModelConfig{
		Name: "gemini-drop", Provider: "gemini", BaseURL: up.srv.URL, APIKey: upstreamSecret,
		DropParams: []string{"temperature", "top_p", "stop"},
	}
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{mc}})

	in := `{"model":"gemini-drop","max_tokens":16,"temperature":0.7,"top_p":0.9,"stop":["x"],"messages":[{"role":"user","content":"hello"}]}`
	if status, body := env.post(t, "/v1/chat/completions", in); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	gc := nestedKeys(t, upstreamKeys(t, up.lastReq().Body)["generationConfig"])
	if _, ok := gc["maxOutputTokens"]; !ok {
		t.Errorf("generationConfig lost maxOutputTokens: %v", gc)
	}
	for _, k := range []string{"temperature", "topP", "stopSequences"} {
		if _, ok := gc[k]; ok {
			t.Errorf("generationConfig still contains %q", k)
		}
	}
}

func TestDropParams_FallbackBothHopsApplyOwnListOnly(t *testing.T) {
	t.Parallel()

	primary := jsonUpstream(t, http.StatusInternalServerError, `{"error":{"message":"down"}}`)
	fb := jsonUpstream(t, http.StatusOK, `{"id":"c1","choices":[],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)

	pm := oaiModel("primary", "openai", primary.srv.URL)
	pm.Fallback = "fb"
	pm.DropParams = []string{"top_p"}
	fm := oaiModel("fb", "openai", fb.srv.URL)
	fm.DropParams = []string{"temperature"}
	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{pm, fm}, fallbackDepth: 2})

	if status, body := env.post(t, "/v1/chat/completions", chatBodyWithSampling("primary")); status != http.StatusOK {
		t.Fatalf("status %d body %s", status, body)
	}
	pk := upstreamKeys(t, primary.lastReq().Body)
	if _, ok := pk["top_p"]; ok {
		t.Error("primary hop still contains top_p")
	}
	if _, ok := pk["temperature"]; !ok {
		t.Error("primary hop lost temperature, which is only in the fallback list")
	}
	fk := upstreamKeys(t, fb.lastReq().Body)
	if _, ok := fk["temperature"]; ok {
		t.Error("fallback hop still contains temperature")
	}
	if _, ok := fk["top_p"]; !ok {
		t.Error("fallback hop lost top_p, which is only in the primary list")
	}
}

func TestModelFromDB_ExcludesDeploymentWithUndecryptableKey(t *testing.T) {
	t.Parallel()

	env := newNHEnv(t, nhOpts{})
	ctx := context.Background()
	m, err := env.d.CreateModel(ctx, db.CreateModelParams{Name: "mix", Provider: "openai", BaseURL: "http://unused.invalid/v1", Source: "api"})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	encKey := bytes.Repeat([]byte{7}, 32)
	mk := func(name string, seal db.KeySealer) *db.Deployment {
		dep, err := env.d.CreateDeployment(ctx, db.CreateDeploymentParams{
			ModelID: m.ID, Name: name, Provider: "openai", BaseURL: "http://" + name + ".invalid/v1", Weight: 1, SealAPIKey: seal,
		})
		if err != nil {
			t.Fatalf("CreateDeployment %s: %v", name, err)
		}
		return dep
	}
	bad := "not-a-valid-ciphertext"
	mk("bad", func(string) (string, error) { return bad, nil })
	good := mk("good", nil)
	enc, err := crypto.EncryptString("secret", encKey, []byte("deployment:"+good.ID))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if _, err := env.d.UpdateDeployment(ctx, good.ID, db.UpdateDeploymentParams{APIKeyEncrypted: &enc}); err != nil {
		t.Fatalf("UpdateDeployment: %v", err)
	}
	mk("keyless", nil)

	logs := &lockedBuf{}
	entry, err := proxy.ModelFromDB(ctx, env.d, encKey, m, "", "", slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatalf("ModelFromDB: %v", err)
	}
	names := map[string]bool{}
	for _, d := range entry.Deployments {
		names[d.Name] = true
	}
	if names["bad"] || !names["good"] || !names["keyless"] || len(names) != 2 {
		t.Errorf("deployments = %v, want good and keyless only", names)
	}
	if strings.Contains(logs.String(), "secret") || strings.Contains(logs.String(), bad) {
		t.Errorf("log leaks key material: %s", logs.String())
	}
}

func TestLoadDBModels_SkipsModelWithFailingDeploymentLookup(t *testing.T) {
	t.Parallel()

	env := newNHEnv(t, nhOpts{})
	ctx := context.Background()
	if _, err := env.d.CreateModel(ctx, db.CreateModelParams{Name: "loaded", Provider: "openai", BaseURL: "http://x.invalid/v1", Source: "api"}); err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	if _, err := env.d.SQL().Exec("DROP TABLE model_deployments"); err != nil {
		t.Fatalf("drop deployments: %v", err)
	}
	reg, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	logs := &lockedBuf{}
	encKey := bytes.Repeat([]byte{7}, 32)
	if err := proxy.LoadDBModels(ctx, env.d, encKey, reg, slog.New(slog.NewTextHandler(logs, nil)), true); err == nil {
		t.Fatal("strict LoadDBModels returned nil, want the entry build error")
	}
	if err := proxy.LoadDBModels(ctx, env.d, encKey, reg, slog.New(slog.NewTextHandler(logs, nil)), false); err != nil {
		t.Fatalf("LoadDBModels aborted instead of skipping: %v", err)
	}
	if _, err := reg.Resolve("loaded"); err == nil {
		t.Error("model with failing deployment lookup was registered")
	}
	if !strings.Contains(logs.String(), "skipping model") {
		t.Errorf("skip not logged: %s", logs.String())
	}
}
