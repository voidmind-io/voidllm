package db

import (
	"context"
	"log/slog"
	"slices"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestDropParams_ModelRoundTrip(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		plain := mustCreateModel(t, d, "plain")
		if len(plain.DropParams) != 0 {
			t.Errorf("default DropParams = %v, want empty", plain.DropParams)
		}

		created, err := d.CreateModel(ctx, CreateModelParams{
			Name: "m", Provider: "openai", BaseURL: "https://x", Source: "api",
			DropParams: []string{"temperature", "top_p"},
		})
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		want := []string{"temperature", "top_p"}
		if !slices.Equal(created.DropParams, want) {
			t.Errorf("created = %v, want %v", created.DropParams, want)
		}

		byID, err := d.GetModel(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		byName, err := d.GetModelByName(ctx, "m")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(byID.DropParams, want) || !slices.Equal(byName.DropParams, want) {
			t.Errorf("GetModel=%v GetModelByName=%v, want %v", byID.DropParams, byName.DropParams, want)
		}
		list, err := d.ListModels(ctx, "", 50, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range list {
			if m.ID == created.ID && !slices.Equal(m.DropParams, want) {
				t.Errorf("ListModels = %v, want %v", m.DropParams, want)
			}
		}

		// nil leaves unchanged while another field changes.
		timeout := "30s"
		got, err := d.UpdateModel(ctx, created.ID, UpdateModelParams{Timeout: &timeout})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.DropParams, want) {
			t.Errorf("nil update changed DropParams to %v", got.DropParams)
		}

		// New list replaces.
		next := []string{"seed", "stop", "top_k"}
		got, err = d.UpdateModel(ctx, created.ID, UpdateModelParams{DropParams: &next})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.DropParams, next) {
			t.Errorf("replace = %v, want %v", got.DropParams, next)
		}

		// Empty list clears.
		empty := []string{}
		got, err = d.UpdateModel(ctx, created.ID, UpdateModelParams{DropParams: &empty})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.DropParams) != 0 {
			t.Errorf("cleared = %v, want empty", got.DropParams)
		}
		reread, err := d.GetModel(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(reread.DropParams) != 0 {
			t.Errorf("re-read after clear = %v, want empty", reread.DropParams)
		}
	})
}

func TestDropParams_SyncYAMLModels(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := make([]byte, 32)
		cfg := []config.ModelConfig{
			{Name: "y", Provider: "openai", BaseURL: "https://x", DropParams: []string{" Top_P ", "temperature", "TEMPERATURE"}},
		}
		if err := d.SyncYAMLModels(ctx, cfg, key, slog.Default()); err != nil {
			t.Fatalf("create: %v", err)
		}
		m, err := d.GetModelByName(ctx, "y")
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"temperature", "top_p"}; !slices.Equal(m.DropParams, want) {
			t.Errorf("created = %v, want %v", m.DropParams, want)
		}

		cfg[0].DropParams = []string{"seed"}
		if err := d.SyncYAMLModels(ctx, cfg, key, slog.Default()); err != nil {
			t.Fatalf("update: %v", err)
		}
		m, _ = d.GetModelByName(ctx, "y")
		if want := []string{"seed"}; !slices.Equal(m.DropParams, want) {
			t.Errorf("updated = %v, want %v", m.DropParams, want)
		}

		cfg[0].DropParams = nil
		if err := d.SyncYAMLModels(ctx, cfg, key, slog.Default()); err != nil {
			t.Fatalf("clear: %v", err)
		}
		m, _ = d.GetModelByName(ctx, "y")
		if len(m.DropParams) != 0 {
			t.Errorf("after removal from YAML = %v, want empty", m.DropParams)
		}

		cfg[0].DropParams = []string{"messages"}
		if err := d.SyncYAMLModels(ctx, cfg, key, slog.Default()); err == nil {
			t.Error("expected error for unknown drop_params value")
		}
	})
}
