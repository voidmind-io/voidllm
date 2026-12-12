package proxy_test

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// TestRegistry_FunctionalProbeFromYAML verifies the YAML-built registry
// carries functional_probe on the model and on its deployments.
func TestRegistry_FunctionalProbeFromYAML(t *testing.T) {
	t.Parallel()

	on, off := true, false
	reg, err := proxy.NewRegistry([]config.ModelConfig{{
		Name: "fp-lb", Strategy: "round-robin", FunctionalProbe: &off,
		Deployments: []config.DeploymentConfig{
			{Name: "a", Provider: "openai", BaseURL: "https://api.openai.com/v1", FunctionalProbe: &on},
			{Name: "b", Provider: "openai", BaseURL: "https://api.openai.com/v1"},
		},
	}})
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	m, ok := reg.Entry("fp-lb")
	if !ok {
		t.Fatal("entry fp-lb missing")
	}
	if m.FunctionalProbe == nil || *m.FunctionalProbe {
		t.Errorf("model FunctionalProbe = %v, want false", m.FunctionalProbe)
	}
	if len(m.Deployments) != 2 {
		t.Fatalf("deployments = %d, want 2", len(m.Deployments))
	}
	if d := m.Deployments[0]; d.FunctionalProbe == nil || !*d.FunctionalProbe {
		t.Errorf("deployment a FunctionalProbe = %v, want true", d.FunctionalProbe)
	}
	if d := m.Deployments[1]; d.FunctionalProbe != nil {
		t.Errorf("deployment b FunctionalProbe = %v, want nil", *d.FunctionalProbe)
	}
}

// TestModelFromDB_CarriesFunctionalProbe verifies the DB-built registry entry
// carries functional_probe on the model and its deployments.
func TestModelFromDB_CarriesFunctionalProbe(t *testing.T) {
	t.Parallel()

	env := newNHEnv(t, nhOpts{useRouter: true})
	ctx := context.Background()
	on, off := true, false
	strategy := "round-robin"
	m, err := env.d.CreateModel(ctx, db.CreateModelParams{
		Name: "fp-db", Provider: "openai", BaseURL: "http://unused.invalid/v1", Source: "api",
		Strategy: &strategy, FunctionalProbe: &off,
	})
	if err != nil {
		t.Fatalf("CreateModel: %v", err)
	}
	if _, err := env.d.CreateDeployment(ctx, db.CreateDeploymentParams{
		ModelID: m.ID, Name: "d1", Provider: "openai", BaseURL: "http://unused.invalid/v1", Weight: 1, FunctionalProbe: &on,
	}); err != nil {
		t.Fatalf("CreateDeployment: %v", err)
	}

	entry, err := proxy.ModelFromDB(ctx, env.d, make([]byte, 32), m, "", "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("ModelFromDB: %v", err)
	}
	if entry.FunctionalProbe == nil || *entry.FunctionalProbe {
		t.Errorf("model FunctionalProbe = %v, want false", entry.FunctionalProbe)
	}
	if len(entry.Deployments) != 1 || entry.Deployments[0].FunctionalProbe == nil || !*entry.Deployments[0].FunctionalProbe {
		t.Errorf("deployments = %+v, want one with FunctionalProbe true", entry.Deployments)
	}
}
