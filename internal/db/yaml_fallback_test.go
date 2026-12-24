package db

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestSyncYAMLModels_Fallback checks that a fallback declared in the YAML file
// reaches the database, which the registry is loaded from, and that a model
// without one keeps what is stored.
func TestSyncYAMLModels_Fallback(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	d := openMigratedDB(t)
	key := make([]byte, 32)

	// "a" names a target declared after it, "c" names one by alias.
	models := []config.ModelConfig{
		{Name: "a", Provider: "openai", Fallback: "b"},
		{Name: "b", Provider: "openai", Aliases: []string{"bee"}},
		{Name: "c", Provider: "openai", Fallback: "bee"},
	}
	check := func(step string) {
		t.Helper()
		if err := d.SyncYAMLModels(ctx, models, key, slog.Default()); err != nil {
			t.Fatalf("%s: SyncYAMLModels: %v", step, err)
		}
		target, err := d.GetModelByName(ctx, "b")
		if err != nil {
			t.Fatalf("%s: get b: %v", step, err)
		}
		for _, name := range []string{"a", "c"} {
			m, err := d.GetModelByName(ctx, name)
			if err != nil {
				t.Fatalf("%s: get %s: %v", step, name, err)
			}
			if m.FallbackModelID == nil || *m.FallbackModelID != target.ID {
				t.Errorf("%s: fallback of %s = %v, want the id of b", step, name, m.FallbackModelID)
			}
		}
	}

	check("first start")
	check("second start")
	models[0].Fallback, models[2].Fallback = "", ""
	check("removed from yaml")
}

// TestSyncYAMLModels_FallbackKeepsStoredAndSkips checks what a start does with
// a YAML fallback it must not or cannot store. It does not run in parallel: it
// reads the default logger.
func TestSyncYAMLModels_FallbackKeepsStoredAndSkips(t *testing.T) {
	ctx := context.Background()
	d := openMigratedDB(t)
	key := make([]byte, 32)

	logs := &bytes.Buffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	models := []config.ModelConfig{
		{Name: "a", Provider: "openai"},
		{Name: "b", Provider: "openai"},
		{Name: "c", Provider: "openai"},
		{Name: "gone", Provider: "openai"},
		{Name: "loop", Provider: "openai"},
	}
	sync := func() {
		t.Helper()
		logs.Reset()
		if err := d.SyncYAMLModels(ctx, models, key, slog.Default()); err != nil {
			t.Fatalf("SyncYAMLModels: %v", err)
		}
	}
	model := func(name string) *Model {
		t.Helper()
		m, err := d.GetModelByName(ctx, name)
		if err != nil {
			t.Fatalf("get %s: %v", name, err)
		}
		return m
	}
	set := func(name, target string) {
		t.Helper()
		id := model(target).ID
		if _, err := d.UpdateModel(ctx, model(name).ID, UpdateModelParams{FallbackModelID: &id}); err != nil {
			t.Fatalf("set fallback of %s: %v", name, err)
		}
	}
	wantFallback := func(name, target string) {
		t.Helper()
		m := model(name)
		switch {
		case target == "" && m.FallbackModelID != nil:
			t.Errorf("fallback of %s = %v, want none", name, *m.FallbackModelID)
		case target != "" && (m.FallbackModelID == nil || *m.FallbackModelID != model(target).ID):
			t.Errorf("fallback of %s = %v, want %s", name, m.FallbackModelID, target)
		}
	}
	sync()

	// Set through the Admin API: "a" to c, and "b" to "loop".
	set("a", "c")
	set("b", "loop")
	models[0].Fallback = "b"
	models[2].Fallback = "nowhere"
	models[4].Fallback = "b" // closes a cycle with the stored b -> loop
	sync()
	wantFallback("a", "c")
	wantFallback("c", "")
	wantFallback("loop", "")
	for _, want := range []string{
		`level=INFO msg="model keeps its stored fallback, which differs from the one in the YAML file" model=a stored_fallback=c yaml_fallback=b`,
		`model=c yaml_fallback=nowhere reason="no model of that name"`,
		`model=loop yaml_fallback=b reason="it would close a cycle"`,
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logs.String())
		}
	}

	// A cycle within the file itself stores only the first edge.
	models = []config.ModelConfig{
		{Name: "x", Provider: "openai", Fallback: "y"},
		{Name: "y", Provider: "openai", Fallback: "x"},
	}
	sync()
	wantFallback("x", "y")
	wantFallback("y", "")

	// A stored fallback whose target was deleted counts as none.
	models = []config.ModelConfig{
		{Name: "a", Provider: "openai", Fallback: "b"},
		{Name: "b", Provider: "openai"},
	}
	if err := d.DeleteModel(ctx, model("c").ID); err != nil {
		t.Fatalf("delete c: %v", err)
	}
	sync()
	wantFallback("a", "b")
}

// TestSyncYAMLModels_FallbacksConcurrently runs two instances storing the YAML
// fallbacks of one database file at once.
func TestSyncYAMLModels_FallbacksConcurrently(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dsn := filepath.Join(t.TempDir(), "v.db")
	open := func() *DB {
		t.Helper()
		d, err := Open(ctx, config.DatabaseConfig{Driver: "sqlite", DSN: dsn})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	first := open()
	if err := RunMigrations(ctx, first.SQL(), first.Dialect(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	second := open()
	models := []config.ModelConfig{
		{Name: "a", Provider: "openai", Fallback: "b"},
		{Name: "b", Provider: "openai"},
	}
	if err := first.SyncYAMLModels(ctx, models, make([]byte, 32), slog.Default()); err != nil {
		t.Fatalf("SyncYAMLModels: %v", err)
	}

	for range 50 {
		if _, err := first.SQL().ExecContext(ctx, "UPDATE models SET fallback_model_id = NULL"); err != nil {
			t.Fatalf("reset: %v", err)
		}
		var wg sync.WaitGroup
		for _, d := range []*DB{first, second} {
			wg.Go(func() {
				if err := d.syncYAMLFallbacks(ctx, models); err != nil {
					t.Errorf("syncYAMLFallbacks: %v", err)
				}
			})
		}
		wg.Wait()
		if t.Failed() {
			return
		}
	}
}
