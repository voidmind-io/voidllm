package app

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/api/admin"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii/ner"
)

// The report identifies the model, never where it lies.
func TestPIINameModel(t *testing.T) {
	t.Parallel()
	catalog, err := ner.LookupModel(ner.DefaultModelID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	tests := []struct {
		name string
		cfg  config.PIINERConfig
		want admin.PIINameModel
	}{
		{"off", config.PIINERConfig{Model: ner.DefaultModelID}, admin.PIINameModel{}},
		{"catalog", config.PIINERConfig{Enabled: true, Model: ner.DefaultModelID, Registry: "mirror.internal"},
			admin.PIINameModel{Source: "catalog", ID: ner.DefaultModelID, Digest: catalog.Digest}},
		{"custom", config.PIINERConfig{Enabled: true, ModelDir: "/srv/models/private"},
			admin.PIINameModel{Source: "custom"}},
		{"unknown id", config.PIINERConfig{Enabled: true, Model: "nope"}, admin.PIINameModel{Source: "catalog"}},
	}
	for _, tt := range tests {
		if got := piiNameModel(config.PIIConfig{NER: tt.cfg}); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.name, got, tt.want)
		}
	}
}
