package db

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/pkg/crypto"
)

// wantStoredKey fails unless stored is the encryption of want bound to aad.
func wantStoredKey(t *testing.T, stored *string, encKey []byte, aad, want string) {
	t.Helper()
	if stored == nil {
		t.Fatalf("no api key stored for %s", aad)
	}
	got, err := crypto.DecryptString(*stored, encKey, []byte(aad))
	if err != nil {
		t.Fatalf("decrypt %s: %v", aad, err)
	}
	if got != want {
		t.Errorf("stored key of %s does not match", aad)
	}
}

func TestCreate_SealAPIKey(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		var sealedFor string
		seal := func(id string) (string, error) {
			sealedFor = id
			return "ciphertext", nil
		}
		sealErr := errors.New("seal failed")
		failing := func(string) (string, error) { return "", sealErr }

		params := CreateModelParams{Name: "sealed", Provider: "openai", BaseURL: "https://a.example.com", Source: "api"}
		params.SealAPIKey = failing
		if _, err := d.CreateModel(ctx, params); !errors.Is(err, sealErr) {
			t.Fatalf("CreateModel with a failing sealer: err = %v", err)
		}
		if _, err := d.GetModelByName(ctx, "sealed"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("model left behind: err = %v", err)
		}
		params.SealAPIKey = seal
		m, err := d.CreateModel(ctx, params)
		if err != nil {
			t.Fatalf("CreateModel: %v", err)
		}
		if sealedFor != m.ID || m.APIKeyEncrypted == nil || *m.APIKeyEncrypted != "ciphertext" {
			t.Errorf("sealed for %q, row %q, key stored = %v", sealedFor, m.ID, m.APIKeyEncrypted != nil)
		}

		depParams := CreateDeploymentParams{ModelID: m.ID, Name: "sealed", Provider: "openai", BaseURL: "https://a.example.com"}
		depParams.SealAPIKey = failing
		if _, err := d.CreateDeployment(ctx, depParams); !errors.Is(err, sealErr) {
			t.Fatalf("CreateDeployment with a failing sealer: err = %v", err)
		}
		if deps, err := d.ListDeployments(ctx, m.ID); err != nil || len(deps) != 0 {
			t.Fatalf("deployments = %d, err = %v, want none", len(deps), err)
		}
		depParams.SealAPIKey = seal
		dep, err := d.CreateDeployment(ctx, depParams)
		if err != nil {
			t.Fatalf("CreateDeployment: %v", err)
		}
		if sealedFor != dep.ID || dep.APIKeyEncrypted == nil || *dep.APIKeyEncrypted != "ciphertext" {
			t.Errorf("sealed for %q, row %q, key stored = %v", sealedFor, dep.ID, dep.APIKeyEncrypted != nil)
		}
	})
}

// TestSyncYAMLModels_Keys covers the keys of YAML-sourced entries: they are
// stored with the new row, and a later sync without a key keeps them while the
// server stays the same.
func TestSyncYAMLModels_Keys(t *testing.T) {
	t.Parallel()

	encKey := make([]byte, 32)
	models := func(baseURL, key, depKey string) []config.ModelConfig {
		return []config.ModelConfig{{
			Name: "from-yaml", Provider: "openai", BaseURL: baseURL, APIKey: key,
			Deployments: []config.DeploymentConfig{{Name: "dep", Provider: "openai", BaseURL: baseURL, APIKey: depKey}},
		}}
	}

	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()

		if err := d.SyncYAMLModels(ctx, models("https://a.example.com", "model-key", ""), []byte("short"), slog.Default()); err == nil {
			t.Fatal("sync with an unusable encryption key succeeded")
		}
		if _, err := d.GetModelByName(ctx, "from-yaml"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("model left behind: err = %v", err)
		}

		for _, step := range []struct{ baseURL, key, depKey string }{
			{"https://a.example.com", "model-key", "dep-key"},
			{"https://a.example.com/v1", "", ""},
		} {
			if err := d.SyncYAMLModels(ctx, models(step.baseURL, step.key, step.depKey), encKey, slog.Default()); err != nil {
				t.Fatalf("sync %s: %v", step.baseURL, err)
			}
			m, err := d.GetModelByName(ctx, "from-yaml")
			if err != nil {
				t.Fatalf("GetModelByName: %v", err)
			}
			deps, err := d.ListDeployments(ctx, m.ID)
			if err != nil || len(deps) != 1 {
				t.Fatalf("deployments = %d, err = %v, want 1", len(deps), err)
			}
			if m.BaseURL != step.baseURL || deps[0].BaseURL != step.baseURL {
				t.Errorf("base urls = %q, %q, want %q", m.BaseURL, deps[0].BaseURL, step.baseURL)
			}
			wantStoredKey(t, m.APIKeyEncrypted, encKey, "model:"+m.ID, "model-key")
			wantStoredKey(t, deps[0].APIKeyEncrypted, encKey, "deployment:"+deps[0].ID, "dep-key")
		}
	})
}
