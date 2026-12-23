package app

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
)

// The report identifies the model, never where it lies.
func TestPIINameModel(t *testing.T) {
	t.Parallel()
	catalog, err := modelstore.LookupModel(modelstore.DefaultModelID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	tests := []struct {
		name string
		cfg  config.PIINERConfig
		want admin.PIINameModel
	}{
		{"off", config.PIINERConfig{Model: modelstore.DefaultModelID}, admin.PIINameModel{}},
		{"catalog", config.PIINERConfig{Enabled: true, Model: modelstore.DefaultModelID, Registry: "mirror.internal"},
			admin.PIINameModel{Source: "catalog", ID: modelstore.DefaultModelID, Digest: catalog.Digest, RunsAs: "process_group"}},
		{"custom", config.PIINERConfig{Enabled: true, ModelDir: "/srv/models/private"},
			admin.PIINameModel{Source: "custom", RunsAs: "process_group"}},
		{"sidecar catalog", config.PIINERConfig{Enabled: true, Mode: "sidecar", Model: modelstore.DefaultModelID},
			admin.PIINameModel{Source: "catalog", ID: modelstore.DefaultModelID, Digest: catalog.Digest, RunsAs: "own_service"}},
		{"remote custom", config.PIINERConfig{Enabled: true, Mode: "remote", ModelSHA256: strings.Repeat("a", 64)},
			admin.PIINameModel{Source: "custom", RunsAs: "own_service"}},
		{"unknown id", config.PIINERConfig{Enabled: true, Model: "nope"}, admin.PIINameModel{Source: "catalog", RunsAs: "process_group"}},
	}
	for _, tt := range tests {
		if got := piiNameModel(config.PIIConfig{NER: tt.cfg}); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

// The engine describes its detectors by counts and shipped pack ids, and only
// what it really loaded.
func TestBuildPIIEngine_Inventory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "own.txt"), []byte("# type: ORG\nAcme Secret\n"), 0o600); err != nil {
		t.Fatalf("write list: %v", err)
	}
	on := true
	cfg := config.PIIConfig{
		Enabled:  &on,
		Patterns: []config.PIIPatternConfig{{Type: "X", Regexp: `X\d+`}},
		Gazetteer: config.PIIGazetteerConfig{
			Enabled: &on, Packs: []string{"de-cities", "company-forms"}, Dirs: []string{dir},
			Terms: []config.PIIGazetteerTermConfig{{Type: "ORG", Values: []string{"Zeta"}}, {Type: "ORG"}},
		},
	}
	build := func() pii.Inventory {
		t.Helper()
		engine, err := buildPIIEngine(bytes.Repeat([]byte{7}, 32), cfg, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		return engine.Inventory()
	}
	got := build()
	if got.CustomPatterns != 1 || got.CustomWordLists != 2 || !slices.Equal(got.WordListPacks, []string{"company-forms", "de-cities"}) {
		t.Errorf("inventory = %+v", got)
	}
	cfg.Enabled = nil
	if off := build(); off.CustomPatterns != 0 || off.CustomWordLists != 0 || len(off.WordListPacks) != 0 {
		t.Errorf("inventory with PII off = %+v", off)
	}
}
