package proxy_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/proxy"
)

func TestRegistryLogValue_URLsReducedToOrigin(t *testing.T) {
	t.Parallel()

	const raw = "https://zzsecret:zzsecret@up.example:8443/zzsecret?k=zzsecret"
	for name, value := range map[string]slog.LogValuer{
		"deployment": proxy.Deployment{BaseURL: raw},
		"model":      proxy.Model{BaseURL: raw},
	} {
		var out bytes.Buffer
		slog.New(slog.NewTextHandler(&out, nil)).Info("x", slog.Any("v", value))
		if strings.Contains(out.String(), "zzsecret") || !strings.Contains(out.String(), "=https://up.example:8443") {
			t.Errorf("%s: %s", name, out.String())
		}
	}
}
