package config_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestLogValue_URLsReducedToOrigin(t *testing.T) {
	t.Parallel()

	const raw = "https://zzsecret:zzsecret@up.example:8443/zzsecret?k=zzsecret"
	for name, value := range map[string]slog.LogValuer{
		"deployment": config.DeploymentConfig{BaseURL: raw},
		"model":      config.ModelConfig{BaseURL: raw},
		"mcp server": config.MCPServerConfig{URL: raw},
	} {
		var out bytes.Buffer
		slog.New(slog.NewTextHandler(&out, nil)).Info("x", slog.Any("v", value))
		if strings.Contains(out.String(), "zzsecret") || !strings.Contains(out.String(), "=https://up.example:8443") {
			t.Errorf("%s: %s", name, out.String())
		}
	}
}
