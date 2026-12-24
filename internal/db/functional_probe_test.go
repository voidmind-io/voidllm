package db

import (
	"context"
	"log/slog"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func probePtr(v bool) *bool { return &v }

func assertProbe(t *testing.T, label string, got, want *bool) {
	t.Helper()
	switch {
	case got == nil && want == nil:
	case got == nil || want == nil:
		t.Errorf("%s = %v, want %v", label, got, want)
	case *got != *want:
		t.Errorf("%s = %v, want %v", label, *got, *want)
	}
}

func TestFunctionalProbe_ModelTriState(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		for _, table := range []string{"models", "model_deployments"} {
			if !columnExists(t, d, table, "functional_probe") {
				t.Fatalf("column %s.functional_probe missing", table)
			}
		}

		plain := mustCreateModel(t, d, "fp-plain")
		assertProbe(t, "default FunctionalProbe", plain.FunctionalProbe, nil)

		created, err := d.CreateModel(ctx, CreateModelParams{
			Name: "fp-off", Provider: "openai", BaseURL: "https://api.openai.com/v1",
			Source: "api", FunctionalProbe: probePtr(false),
		})
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		assertProbe(t, "created FunctionalProbe", created.FunctionalProbe, probePtr(false))

		on, err := d.UpdateModel(ctx, created.ID, UpdateModelParams{FunctionalProbe: probePtr(true)})
		if err != nil {
			t.Fatalf("UpdateModel true: %v", err)
		}
		assertProbe(t, "updated FunctionalProbe", on.FunctionalProbe, probePtr(true))

		untouched, err := d.UpdateModel(ctx, created.ID, UpdateModelParams{})
		if err != nil {
			t.Fatalf("UpdateModel noop: %v", err)
		}
		assertProbe(t, "untouched FunctionalProbe", untouched.FunctionalProbe, probePtr(true))

		off, err := d.UpdateModel(ctx, created.ID, UpdateModelParams{FunctionalProbe: probePtr(false)})
		if err != nil {
			t.Fatalf("UpdateModel false: %v", err)
		}
		assertProbe(t, "updated off FunctionalProbe", off.FunctionalProbe, probePtr(false))

		cleared, err := d.UpdateModel(ctx, created.ID, UpdateModelParams{ClearFunctionalProbe: true})
		if err != nil {
			t.Fatalf("UpdateModel clear: %v", err)
		}
		assertProbe(t, "cleared FunctionalProbe", cleared.FunctionalProbe, nil)

		listed, err := d.GetModel(ctx, created.ID)
		if err != nil {
			t.Fatalf("GetModel: %v", err)
		}
		assertProbe(t, "reloaded FunctionalProbe", listed.FunctionalProbe, nil)
	})
}

func TestFunctionalProbe_DeploymentTriState(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		m := mustCreateModel(t, d, "fp-dep-model")

		dep := mustCreateDeployment(t, d, CreateDeploymentParams{
			ModelID: m.ID, Name: "d1", Provider: "openai", BaseURL: "https://api.openai.com/v1",
			FunctionalProbe: probePtr(true),
		})
		assertProbe(t, "created FunctionalProbe", dep.FunctionalProbe, probePtr(true))

		plain := mustCreateDeployment(t, d, CreateDeploymentParams{
			ModelID: m.ID, Name: "d2", Provider: "openai", BaseURL: "https://api.openai.com/v1",
		})
		assertProbe(t, "default FunctionalProbe", plain.FunctionalProbe, nil)

		off, err := d.UpdateDeployment(ctx, dep.ID, UpdateDeploymentParams{FunctionalProbe: probePtr(false)})
		if err != nil {
			t.Fatalf("UpdateDeployment false: %v", err)
		}
		assertProbe(t, "updated FunctionalProbe", off.FunctionalProbe, probePtr(false))

		kept, err := d.UpdateDeployment(ctx, dep.ID, UpdateDeploymentParams{})
		if err != nil {
			t.Fatalf("UpdateDeployment noop: %v", err)
		}
		assertProbe(t, "untouched FunctionalProbe", kept.FunctionalProbe, probePtr(false))

		cleared, err := d.UpdateDeployment(ctx, dep.ID, UpdateDeploymentParams{ClearFunctionalProbe: true})
		if err != nil {
			t.Fatalf("UpdateDeployment clear: %v", err)
		}
		assertProbe(t, "cleared FunctionalProbe", cleared.FunctionalProbe, nil)
	})
}

func TestFunctionalProbe_SyncYAMLModels(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := make([]byte, 32)
		yaml := []config.ModelConfig{
			{
				Name: "fp-yaml", Provider: "openai", BaseURL: "https://api.openai.com/v1",
				FunctionalProbe: probePtr(false),
			},
			{
				Name: "fp-yaml-lb", Strategy: "round-robin", FunctionalProbe: probePtr(true),
				Deployments: []config.DeploymentConfig{
					{Name: "a", Provider: "openai", BaseURL: "https://api.openai.com/v1", FunctionalProbe: probePtr(false)},
					{Name: "b", Provider: "openai", BaseURL: "https://api.openai.com/v1"},
				},
			},
		}
		if err := d.SyncYAMLModels(ctx, yaml, key, slog.Default()); err != nil {
			t.Fatalf("SyncYAMLModels: %v", err)
		}

		check := func(stage string, single, lbModel *bool, depA, depB *bool) {
			t.Helper()
			id, err := d.GetModelIDByName(ctx, "fp-yaml")
			if err != nil {
				t.Fatalf("%s: GetModelIDByName: %v", stage, err)
			}
			m, err := d.GetModel(ctx, id)
			if err != nil {
				t.Fatalf("%s: GetModel: %v", stage, err)
			}
			assertProbe(t, stage+" single", m.FunctionalProbe, single)

			lbID, err := d.GetModelIDByName(ctx, "fp-yaml-lb")
			if err != nil {
				t.Fatalf("%s: GetModelIDByName lb: %v", stage, err)
			}
			lb, err := d.GetModel(ctx, lbID)
			if err != nil {
				t.Fatalf("%s: GetModel lb: %v", stage, err)
			}
			assertProbe(t, stage+" lb model", lb.FunctionalProbe, lbModel)
			deps, err := d.ListDeployments(ctx, lbID)
			if err != nil {
				t.Fatalf("%s: ListDeployments: %v", stage, err)
			}
			got := map[string]*bool{}
			for i := range deps {
				got[deps[i].Name] = deps[i].FunctionalProbe
			}
			assertProbe(t, stage+" dep a", got["a"], depA)
			assertProbe(t, stage+" dep b", got["b"], depB)
		}
		check("create", probePtr(false), probePtr(true), probePtr(false), nil)

		yaml[0].FunctionalProbe = nil
		yaml[1].FunctionalProbe = nil
		yaml[1].Deployments[0].FunctionalProbe = nil
		yaml[1].Deployments[1].FunctionalProbe = probePtr(true)
		if err := d.SyncYAMLModels(ctx, yaml, key, slog.Default()); err != nil {
			t.Fatalf("SyncYAMLModels resync: %v", err)
		}
		check("resync", nil, nil, nil, probePtr(true))
	})
}
