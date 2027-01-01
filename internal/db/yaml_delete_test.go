package db

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestSyncYAMLModels_SwitchedOffAndDeleted checks what the next start does with
// YAML models that were switched off or deleted while the instance ran.
func TestSyncYAMLModels_SwitchedOffAndDeleted(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := make([]byte, 32)
		entry := func(name string) config.ModelConfig {
			return config.ModelConfig{Name: name, Provider: "openai", BaseURL: "https://api.openai.com/v1"}
		}
		sync := func(models ...config.ModelConfig) {
			t.Helper()
			if err := d.SyncYAMLModels(ctx, models, key, slog.Default()); err != nil {
				t.Fatalf("SyncYAMLModels: %v", err)
			}
		}
		get := func(name string) *Model {
			t.Helper()
			m, err := d.GetModelByName(ctx, name)
			if err != nil {
				t.Fatalf("GetModelByName %s: %v", name, err)
			}
			return m
		}

		sync(entry("switched-off"), entry("kept-in-file"), entry("removed-from-file"))
		if err := d.DeactivateModel(ctx, get("switched-off").ID); err != nil {
			t.Fatalf("DeactivateModel: %v", err)
		}
		deleted := get("kept-in-file").ID
		for _, id := range []string{deleted, get("removed-from-file").ID} {
			if err := d.DeleteModel(ctx, id); err != nil {
				t.Fatalf("DeleteModel: %v", err)
			}
		}

		sync(entry("switched-off"), entry("kept-in-file"))

		if get("switched-off").IsActive {
			t.Error("switched-off model is active after the sync")
		}
		back := get("kept-in-file")
		if back.ID == deleted || back.Source != "yaml" || !back.IsActive {
			t.Errorf("recreated model: id = %s, source = %q, active = %v; want a new active yaml row",
				back.ID, back.Source, back.IsActive)
		}
		if _, err := d.GetModelByName(ctx, "removed-from-file"); !errors.Is(err, ErrNotFound) {
			t.Errorf("model removed from the file: err = %v, want ErrNotFound", err)
		}
	})
}

// TestSyncYAMLModels_RemovedFromFileThenDeleted follows a model that leaves the
// file: the next start keeps it as it was, and once deleted it stays gone.
func TestSyncYAMLModels_RemovedFromFileThenDeleted(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		key := make([]byte, 32)
		sync := func(names ...string) {
			t.Helper()
			models := make([]config.ModelConfig, 0, len(names))
			for _, name := range names {
				models = append(models, config.ModelConfig{Name: name, Provider: "openai", BaseURL: "https://api.openai.com/v1"})
			}
			if err := d.SyncYAMLModels(ctx, models, key, slog.Default()); err != nil {
				t.Fatalf("SyncYAMLModels: %v", err)
			}
		}
		get := func(name string) *Model {
			t.Helper()
			m, err := d.GetModelByName(ctx, name)
			if err != nil {
				t.Fatalf("GetModelByName %s: %v", name, err)
			}
			return m
		}

		sync("left-on", "left-off")
		if err := d.DeactivateModel(ctx, get("left-off").ID); err != nil {
			t.Fatalf("DeactivateModel: %v", err)
		}
		ids := map[string]string{"left-on": get("left-on").ID, "left-off": get("left-off").ID}

		sync()

		for name, active := range map[string]bool{"left-on": true, "left-off": false} {
			m := get(name)
			if m.ID != ids[name] || m.Source != "yaml" || m.IsActive != active {
				t.Errorf("%s after leaving the file: id = %s, source = %q, active = %v; want the same yaml row, active = %v",
					name, m.ID, m.Source, m.IsActive, active)
			}
			if err := d.DeleteModel(ctx, m.ID); err != nil {
				t.Fatalf("DeleteModel %s: %v", name, err)
			}
		}

		sync()

		for name := range ids {
			if _, err := d.GetModelByName(ctx, name); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s after delete and restart: err = %v, want ErrNotFound", name, err)
			}
		}
	})
}
