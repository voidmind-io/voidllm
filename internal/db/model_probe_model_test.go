package db

import (
	"context"
	"log/slog"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

func TestProbeModel_RoundTripAndYAMLSync(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		if !columnExists(t, d, "models", "probe_model") {
			t.Fatal("column models.probe_model missing")
		}

		plain := mustCreateModel(t, d, "pm-plain")
		if plain.ProbeModel != "" {
			t.Errorf("default ProbeModel = %q, want empty", plain.ProbeModel)
		}

		created, err := d.CreateModel(ctx, CreateModelParams{
			Name: "pm-claude-*", Provider: "anthropic", BaseURL: "https://api.anthropic.com",
			Source: "api", ProbeModel: "pm-claude-haiku", MatchPrefix: true,
		})
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		if created.ProbeModel != "pm-claude-haiku" {
			t.Errorf("created ProbeModel = %q", created.ProbeModel)
		}

		next := "pm-claude-sonnet"
		updated, err := d.UpdateModel(ctx, created.ID, UpdateModelParams{ProbeModel: &next})
		if err != nil {
			t.Fatalf("UpdateModel: %v", err)
		}
		if updated.ProbeModel != next {
			t.Errorf("updated ProbeModel = %q", updated.ProbeModel)
		}
		empty := ""
		cleared, err := d.UpdateModel(ctx, created.ID, UpdateModelParams{ProbeModel: &empty})
		if err != nil {
			t.Fatalf("UpdateModel clear: %v", err)
		}
		if cleared.ProbeModel != "" {
			t.Errorf("cleared ProbeModel = %q", cleared.ProbeModel)
		}

		key := make([]byte, 32)
		yaml := []config.ModelConfig{{
			Name: "pm-yaml-*", Match: "prefix", Provider: "openai", BaseURL: "https://api.openai.com/v1", ProbeModel: "pm-yaml-mini",
		}}
		if err := d.SyncYAMLModels(ctx, yaml, key, slog.Default()); err != nil {
			t.Fatalf("SyncYAMLModels: %v", err)
		}
		id, err := d.GetModelIDByName(ctx, "pm-yaml-*")
		if err != nil {
			t.Fatalf("GetModelIDByName: %v", err)
		}
		got, err := d.GetModel(ctx, id)
		if err != nil {
			t.Fatalf("GetModel: %v", err)
		}
		if got.ProbeModel != "pm-yaml-mini" {
			t.Errorf("synced ProbeModel = %q", got.ProbeModel)
		}
		yaml[0].ProbeModel = ""
		if err := d.SyncYAMLModels(ctx, yaml, key, slog.Default()); err != nil {
			t.Fatalf("SyncYAMLModels resync: %v", err)
		}
		got, err = d.GetModel(ctx, id)
		if err != nil {
			t.Fatalf("GetModel: %v", err)
		}
		if got.ProbeModel != "" {
			t.Errorf("resynced ProbeModel = %q, want cleared", got.ProbeModel)
		}
	})
}

func TestMigration0027_DownThenUp(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		legacy := mustCreateModel(t, d, "foo-*")
		execInTx(t, d, readMigration0020(t, "0027_model_probe_model.down.sql"))
		if columnExists(t, d, "models", "probe_model") {
			t.Fatal("column models.probe_model still exists after the down migration")
		}
		execInTx(t, d, readMigration0020(t, "0027_model_probe_model.up.sql"))
		m := mustCreateModel(t, d, "m0027-model")
		if m.ProbeModel != "" || m.MatchPrefix {
			t.Errorf("ProbeModel/MatchPrefix after down+up = %q/%v, want empty/false", m.ProbeModel, m.MatchPrefix)
		}
		// A row whose name contains "*" stays an exact name.
		got, err := d.GetModelByName(context.Background(), legacy.Name)
		if err != nil {
			t.Fatalf("GetModelByName: %v", err)
		}
		if got.MatchPrefix {
			t.Error("legacy name foo-* is a pattern entry after the migration")
		}
	})
}
