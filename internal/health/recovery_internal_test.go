package health

import (
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/mcp"
	"github.com/voidmind-io/voidllm/internal/proxy"
	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestModelProbeRecovers(t *testing.T) {
	reg, err := proxy.NewRegistry([]config.ModelConfig{
		{Name: "a", Provider: "openai", BaseURL: "http://127.0.0.1:1"},
		{Name: "b", Provider: "openai", BaseURL: "http://127.0.0.1:1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	logs := &recoverytest.Logs{}
	c := NewChecker(reg, config.HealthCheckConfig{}, logs.Logger())
	c.client.Transport = recoverytest.Transport{}

	c.runAll(levelHealth)
	c.runAll(levelHealth)

	logs.Wait(t, "health.model_probe", 4)
	for _, key := range []string{"a", "b"} {
		got, ok := c.GetHealth(key)
		if !ok || got.Status != "unhealthy" || got.LastError != "health probe failed" || time.Since(got.LastCheck) > time.Minute {
			t.Errorf("health of %s = %+v, want unhealthy and checked now", key, got)
		}
	}
}

// A target that left the registry while its probe failed is not stored again.
func TestFailedProbeOfRemovedTargetIsNotStored(t *testing.T) {
	reg, err := proxy.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	c := NewChecker(reg, config.HealthCheckConfig{}, (&recoverytest.Logs{}).Logger())

	c.markProbeFailed(probeTarget{key: "gone", modelName: "gone"}, levelHealth)

	if got, ok := c.GetHealth("gone"); ok {
		t.Errorf("health = %+v, want none", got)
	}
}

func TestMCPProbeRecovers(t *testing.T) {
	logs := &recoverytest.Logs{}
	c := NewMCPHealthChecker(
		func() []MCPServerTarget { return []MCPServerTarget{{ID: "a", Name: "a", Alias: "a", Source: "api"}} },
		func(string) (*mcp.HTTPTransport, bool) { panic(recoverytest.Marker) },
		time.Millisecond, logs.Logger())

	stop := c.Start()
	logs.Wait(t, "health.mcp_probe", 3)
	stop()

	if got := c.GetAllHealth(); len(got) != 1 || got[0].Status != "unhealthy" {
		t.Errorf("health = %+v, want one unhealthy server", got)
	}
}

// A failed probe changes what its own level says; the overall status and the
// shown error follow from all levels.
func TestFailedProbeStatusFollowsLevels(t *testing.T) {
	reg, err := proxy.NewRegistry([]config.ModelConfig{
		{Name: "a", Provider: "openai", BaseURL: "http://127.0.0.1:1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	up, down := true, false
	tests := []struct {
		name       string
		old        ModelHealth
		wantStatus string
		wantError  string
	}{
		{name: "reachable", old: ModelHealth{HealthOK: &up}, wantStatus: "degraded", wantError: "health probe failed"},
		{name: "unreachable", old: ModelHealth{HealthOK: &down, HealthError: "refused"}, wantStatus: "unhealthy", wantError: "refused"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := NewChecker(reg, config.HealthCheckConfig{}, (&recoverytest.Logs{}).Logger())
			c.results.Store("a", &tc.old)

			c.markProbeFailed(probeTarget{key: "a", modelName: "a"}, levelModels)

			got, ok := c.GetHealth("a")
			if !ok || got.Status != tc.wantStatus || got.LastError != tc.wantError {
				t.Errorf("health = %+v, want %s, %q", got, tc.wantStatus, tc.wantError)
			}
		})
	}
}

func TestFailedMCPProbeKeepsCurrentDescription(t *testing.T) {
	c := NewMCPHealthChecker(nil, nil, time.Minute, (&recoverytest.Logs{}).Logger())
	c.results.Store("a", &MCPServerHealth{
		ServerID: "a", ServerName: "old", Alias: "old", Status: "healthy", LatencyMs: 7, ToolCount: 3,
	})

	c.markProbeFailed(MCPServerTarget{ID: "a", Name: "new", Alias: "new", Personal: true, PerUserAuth: true})

	got := c.GetHealth("a")
	if got.ServerName != "new" || got.Alias != "new" || !got.Personal || !got.RequiresSignIn {
		t.Errorf("health = %+v, want the current description", got)
	}
	if got.Status != "unhealthy" || got.LatencyMs != 7 || got.ToolCount != 3 {
		t.Errorf("health = %+v, want unhealthy with the measured values", got)
	}
}
