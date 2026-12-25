package db

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/provider"
)

// yamlEntry is one voidllm.yaml model with one deployment, both pointing to the
// same destination and using the same api_key.
func yamlEntry(providerName, baseURL, apiKey string) []config.ModelConfig {
	return []config.ModelConfig{{
		Name: "moving", Provider: providerName, BaseURL: baseURL, APIKey: apiKey,
		Deployments: []config.DeploymentConfig{
			{Name: "dep", Provider: providerName, BaseURL: baseURL, APIKey: apiKey},
		},
	}}
}

// loadYAMLEntry returns the model and deployment created from yamlEntry.
func loadYAMLEntry(t *testing.T, d *DB) (*Model, Deployment) {
	t.Helper()
	m, err := d.GetModelByName(context.Background(), "moving")
	if err != nil {
		t.Fatalf("GetModelByName: %v", err)
	}
	deps, err := d.ListDeployments(context.Background(), m.ID)
	if err != nil || len(deps) != 1 {
		t.Fatalf("deployments = %d, err = %v, want 1", len(deps), err)
	}
	return m, deps[0]
}

// bedrockYAMLEntry is yamlEntry for bedrock in the given region and auth mode.
func bedrockYAMLEntry(baseURL, region, auth, apiKey string) []config.ModelConfig {
	entry := yamlEntry("bedrock", baseURL, apiKey)
	entry[0].Region, entry[0].BedrockAuth, entry[0].BedrockModelID = region, auth, testBedrockModelID
	dep := &entry[0].Deployments[0]
	dep.Region, dep.BedrockAuth, dep.BedrockModelID = region, auth, testBedrockModelID
	return entry
}

func TestSyncYAMLModels_KeyDestination(t *testing.T) {
	t.Parallel()

	const (
		home  = "https://a.example.com/v1"
		other = "https://b.example.com/v1"
		vpce  = "https://bedrock.internal.example.com"
	)
	const (
		noWarning = iota
		needsKey
		removedOnly
	)
	openai := yamlEntry("openai", home, "old")
	regional := bedrockYAMLEntry("", "eu-central-1", "api_key", "old")
	tests := []struct {
		name string
		// first is the entry at the first sync.
		first []config.ModelConfig
		// adminMove, when set, moves both rows to this base URL with a new key
		// before the second sync.
		adminMove string
		// adminRemove removes the stored keys before the second sync.
		adminRemove bool
		next        []config.ModelConfig
		wantKey     string
		warning     int
	}{
		{name: "address changed", first: openai, next: yamlEntry("openai", other, ""), warning: needsKey},
		{name: "port changed", first: openai, next: yamlEntry("openai", "https://a.example.com:8443/v1", ""), warning: needsKey},
		{name: "provider changed", first: openai, next: yamlEntry("vllm", home, ""), warning: needsKey},
		{name: "path only", first: openai, next: yamlEntry("openai", "https://A.example.com:443/v2", ""), warning: needsKey},
		{name: "unchanged", first: openai, next: yamlEntry("openai", home, ""), wantKey: "old"},
		{name: "yaml key present", first: openai, next: yamlEntry("openai", other, "new"), wantKey: "new"},
		{name: "no stored key", first: yamlEntry("openai", home, ""), next: yamlEntry("openai", other, "")},
		{name: "key removed by admin before", first: openai, adminRemove: true, next: yamlEntry("openai", other, "")},
		{name: "moved by admin and moved back", first: openai, adminMove: other, next: yamlEntry("openai", home, ""), warning: needsKey},
		{name: "bedrock region changed", first: regional, next: bedrockYAMLEntry("", "us-east-1", "api_key", ""), warning: needsKey},
		{
			name:  "bedrock region changed behind own endpoint",
			first: bedrockYAMLEntry(vpce, "eu-central-1", "api_key", "old"),
			next:  bedrockYAMLEntry(vpce, "us-east-1", "api_key", ""), wantKey: "old",
		},
		{name: "bedrock switched to iam and moved", first: regional, next: bedrockYAMLEntry("", "us-east-1", "iam", ""), warning: removedOnly},
		{name: "bedrock switched to iam", first: regional, next: bedrockYAMLEntry("", "eu-central-1", "iam", "")},
	}

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		encKey := make([]byte, 32)
		for _, tc := range tests {
			// The subtests share one database and one model name.
			t.Run(tc.name, func(t *testing.T) {
				var logs bytes.Buffer
				log := slog.New(slog.NewJSONHandler(&logs, nil))

				if err := d.SyncYAMLModels(ctx, tc.first, encKey, log); err != nil {
					t.Fatalf("first sync: %v", err)
				}
				m, dep := loadYAMLEntry(t, d)
				t.Cleanup(func() {
					if err := d.DeleteDeployment(ctx, dep.ID); err != nil {
						t.Errorf("DeleteDeployment: %v", err)
					}
					if err := d.DeleteModel(ctx, m.ID); err != nil {
						t.Errorf("DeleteModel: %v", err)
					}
				})

				modelParams := UpdateModelParams{ClearAPIKey: tc.adminRemove}
				depParams := UpdateDeploymentParams{ClearAPIKey: tc.adminRemove}
				if tc.adminMove != "" {
					stored := "ciphertext-for-the-other-server"
					modelParams.BaseURL, modelParams.APIKeyEncrypted = &tc.adminMove, &stored
					depParams.BaseURL, depParams.APIKeyEncrypted = &tc.adminMove, &stored
				}
				if _, err := d.UpdateModel(ctx, m.ID, modelParams); err != nil {
					t.Fatalf("UpdateModel: %v", err)
				}
				if _, err := d.UpdateDeployment(ctx, dep.ID, depParams); err != nil {
					t.Fatalf("UpdateDeployment: %v", err)
				}

				// The second run must not change or report anything.
				for run := range 2 {
					logs.Reset()
					if err := d.SyncYAMLModels(ctx, tc.next, encKey, log); err != nil {
						t.Fatalf("sync run %d: %v", run+1, err)
					}
					got, gotDep := loadYAMLEntry(t, d)
					want := tc.next[0].BaseURL
					if got.BaseURL != want || gotDep.BaseURL != want {
						t.Errorf("run %d: base urls = %q, %q, want %q", run+1, got.BaseURL, gotDep.BaseURL, want)
					}
					if tc.wantKey == "" {
						if got.APIKeyEncrypted != nil || gotDep.APIKeyEncrypted != nil {
							t.Errorf("run %d: key stored: model %v, deployment %v", run+1,
								got.APIKeyEncrypted != nil, gotDep.APIKeyEncrypted != nil)
						}
					} else {
						wantStoredKey(t, got.APIKeyEncrypted, encKey, "model:"+got.ID, tc.wantKey)
						wantStoredKey(t, gotDep.APIKeyEncrypted, encKey, "deployment:"+gotDep.ID, tc.wantKey)
					}

					out := logs.String()
					wantLines, wantNeedsKey := 0, 0
					if tc.warning != noWarning && run == 0 {
						wantLines = 2
						if tc.warning == needsKey {
							wantNeedsKey = 2
						}
					}
					if n := strings.Count(out, `"level":"WARN"`); n != wantLines {
						t.Errorf("run %d: %d warnings, want %d: %s", run+1, n, wantLines, out)
					}
					if n := strings.Count(out, "a new API key is needed"); n != wantNeedsKey {
						t.Errorf("run %d: %d warnings ask for a key, want %d: %s", run+1, n, wantNeedsKey, out)
					}
					if wantLines > 0 && (!strings.Contains(out, `"model":"moving"`) || !strings.Contains(out, `"deployment":"dep"`)) {
						t.Errorf("run %d: warnings do not name the entries: %s", run+1, out)
					}
					if strings.Contains(out, "example.com") || strings.Contains(out, "ciphertext") {
						t.Errorf("run %d: warning leaks the URL or key: %s", run+1, out)
					}
				}

				// A key entered after the move stays over the next start.
				entered := "entered-after-the-move"
				if _, err := d.UpdateModel(ctx, m.ID, UpdateModelParams{APIKeyEncrypted: &entered}); err != nil {
					t.Fatalf("UpdateModel: %v", err)
				}
				if _, err := d.UpdateDeployment(ctx, dep.ID, UpdateDeploymentParams{APIKeyEncrypted: &entered}); err != nil {
					t.Fatalf("UpdateDeployment: %v", err)
				}
				next := tc.next
				if next[0].APIKey != "" || next[0].BedrockAuth == "iam" {
					return // the file decides the key of these entries
				}
				logs.Reset()
				if err := d.SyncYAMLModels(ctx, next, encKey, log); err != nil {
					t.Fatalf("sync with the new key: %v", err)
				}
				got, gotDep := loadYAMLEntry(t, d)
				if got.APIKeyEncrypted == nil || *got.APIKeyEncrypted != entered ||
					gotDep.APIKeyEncrypted == nil || *gotDep.APIKeyEncrypted != entered {
					t.Error("the key entered after the move did not survive the start")
				}
				if logs.Len() != 0 {
					t.Errorf("unexpected log: %s", logs.String())
				}
			})
		}
	})
}

// On SQLite the sync holds the database write lock from its read to its write,
// so another instance cannot change the row in between.
func TestSyncYAMLModels_SQLiteHoldsRow(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	cfg := config.DatabaseConfig{Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "voidllm.db")}
	open := func() *DB {
		d, err := Open(ctx, cfg)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	d := open()
	if err := RunMigrations(ctx, d.SQL(), d.Dialect(), slog.Default()); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}
	other := open()
	// Without a wait, a write against a held lock fails at once.
	if _, err := other.SQL().ExecContext(ctx, "PRAGMA busy_timeout = 0"); err != nil {
		t.Fatalf("busy_timeout: %v", err)
	}

	encKey := make([]byte, 32)
	if err := d.SyncYAMLModels(ctx, yamlEntry("openai", "https://a.example.com", "old"), encKey, slog.Default()); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	windows := 0
	d.yamlWindowHook = func() {
		windows++
		for _, table := range []string{"models", "model_deployments"} {
			if _, err := other.SQL().ExecContext(ctx, "UPDATE "+table+" SET base_url = 'https://a.example.com/v2'"); err == nil {
				t.Errorf("another instance wrote %s while the sync held it", table)
			}
		}
	}
	if err := d.SyncYAMLModels(ctx, yamlEntry("openai", "https://b.example.com", ""), encKey, slog.Default()); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if windows != 2 {
		t.Errorf("windows = %d, want 2", windows)
	}
}

// On PostgreSQL the sync waits for a writer that holds the row and compares
// with what that writer committed.
func TestSyncYAMLModels_PostgresWaitsForWriter(t *testing.T) {
	t.Parallel()
	dsn := postgresTestDSN()
	if dsn == "" {
		t.Skip("VOIDLLM_TEST_POSTGRES_DSN is not set")
	}
	d := openMigratedPostgresDB(t, dsn)

	const (
		home  = "https://a.example.com"
		moved = "https://c.example.com"
	)
	tests := []struct {
		name  string
		table string
		// set is what the other writer changes while the sync starts.
		set string
		// next is the base URL of the YAML entry at that start; empty means
		// home.
		next      string
		wantKey   bool
		warnModel bool
		warnDep   bool
	}{
		{name: "model trailing slash edit", table: "models", set: "base_url = '" + home + "/'", wantKey: true},
		{name: "deployment trailing slash edit", table: "model_deployments", set: "base_url = '" + home + "/'", wantKey: true},
		{name: "model moved", table: "models", set: "base_url = 'https://b.example.com'", warnModel: true},
		{name: "deployment moved", table: "model_deployments", set: "base_url = 'https://b.example.com'", warnDep: true},
		{name: "model key removed and moved", table: "models", set: "base_url = 'https://b.example.com', api_key_encrypted = NULL"},
		{name: "model key removed", table: "models", set: "api_key_encrypted = NULL", next: moved, warnDep: true},
		{name: "deployment key removed", table: "model_deployments", set: "api_key_encrypted = NULL", next: moved, warnModel: true},
	}
	encKey := make([]byte, 32)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := d.SyncYAMLModels(ctx, yamlEntry("openai", home, "old"), encKey, slog.Default()); err != nil {
				t.Fatalf("first sync: %v", err)
			}

			next := home
			if tc.next != "" {
				next = tc.next
			}
			var logs bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&logs, nil))
			done := make(chan error, 1)
			err := d.WithTx(ctx, func(tx Querier) error {
				if _, err := tx.ExecContext(ctx, "UPDATE "+tc.table+" SET "+tc.set+" WHERE deleted_at IS NULL"); err != nil {
					return err
				}
				var holder int
				if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holder); err != nil {
					return err
				}
				go func() { done <- d.SyncYAMLModels(ctx, yamlEntry("openai", next, ""), encKey, log) }()
				_, err := awaitWaiter(ctx, d, holder, done)
				return err
			})
			if err != nil {
				t.Fatalf("other writer: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatalf("sync: %v", err)
			}

			m, dep := loadYAMLEntry(t, d)
			hasKey := m.APIKeyEncrypted != nil
			if tc.table == "model_deployments" {
				hasKey = dep.APIKeyEncrypted != nil
			}
			if m.BaseURL != next || dep.BaseURL != next || hasKey != tc.wantKey {
				t.Errorf("base urls = %q, %q, key stored = %v, want %v", m.BaseURL, dep.BaseURL, hasKey, tc.wantKey)
			}
			var modelWarned, depWarned bool
			for line := range strings.Lines(logs.String()) {
				if strings.Contains(line, `"deployment":"dep"`) {
					depWarned = true
				} else {
					modelWarned = true
				}
			}
			if modelWarned != tc.warnModel || depWarned != tc.warnDep {
				t.Errorf("warned model = %v, deployment = %v, want %v, %v: %s",
					modelWarned, depWarned, tc.warnModel, tc.warnDep, logs.String())
			}
		})
	}
}

// An update that matches no row rolls back and reports no removed key.
func TestWriteWithoutYAMLKey_NoRowWritten(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		m, err := d.CreateModel(ctx, CreateModelParams{
			Name: "unwritten", Provider: "openai", BaseURL: "https://a.example.com", Source: "yaml",
			SealAPIKey: func(string) (string, error) { return "ciphertext", nil },
		})
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		removed, err := d.writeWithoutYAMLKey(ctx, "models", m.ID, provider.NewDestination("openai", "https://b.example.com", ""),
			func(bool) (string, []any) {
				return d.modelUpdateQuery("no-such-id", UpdateModelParams{ClearAPIKey: true})
			})
		if !errors.Is(err, ErrNotFound) || removed {
			t.Errorf("removed = %v, err = %v, want false and ErrNotFound", removed, err)
		}
	})
}
