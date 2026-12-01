package config_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestValidate_DropParams(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		line    string
		want    []string
		wantErr string
	}{
		{name: "none", line: ``, want: nil},
		{name: "valid list", line: `    drop_params: [temperature, top_p]`, want: []string{"temperature", "top_p"}},
		{name: "unknown rejected", line: `    drop_params: [temperature, messages]`, wantErr: "messages"},
		{name: "case and whitespace accepted", line: `    drop_params: [" Temperature ", "TOP_K"]`, want: []string{" Temperature ", "TOP_K"}},
		{name: "empty string rejected", line: `    drop_params: [""]`, wantErr: "drop_params"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeTemp(t, "voidllm.yaml", bedrockYAML(`
  - name: m
    provider: openai
    base_url: https://api.openai.com/v1
    api_key: k
`+tc.line+"\n"))
			cfg, _, err := config.Load(path)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), "drop_params") {
					t.Fatalf("err = %v, want containing %q and drop_params", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if !slices.Equal(cfg.Models[0].DropParams, tc.want) {
				t.Errorf("DropParams = %v, want %v", cfg.Models[0].DropParams, tc.want)
			}
		})
	}
}
