package config_test

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestValidate_ModelPatterns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		models  string
		wantErr []string // all substrings must appear; empty means no error
	}{
		{
			name: "valid pattern entry with probe model",
			models: `
  - name: "claude-*"
    match: prefix
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
    probe_model: claude-haiku-4-5
`,
		},
		{
			name: "catch-all pattern and exact entry",
			models: `
  - name: "*"
    match: prefix
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: k
  - name: gpt-4o
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: k
`,
		},
		{
			name: "wildcard not at the end",
			models: `
  - name: "cl*ude"
    match: prefix
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
`,
			wantErr: []string{"models[0].name", "single"},
		},
		{
			name: "legacy exact names containing a wildcard still load",
			models: `
  - name: "foo-*"
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: k
  - name: "cl*ude"
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: k
`,
		},
		{
			name: "unknown match value",
			models: `
  - name: "foo-*"
    match: suffix
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: k
`,
			wantErr: []string{"models[0].match"},
		},
		{
			name: "mixed deployment providers rejected",
			models: `
  - name: "gpt-*"
    match: prefix
    provider: openai
    strategy: round-robin
    deployments:
      - name: a
        provider: openai
        base_url: https://api.openai.com/v1
        api_key: k
      - name: b
        provider: vllm
        base_url: http://vllm:8000/v1
`,
			wantErr: []string{"deployments[1].provider", "same provider"},
		},
		{
			name: "two wildcards",
			models: `
  - name: "claude-**"
    match: prefix
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
`,
			wantErr: []string{"models[0].name"},
		},
		{
			name: "duplicate pattern",
			models: `
  - name: "claude-*"
    match: prefix
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
  - name: "claude-*"
    match: prefix
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
`,
			wantErr: []string{"duplicate model name"},
		},
		{
			name: "bedrock rejected",
			models: `
  - name: "claude-*"
    match: prefix
    provider: bedrock
    region: eu-central-1
    api_key: k
    bedrock_model_id: eu.anthropic.claude-sonnet-4-5-20250929-v1:0
`,
			wantErr: []string{"models[0].provider", "bedrock", "pattern"},
		},
		{
			name: "azure rejected",
			models: `
  - name: "gpt-*"
    match: prefix
    provider: azure
    base_url: https://x.openai.azure.com
    azure_deployment: d
    api_key: k
`,
			wantErr: []string{"models[0].provider", "azure", "pattern"},
		},
		{
			name: "azure deployment rejected",
			models: `
  - name: "gpt-*"
    match: prefix
    provider: openai
    strategy: round-robin
    deployments:
      - name: a
        provider: openai
        base_url: https://api.openai.com/v1
        api_key: k
      - name: b
        provider: azure
        base_url: https://x.openai.azure.com
        azure_deployment: d
        api_key: k
`,
			wantErr: []string{"deployments[1].provider", "azure"},
		},
		{
			name: "aliases rejected",
			models: `
  - name: "claude-*"
    match: prefix
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
    aliases: [claude]
`,
			wantErr: []string{"aliases", "pattern"},
		},
		{
			name: "probe model must match",
			models: `
  - name: "claude-*"
    match: prefix
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
    probe_model: gpt-4o
`,
			wantErr: []string{"probe_model"},
		},
		{
			name: "probe model on exact entry",
			models: `
  - name: claude-x
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
    probe_model: claude-x
`,
			wantErr: []string{"probe_model", "pattern"},
		},
		{
			name: "pattern cannot be a fallback target",
			models: `
  - name: gpt-4o
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: k
    fallback: "claude-*"
  - name: "claude-*"
    match: prefix
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
`,
			wantErr: []string{"fallback target", "pattern entry"},
		},
		{
			name: "pattern may have an exact fallback",
			models: `
  - name: "claude-*"
    match: prefix
    provider: anthropic
    base_url: https://api.anthropic.com
    api_key: k
    fallback: gpt-4o
  - name: gpt-4o
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: k
`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeTemp(t, "voidllm.yaml", bedrockYAML(tc.models))
			cfg, _, err := config.Load(path)
			if len(tc.wantErr) == 0 {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				if tc.name == "valid pattern entry with probe model" && cfg.Models[0].ProbeModel != "claude-haiku-4-5" {
					t.Errorf("ProbeModel = %q", cfg.Models[0].ProbeModel)
				}
				return
			}
			if err == nil {
				t.Fatalf("Load succeeded, want error containing %v", tc.wantErr)
			}
			for _, sub := range tc.wantErr {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("error %q lacks %q", err, sub)
				}
			}
		})
	}
}
