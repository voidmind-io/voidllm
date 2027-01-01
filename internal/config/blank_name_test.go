package config_test

import (
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestValidate_BlankModelAndDeploymentNames(t *testing.T) {
	t.Parallel()

	names := map[string]string{
		"empty":       `""`,
		"spaces":      `"   "`,
		"tab":         `"\t"`,
		"line breaks": `"\n\n"`,
	}
	places := map[string]struct {
		models  string
		wantErr string
	}{
		"model": {
			models: `
  - name: NAME
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: k
`,
			wantErr: "models[0].name: must not be empty",
		},
		"deployment": {
			models: `
  - name: gpt-4o
    strategy: round-robin
    deployments:
      - name: NAME
        provider: openai
        base_url: https://api.openai.com/v1
        api_key: k
`,
			wantErr: "models[0].deployments[0].name: must not be empty",
		},
	}

	for place, p := range places {
		for name, value := range names {
			t.Run(place+"/"+name, func(t *testing.T) {
				t.Parallel()
				path := writeTemp(t, "voidllm.yaml", bedrockYAML(strings.ReplaceAll(p.models, "NAME", value)))
				_, _, err := config.Load(path)
				if err == nil {
					t.Fatalf("Load succeeded, want error containing %q", p.wantErr)
				}
				if !strings.Contains(err.Error(), p.wantErr) {
					t.Errorf("error %q lacks %q", err, p.wantErr)
				}
			})
		}
	}
}
