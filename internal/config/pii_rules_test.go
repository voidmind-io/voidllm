package config_test

import (
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestPIIRulesDefaults verifies that the rule families default to on, except
// IP address detection, and that explicit values override the defaults.
func TestPIIRulesDefaults(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, "voidllm.yaml", minimalValidYAMLWithPII(`
    enabled: true
`))
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	r := cfg.Settings.PII.Rules
	if !r.ChecksumsEnabled() || !r.GermanIDsEnabled() || !r.NamesEnabled() {
		t.Errorf("checksums/german_ids/names must default to true, got %v/%v/%v",
			r.ChecksumsEnabled(), r.GermanIDsEnabled(), r.NamesEnabled())
	}
	if r.IPAddressesEnabled() {
		t.Error("ip_addresses must default to false")
	}
}

// TestPIIRulesExplicit verifies that every rules key can be set explicitly.
func TestPIIRulesExplicit(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, "voidllm.yaml", minimalValidYAMLWithPII(`
    enabled: true
    rules:
      checksums: false
      german_ids: false
      names: false
      ip_addresses: true
`))
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	r := cfg.Settings.PII.Rules
	if r.ChecksumsEnabled() || r.GermanIDsEnabled() || r.NamesEnabled() {
		t.Errorf("explicit false ignored: %v/%v/%v", r.ChecksumsEnabled(), r.GermanIDsEnabled(), r.NamesEnabled())
	}
	if !r.IPAddressesEnabled() {
		t.Error("explicit ip_addresses: true ignored")
	}
}

// TestPIIGazetteerPacksValidate verifies that every pack name in
// KnownGazetteerPacks passes validation and an unknown name does not.
func TestPIIGazetteerPacksValidate(t *testing.T) {
	t.Parallel()

	for _, name := range config.KnownGazetteerPacks {
		path := writeTemp(t, "voidllm.yaml", minimalValidYAMLWithPII(`
    enabled: true
    gazetteer:
      enabled: true
      packs: ["`+name+`"]
`))
		if _, _, err := config.Load(path); err != nil {
			t.Errorf("pack %q: Load() unexpected error: %v", name, err)
		}
	}
	path := writeTemp(t, "voidllm.yaml", minimalValidYAMLWithPII(`
    enabled: true
    gazetteer:
      enabled: true
      packs: ["fr-surnames"]
`))
	if _, _, err := config.Load(path); err == nil {
		t.Error("unknown pack accepted")
	}
}

// TestPIISystemHint verifies the default and an explicit false.
func TestPIISystemHint(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		yaml string
		want bool
	}{
		{"default", "\n    enabled: true\n", true},
		{"explicit false", "\n    enabled: true\n    system_hint: false\n", false},
		{"explicit true", "\n    enabled: true\n    system_hint: true\n", true},
	} {
		path := writeTemp(t, "voidllm.yaml", minimalValidYAMLWithPII(tc.yaml))
		cfg, _, err := config.Load(path)
		if err != nil {
			t.Fatalf("%s: Load: %v", tc.name, err)
		}
		if got := cfg.Settings.PII.SystemHintEnabled(); got != tc.want {
			t.Errorf("%s: SystemHintEnabled = %v, want %v", tc.name, got, tc.want)
		}
	}
}
