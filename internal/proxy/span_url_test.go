package proxy

import "testing"

func TestEndpointLabel(t *testing.T) {
	t.Parallel()

	for path, want := range map[string]string{
		"chat/completions":            "chat/completions",
		"completions":                 "completions",
		"embeddings":                  "embeddings",
		"models":                      "models",
		"rerank":                      "rerank",
		"score":                       "score",
		"messages":                    "messages",
		"messages/count_tokens":       "messages/count_tokens",
		"responses":                   "responses",
		"images/generations":          "images/generations",
		"images/edits":                "images/edits",
		"images/variations":           "images/variations",
		"audio/transcriptions":        "audio/transcriptions",
		"audio/translations":          "audio/translations",
		"audio/speech":                "audio/speech",
		"images/zzsecret":             "images/{path}",
		"images/generations/zzsecret": "images/{path}",
		"audio/zzsecret":              "audio/{path}",
		"models/zzsecret":             "models/{path}",
		"zzsecret":                    "{path}",
	} {
		if got := endpointLabel(path); got != want {
			t.Errorf("endpointLabel(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestSpanURL(t *testing.T) {
	t.Parallel()

	const host = "https://up.example"
	tests := []struct {
		name  string
		model Model
		path  string
		want  string
	}{
		{
			name:  "passthrough known endpoint",
			model: Model{Provider: "openai", BaseURL: host + "/v1/"},
			path:  "audio/speech",
			want:  host + "/audio/speech",
		},
		{
			name:  "user info, path, query and fragment of the base URL are dropped",
			model: Model{Provider: "vllm", BaseURL: "https://user:zzsecret@up.example/zzsecret/v1?key=zzsecret#zzsecret"},
			path:  "images/zzsecret?q=zzsecret",
			want:  host + "/images/{path}",
		},
		{
			name:  "azure",
			model: Model{Provider: "azure", BaseURL: host, AzureDeployment: "dep", AzureAPIVersion: "2024-02-01"},
			path:  "audio/zzsecret",
			want:  host + "/openai/deployments/dep/audio/{path}?api-version=2024-02-01",
		},
		{
			name:  "bedrock",
			model: Model{Provider: "bedrock", BaseURL: host, BedrockModelID: "m:0"},
			path:  "chat/completions",
			want:  host + "/model/m%3A0/converse",
		},
		{
			name:  "anthropic translated",
			model: Model{Provider: "anthropic", BaseURL: host},
			path:  "chat/completions",
			want:  host + "/v1/messages",
		},
		{
			name:  "native messages",
			model: Model{Provider: "anthropic", BaseURL: host},
			path:  "messages/count_tokens",
			want:  host + "/v1/messages/count_tokens",
		},
		{
			name: "vertex pattern entry",
			model: Model{Name: "gemini-*", MatchPrefix: true, UpstreamModel: "gemini-zz secret", Provider: "vertex",
				BaseURL: host, GCPProject: "p", GCPLocation: "l"},
			path: "chat/completions",
			want: host + "/v1/projects/p/locations/l/publishers/google/models/{model}:generateContent",
		},
		{
			name: "gemini pattern entry",
			model: Model{Name: "gemini-*", MatchPrefix: true, UpstreamModel: "gemini-zzsecret", Provider: "gemini",
				BaseURL: host + "/zzsecret"},
			path: "chat/completions",
			want: host + "/v1beta/models/{model}:generateContent",
		},
		{
			name:  "unparsable base URL",
			model: Model{Provider: "openai", BaseURL: "https://user:zzsecret@[::1"},
			path:  "embeddings",
			want:  "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var adapter Adapter
			if !formatForPath(tc.path).native() {
				adapter = GetAdapter(tc.model.Provider)
			}
			if got := spanURL(tc.model, adapter, tc.path); got != tc.want {
				t.Errorf("spanURL = %q, want %q", got, tc.want)
			}
		})
	}
}
