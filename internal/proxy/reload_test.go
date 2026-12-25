package proxy_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/internal/dbtest"
	"github.com/voidmind-io/voidllm/internal/proxy"
)

// forEachReloadDialect runs fn against a SQLite database of its own and, when
// VOIDLLM_TEST_POSTGRES_DSN is set, against a new PostgreSQL schema.
func forEachReloadDialect(t *testing.T, fn func(t *testing.T, d *db.DB)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		fn(t, dbtest.Open(t))
	})
	dsn := os.Getenv("VOIDLLM_TEST_POSTGRES_DSN")
	if dsn == "" {
		return
	}
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		admin, err := db.Open(ctx, config.DatabaseConfig{Driver: "postgres", DSN: dsn, MaxOpenConns: 1})
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		t.Cleanup(func() { _ = admin.Close() })
		random := make([]byte, 8)
		if _, err := rand.Read(random); err != nil {
			t.Fatalf("rand: %v", err)
		}
		schema := "vltest_" + hex.EncodeToString(random)
		if _, err := admin.SQL().ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
			t.Fatalf("create schema: %v", err)
		}
		t.Cleanup(func() { _, _ = admin.SQL().ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE") })
		scoped, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse dsn: %v", err)
		}
		query := scoped.Query()
		query.Set("search_path", schema)
		scoped.RawQuery = query.Encode()
		d, err := db.OpenAndMigrate(ctx, config.DatabaseConfig{Driver: "postgres", DSN: scoped.String(), MaxOpenConns: 4},
			slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("open and migrate: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		fn(t, d)
	})
}

var reloadKey = bytes.Repeat([]byte{7}, 32)

func emptyRegistry(t *testing.T, models ...config.ModelConfig) *proxy.Registry {
	t.Helper()
	reg, err := proxy.NewRegistry(models)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	return reg
}

func mustLoad(t *testing.T, d *db.DB, reg *proxy.Registry) {
	t.Helper()
	if err := proxy.LoadDBModels(context.Background(), d, reloadKey, reg, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("LoadDBModels: %v", err)
	}
}

func mustModel(t *testing.T, d *db.DB, params db.CreateModelParams) *db.Model {
	t.Helper()
	if params.Provider == "" {
		params.Provider, params.BaseURL = "openai", "http://upstream.invalid/v1"
	}
	params.Source = "api"
	m, err := d.CreateModel(context.Background(), params)
	if err != nil {
		t.Fatalf("CreateModel %s: %v", params.Name, err)
	}
	return m
}

func mustDeployment(t *testing.T, d *db.DB, modelID, name string) *db.Deployment {
	t.Helper()
	dep, err := d.CreateDeployment(context.Background(), db.CreateDeploymentParams{
		ModelID: modelID, Name: name, Provider: "openai", BaseURL: "http://upstream.invalid/v1", Weight: 1,
	})
	if err != nil {
		t.Fatalf("CreateDeployment %s: %v", name, err)
	}
	return dep
}

// wantResolved checks which entry each requested name resolves to, "" meaning
// that the name is unknown.
func wantResolved(t *testing.T, reg *proxy.Registry, want map[string]string) {
	t.Helper()
	for name, entry := range want {
		m, err := reg.Resolve(name)
		got := ""
		if err == nil {
			got = m.Name
			if m.MatchPrefix {
				got = "pattern"
			}
		}
		if got != entry {
			t.Errorf("Resolve(%q) = %q, want %q", name, got, entry)
		}
	}
}

func TestRegistry_ReplaceAll(t *testing.T) {
	t.Parallel()

	model := func(name string, aliases ...string) proxy.Model {
		return proxy.Model{Name: name, Provider: "openai", BaseURL: "http://a.invalid", Aliases: aliases}
	}
	pattern := func(name string) proxy.Model {
		m := model(name)
		m.MatchPrefix = true
		return m
	}
	tests := []struct {
		name          string
		before, after []proxy.Model
		want          map[string]string
	}{
		{
			name:   "gone model and alias",
			before: []proxy.Model{model("a", "x"), model("b", "y")},
			after:  []proxy.Model{model("a", "x")},
			want:   map[string]string{"a": "a", "x": "a", "b": "", "y": ""},
		},
		{
			name:   "alias moved, old owner first",
			before: []proxy.Model{model("a", "x"), model("b")},
			after:  []proxy.Model{model("a"), model("b", "x")},
			want:   map[string]string{"x": "b"},
		},
		{
			name:   "alias moved, new owner first",
			before: []proxy.Model{model("a", "x"), model("b")},
			after:  []proxy.Model{model("b", "x"), model("a")},
			want:   map[string]string{"x": "b"},
		},
		{
			name:   "pattern replaced",
			before: []proxy.Model{pattern("old-*")},
			after:  []proxy.Model{pattern("new-*")},
			want:   map[string]string{"old-1": "", "new-1": "pattern"},
		},
		{
			name:   "empty list",
			before: []proxy.Model{model("a", "x"), pattern("old-*")},
			want:   map[string]string{"a": "", "x": "", "old-1": ""},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := emptyRegistry(t)
			for _, m := range tc.before {
				reg.AddModel(m)
			}
			version := reg.Version()
			if !reg.ReplaceAll(version, tc.after) {
				t.Fatal("ReplaceAll refused the current version")
			}
			wantResolved(t, reg, tc.want)
			if reg.Version() == version {
				t.Error("changed content kept the version")
			}
		})
	}
}

func TestRegistry_ReplaceAllKeepsFallbackGate(t *testing.T) {
	t.Parallel()

	reg := emptyRegistry(t)
	reg.SetFallbackGate(func() bool { return false })
	models := []proxy.Model{{Name: "a", FallbackModelName: "b"}, {Name: "b"}}
	if !reg.ReplaceAll(reg.Version(), models) {
		t.Fatal("ReplaceAll refused")
	}
	if _, ok := reg.FallbackFor("a", map[string]bool{}); ok {
		t.Error("closed fallback gate is open after ReplaceAll")
	}
}

func TestRegistry_ReplaceAllStaleVersion(t *testing.T) {
	t.Parallel()

	reg := emptyRegistry(t)
	version := reg.Version()
	reg.AddModel(proxy.Model{Name: "added", Provider: "openai"})
	changed := reg.Version()
	if reg.ReplaceAll(version, []proxy.Model{{Name: "stale", Provider: "openai"}}) {
		t.Error("ReplaceAll accepted a stale version")
	}
	wantResolved(t, reg, map[string]string{"added": "added", "stale": ""})
	if reg.Version() != changed {
		t.Error("refused ReplaceAll changed the version")
	}
}

func TestLoadDBModels_RemovesGoneModels(t *testing.T) {
	t.Parallel()

	forEachReloadDialect(t, func(t *testing.T, d *db.DB) {
		ctx := context.Background()
		renamed := mustModel(t, d, db.CreateModelParams{Name: "before", Aliases: "short"})
		deleted := mustModel(t, d, db.CreateModelParams{Name: "deleted"})
		off := mustModel(t, d, db.CreateModelParams{Name: "off"})
		keep := mustModel(t, d, db.CreateModelParams{Name: "keep"})
		mustDeployment(t, d, keep.ID, "stays")
		goneDep := mustDeployment(t, d, keep.ID, "goes")
		if _, err := d.UpdateModel(ctx, keep.ID, db.UpdateModelParams{FallbackModelID: &deleted.ID}); err != nil {
			t.Fatalf("set fallback: %v", err)
		}
		reg := emptyRegistry(t)
		mustLoad(t, d, reg)
		wantResolved(t, reg, map[string]string{"before": "before", "short": "before", "deleted": "deleted", "off": "off"})

		newName := "after"
		if _, err := d.UpdateModel(ctx, renamed.ID, db.UpdateModelParams{Name: &newName}); err != nil {
			t.Fatalf("rename: %v", err)
		}
		if err := d.DeleteModel(ctx, deleted.ID); err != nil {
			t.Fatalf("delete: %v", err)
		}
		if err := d.DeactivateModel(ctx, off.ID); err != nil {
			t.Fatalf("deactivate: %v", err)
		}
		if err := d.DeleteDeployment(ctx, goneDep.ID); err != nil {
			t.Fatalf("delete deployment: %v", err)
		}
		mustLoad(t, d, reg)

		wantResolved(t, reg, map[string]string{"before": "", "after": "after", "short": "after", "deleted": "", "off": ""})
		got, ok := reg.Entry("keep")
		if !ok {
			t.Fatal("untouched model is gone")
		}
		if len(got.Deployments) != 1 || got.Deployments[0].Name != "stays" {
			t.Errorf("deployments = %+v, want only stays", got.Deployments)
		}
		if got.FallbackModelName != "" {
			t.Errorf("fallback = %q, want none", got.FallbackModelName)
		}
	})
}

func TestLoadDBModels_UnchangedKeepsVersion(t *testing.T) {
	t.Parallel()

	forEachReloadDialect(t, func(t *testing.T, d *db.DB) {
		retries := 2
		strategy := "round-robin"
		balanced := mustModel(t, d, db.CreateModelParams{
			Name: "balanced", Aliases: "one,two", Strategy: &strategy, MaxRetries: &retries, Timeout: "30s",
			InputPricePer1M: 1.5, OutputPricePer1M: 2.5, CachedInputPricePer1M: 0.5, CacheWritePricePer1M: 0.25,
			DropParams: []string{"seed", "top_p"},
		})
		first := mustDeployment(t, d, balanced.ID, "first")
		mustDeployment(t, d, balanced.ID, "second")
		mustModel(t, d, db.CreateModelParams{Name: "claude-*", MatchPrefix: true})

		reg := emptyRegistry(t)
		mustLoad(t, d, reg)
		version := reg.Version()
		mustLoad(t, d, reg)
		if got := reg.Version(); got != version {
			t.Errorf("unchanged reload raised the version from %d to %d", version, got)
		}

		weight := 3
		if _, err := d.UpdateDeployment(context.Background(), first.ID, db.UpdateDeploymentParams{Weight: &weight}); err != nil {
			t.Fatalf("UpdateDeployment: %v", err)
		}
		mustLoad(t, d, reg)
		if reg.Version() == version {
			t.Error("changed deployment weight kept the version")
		}
	})
}

// A restart syncs voidllm.yaml into the database, builds the registry from the
// file and then loads the database.
func TestLoadDBModels_AfterRestart(t *testing.T) {
	t.Parallel()

	forEachReloadDialect(t, func(t *testing.T, d *db.DB) {
		ctx := context.Background()
		entry := func(name string) []config.ModelConfig {
			return []config.ModelConfig{{Name: name, Provider: "openai", BaseURL: "http://upstream.invalid/v1"}}
		}
		restart := func(t *testing.T, file []config.ModelConfig) *proxy.Registry {
			t.Helper()
			if err := d.SyncYAMLModels(ctx, file, reloadKey, slog.New(slog.DiscardHandler)); err != nil {
				t.Fatalf("SyncYAMLModels: %v", err)
			}
			reg := emptyRegistry(t, file...)
			mustLoad(t, d, reg)
			mustLoad(t, d, reg)
			return reg
		}
		stored := func(t *testing.T, name string) string {
			t.Helper()
			m, err := d.GetModelByName(ctx, name)
			if err != nil {
				t.Fatalf("GetModelByName %s: %v", name, err)
			}
			return m.ID
		}
		tests := []struct {
			name string
			// prepare changes the database before the restart.
			prepare func(t *testing.T, model string)
			want    bool
		}{
			{"yaml model stays", func(t *testing.T, model string) { restart(t, entry(model)) }, true},
			{"deactivated yaml model stays off", func(t *testing.T, model string) {
				restart(t, entry(model))
				if err := d.DeactivateModel(ctx, stored(t, model)); err != nil {
					t.Fatalf("deactivate: %v", err)
				}
			}, false},
			{"deactivated api model named like a yaml entry stays off", func(t *testing.T, model string) {
				if err := d.DeactivateModel(ctx, mustModel(t, d, db.CreateModelParams{Name: model}).ID); err != nil {
					t.Fatalf("deactivate: %v", err)
				}
			}, false},
			{"deleted yaml model returns", func(t *testing.T, model string) {
				restart(t, entry(model))
				if err := d.DeleteModel(ctx, stored(t, model)); err != nil {
					t.Fatalf("delete: %v", err)
				}
			}, true},
		}
		// The subtests share the database, so they run one after the other.
		for i, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				model := "restart-" + string(rune('a'+i))
				tc.prepare(t, model)
				_, err := restart(t, entry(model)).Resolve(model)
				if got := err == nil; got != tc.want {
					t.Errorf("resolvable = %v, want %v", got, tc.want)
				}
			})
		}
	})
}

func TestLoadDBModels_FailedReadKeepsEverything(t *testing.T) {
	t.Parallel()

	forEachReloadDialect(t, func(t *testing.T, d *db.DB) {
		ctx := context.Background()
		mustModel(t, d, db.CreateModelParams{Name: "stored"})
		rename := func(t *testing.T, from, to string) {
			t.Helper()
			if _, err := d.SQL().ExecContext(ctx, "ALTER TABLE "+from+" RENAME TO "+to); err != nil {
				t.Fatalf("rename table %s: %v", from, err)
			}
		}
		// One table fails the query for the models, the other the one for
		// their deployments. The subtests share the database.
		for _, table := range []string{"models", "model_deployments"} {
			t.Run(table, func(t *testing.T) {
				reg := emptyRegistry(t, config.ModelConfig{Name: "before", Provider: "openai", BaseURL: "http://x.invalid/v1"})
				version := reg.Version()
				rename(t, table, "unreadable")
				defer rename(t, "unreadable", table)

				if err := proxy.LoadDBModels(ctx, d, reloadKey, reg, slog.New(slog.DiscardHandler)); err == nil {
					t.Fatal("LoadDBModels returned nil")
				}
				wantResolved(t, reg, map[string]string{"before": "before", "stored": ""})
				if reg.Version() != version {
					t.Error("failed load changed the version")
				}
			})
		}
	})
}

// hookHandler runs hook for every record that is logged.
type hookHandler struct {
	slog.Handler
	hook func()
}

func (h hookHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h hookHandler) Handle(context.Context, slog.Record) error {
	h.hook()
	return nil
}

// A model key that cannot be decrypted is logged in the middle of a load, so
// the log handler is where another change happens between read and swap.
func TestLoadDBModels_ChangeDuringRead(t *testing.T) {
	t.Parallel()

	unreadable := func(string) (string, error) { return "not-a-ciphertext", nil }

	forEachReloadDialect(t, func(t *testing.T, d *db.DB) {
		ctx := context.Background()
		gone := mustModel(t, d, db.CreateModelParams{Name: "gone"})
		reg := emptyRegistry(t)
		mustLoad(t, d, reg)
		mustModel(t, d, db.CreateModelParams{Name: "broken", SealAPIKey: unreadable})

		// The subtests share the database and run one after the other.
		t.Run("deleted model does not come back", func(t *testing.T) {
			deleted := false
			log := slog.New(hookHandler{hook: func() {
				if deleted {
					return
				}
				deleted = true
				if err := d.DeleteModel(ctx, gone.ID); err != nil {
					t.Errorf("DeleteModel: %v", err)
				}
				reg.RemoveModel("gone")
			}})
			if err := proxy.LoadDBModels(ctx, d, reloadKey, reg, log); err != nil {
				t.Fatalf("LoadDBModels: %v", err)
			}
			wantResolved(t, reg, map[string]string{"gone": "", "broken": "broken"})
		})

		t.Run("registry changes during every read", func(t *testing.T) {
			reg := emptyRegistry(t)
			reads := 0
			log := slog.New(hookHandler{hook: func() {
				reads++
				reg.AddModel(proxy.Model{Name: "other", Provider: "openai"})
			}})
			if err := proxy.LoadDBModels(ctx, d, reloadKey, reg, log); err == nil {
				t.Fatal("LoadDBModels returned nil")
			}
			if reads != 5 {
				t.Errorf("reads = %d, want 5", reads)
			}
			wantResolved(t, reg, map[string]string{"other": "other", "broken": ""})
		})
	})
}

func TestRequestInFlight_ModelRemoved(t *testing.T) {
	t.Parallel()

	started, release := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n")
		w.(http.Flusher).Flush()
		close(started)
		<-release
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"second\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)

	env := newNHEnv(t, nhOpts{models: []config.ModelConfig{{Name: "live", Provider: "openai", BaseURL: upstream.URL}}})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(`{"model":"live","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+env.key)

	var body []byte
	done := make(chan error, 1)
	go func() {
		resp, err := env.app.Test(req, fiber.TestConfig{Timeout: 0})
		if err == nil {
			defer func() { _ = resp.Body.Close() }()
			body, err = io.ReadAll(resp.Body)
		}
		done <- err
	}()

	select {
	case <-started:
	case err := <-done:
		close(release)
		t.Fatalf("request ended before the upstream was reached: %v", err)
	}
	reg := env.h.Registry
	removed := reg.ReplaceAll(reg.Version(), nil)
	_, resolveErr := reg.Resolve("live")
	close(release)
	if !removed || resolveErr == nil {
		t.Fatalf("model not removed: replaced = %v, resolve error = %v", removed, resolveErr)
	}

	if err := <-done; err != nil {
		t.Fatalf("request: %v", err)
	}
	for _, want := range []string{"first", "second", "data: [DONE]"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("stream lacks %q: %s", want, body)
		}
	}
}
