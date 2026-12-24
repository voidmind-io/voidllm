package db

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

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

func TestSyncYAMLModels_KeyDestination(t *testing.T) {
	t.Parallel()

	const (
		home  = "https://a.example.com/v1"
		other = "https://b.example.com/v1"
	)
	tests := []struct {
		name string
		// apiKey is the api_key of the entry at the first sync.
		apiKey string
		// adminMove, when set, moves both rows to this base URL with a new key
		// before the second sync.
		adminMove string
		next      []config.ModelConfig
		wantKey   string
		wantWarn  bool
	}{
		{name: "address changed", apiKey: "old", next: yamlEntry("openai", other, ""), wantWarn: true},
		{name: "port changed", apiKey: "old", next: yamlEntry("openai", "https://a.example.com:8443/v1", ""), wantWarn: true},
		{name: "provider changed", apiKey: "old", next: yamlEntry("vllm", home, ""), wantWarn: true},
		{name: "path only", apiKey: "old", next: yamlEntry("openai", "https://A.example.com:443/v2", ""), wantKey: "old"},
		{name: "unchanged", apiKey: "old", next: yamlEntry("openai", home, ""), wantKey: "old"},
		{name: "yaml key present", apiKey: "old", next: yamlEntry("openai", other, "new"), wantKey: "new"},
		{name: "no stored key", next: yamlEntry("openai", other, "")},
		{name: "moved by admin and moved back", apiKey: "old", adminMove: other, next: yamlEntry("openai", home, ""), wantWarn: true},
	}

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		encKey := make([]byte, 32)
		for _, tc := range tests {
			// The subtests share one database and one model name.
			t.Run(tc.name, func(t *testing.T) {
				var logs bytes.Buffer
				log := slog.New(slog.NewJSONHandler(&logs, nil))

				if err := d.SyncYAMLModels(ctx, yamlEntry("openai", home, tc.apiKey), encKey, log); err != nil {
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

				var stored string
				if tc.adminMove != "" {
					stored = "ciphertext-for-the-other-server"
					if _, err := d.UpdateModel(ctx, m.ID, UpdateModelParams{BaseURL: &tc.adminMove, APIKeyEncrypted: &stored}); err != nil {
						t.Fatalf("UpdateModel: %v", err)
					}
					if _, err := d.UpdateDeployment(ctx, dep.ID, UpdateDeploymentParams{BaseURL: &tc.adminMove, APIKeyEncrypted: &stored}); err != nil {
						t.Fatalf("UpdateDeployment: %v", err)
					}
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
					wantLines := 0
					if tc.wantWarn && run == 0 {
						wantLines = 2
					}
					if n := strings.Count(out, `"level":"WARN"`); n != wantLines {
						t.Errorf("run %d: %d warnings, want %d: %s", run+1, n, wantLines, out)
					}
					if wantLines > 0 && (!strings.Contains(out, `"model":"moving"`) || !strings.Contains(out, `"deployment":"dep"`)) {
						t.Errorf("run %d: warnings do not name the entries: %s", run+1, out)
					}
					if strings.Contains(out, "example.com") || strings.Contains(out, "ciphertext") {
						t.Errorf("run %d: warning leaks the URL or key: %s", run+1, out)
					}
				}
			})
		}
	})
}

// TestWriteWithoutYAMLKey_ConcurrentChange changes the row between the read and
// the write of the sync, as an admin request on another instance can.
func TestWriteWithoutYAMLKey_ConcurrentChange(t *testing.T) {
	t.Parallel()

	const (
		home  = "https://a.example.com"
		other = "https://b.example.com"
	)
	tests := []struct {
		name string
		// stored is the key of the row when the sync first reads it.
		stored *string
		// next is the base URL the YAML entry wants.
		next string
		// concurrent is applied after the first read.
		concurrent UpdateModelParams
	}{
		{
			name:       "moved with a new key while unchanged in yaml",
			stored:     ptr("old"),
			next:       home,
			concurrent: UpdateModelParams{BaseURL: ptr(other), APIKeyEncrypted: ptr("new")},
		},
		{
			name:       "key added while yaml moves the model",
			next:       other,
			concurrent: UpdateModelParams{APIKeyEncrypted: ptr("new")},
		},
	}

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		for _, tc := range tests {
			m, err := d.CreateModel(ctx, CreateModelParams{Name: tc.name, Provider: "openai", BaseURL: home, Source: "yaml"})
			if err != nil {
				t.Fatalf("CreateModel: %v", err)
			}
			if _, err := d.UpdateModel(ctx, m.ID, UpdateModelParams{APIKeyEncrypted: tc.stored}); err != nil {
				t.Fatalf("UpdateModel: %v", err)
			}

			reads := 0
			removed, err := writeWithoutYAMLKey(ctx, provider.NewDestination("openai", tc.next, ""),
				func(ctx context.Context) (storedDestination, error) {
					row, err := d.GetModel(ctx, m.ID)
					if err != nil {
						return storedDestination{}, err
					}
					if reads++; reads == 1 {
						if _, err := d.UpdateModel(ctx, m.ID, tc.concurrent); err != nil {
							return storedDestination{}, err
						}
					}
					return storedDestination{row.Provider, row.BaseURL, row.Region, row.APIKeyEncrypted != nil}, nil
				},
				func(ctx context.Context, clearKey bool, guard *DestinationGuard) error {
					_, err := d.UpdateModel(ctx, m.ID, UpdateModelParams{BaseURL: &tc.next, ClearAPIKey: clearKey, Guard: guard})
					return err
				})
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}

			got, err := d.GetModel(ctx, m.ID)
			if err != nil {
				t.Fatalf("GetModel: %v", err)
			}
			if !removed || got.APIKeyEncrypted != nil || got.BaseURL != tc.next || reads != 2 {
				t.Errorf("%s: removed = %v, key stored = %v, base url = %q, reads = %d",
					tc.name, removed, got.APIKeyEncrypted != nil, got.BaseURL, reads)
			}
		}
	})
}
