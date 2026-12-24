package db

import (
	"context"
	"errors"
	"testing"
)

func TestUpdate_DestinationGuard(t *testing.T) {
	t.Parallel()

	forEachDialect(t, func(t *testing.T, d *DB) {
		testDestinationGuard(t, d)
	})
}

func testDestinationGuard(t *testing.T, d *DB) {
	t.Helper()

	ctx := context.Background()
	m := mustCreateModel(t, d, "guarded-model")
	dep := mustCreateDeployment(t, d, CreateDeploymentParams{
		ModelID: m.ID, Name: "guarded-dep", Provider: "openai", BaseURL: "https://a.example.com",
	})
	key, url := "ciphertext", "https://moved.example.com"

	// Both targets apply the same guard; update writes through it and returns the
	// stored base url and key.
	targets := []struct {
		name            string
		provider        string
		baseURL, region string
		update          func(id string, url, key *string, g *DestinationGuard) error
		id              string
		read            func() (string, *string)
	}{
		{
			name: "model", provider: m.Provider, baseURL: m.BaseURL, region: m.Region, id: m.ID,
			update: func(id string, url, key *string, g *DestinationGuard) error {
				_, err := d.UpdateModel(ctx, id, UpdateModelParams{BaseURL: url, APIKeyEncrypted: key, Guard: g})
				return err
			},
			read: func() (string, *string) {
				got, err := d.GetModel(ctx, m.ID)
				if err != nil {
					t.Fatalf("GetModel: %v", err)
				}
				return got.BaseURL, got.APIKeyEncrypted
			},
		},
		{
			name: "deployment", provider: dep.Provider, baseURL: dep.BaseURL, region: dep.Region, id: dep.ID,
			update: func(id string, url, key *string, g *DestinationGuard) error {
				_, err := d.UpdateDeployment(ctx, id, UpdateDeploymentParams{BaseURL: url, APIKeyEncrypted: key, Guard: g})
				return err
			},
			read: func() (string, *string) {
				got, err := d.GetDeployment(ctx, dep.ID)
				if err != nil {
					t.Fatalf("GetDeployment: %v", err)
				}
				return got.BaseURL, got.APIKeyEncrypted
			},
		},
	}

	for _, tc := range targets {
		t.Run(tc.name, func(t *testing.T) {
			current := DestinationGuard{Provider: tc.provider, BaseURL: tc.baseURL, Region: tc.region}

			stale := []DestinationGuard{current, current, current}
			stale[0].Provider = "other"
			stale[1].BaseURL = "https://stale.example.com"
			stale[2].Region = "us-east-1"
			for _, g := range stale {
				if err := tc.update(tc.id, &url, &key, &g); !errors.Is(err, ErrDestinationChanged) {
					t.Errorf("guard %+v: err = %v, want ErrDestinationChanged", g, err)
				}
			}
			if gotURL, gotKey := tc.read(); gotURL != tc.baseURL || gotKey != nil {
				t.Fatalf("row changed by a rejected update: url = %q, key stored = %v", gotURL, gotKey != nil)
			}

			if err := tc.update(tc.id, nil, &key, &current); err != nil {
				t.Fatalf("matching guard: %v", err)
			}

			noKey := current
			noKey.NoAPIKey = true
			if err := tc.update(tc.id, &url, nil, &noKey); !errors.Is(err, ErrDestinationChanged) {
				t.Errorf("NoAPIKey with a stored key: err = %v, want ErrDestinationChanged", err)
			}
			if gotURL, _ := tc.read(); gotURL != tc.baseURL {
				t.Errorf("url = %q after a rejected update, want %q", gotURL, tc.baseURL)
			}

			if err := tc.update("missing", &url, nil, &current); !errors.Is(err, ErrNotFound) {
				t.Errorf("unknown id: err = %v, want ErrNotFound", err)
			}
		})
	}
}
