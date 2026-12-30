package upstreammodels

import (
	"context"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestRefreshRecovers(t *testing.T) {
	reg := testRegistry(t, config.ModelConfig{Name: "gpt-*", Match: "prefix", Provider: "openai", BaseURL: "http://127.0.0.1:1", APIKey: "k"})
	logs := &recoverytest.Logs{}
	r := New(reg, 0, logs.Logger())
	r.client.Transport = recoverytest.Transport{}

	r.Refresh(context.Background(), true)
	r.Refresh(context.Background(), true)

	logs.Wait(t, "upstreammodels.fetch", 2)
}
