package config_test

// pii_ner_test.go covers settings.pii.ner: parsing, defaults and validation.

import (
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
)

// nerYAML returns a minimal valid config with the given settings.pii block
// content (indented under pii:).
func nerYAML(piiBlock string) string {
	return `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: aaaaaaaaaaaaaaaa
  usage:
    buffer_size: 100
  pii:
` + piiBlock
}

func TestPIINERConfig_Defaults(t *testing.T) {
	t.Parallel()
	cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", minimalValidYAML()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	n := cfg.Settings.PII.NER
	if n.Enabled {
		t.Error("NER is enabled by default")
	}
	if n.Binary != "voidllm-ner" || n.ModelKind != "tokcls" || n.MinScore != 0.5 || n.Timeout != 2*time.Second ||
		n.CommonWordMinScore != 0.9 || n.Cache.TTL != 10*time.Minute || n.Cache.MaxEntries != 100_000 || !n.Cache.IsEnabled() {
		t.Errorf("defaults = %+v", n)
	}
	if !n.ContextRuleEnabled() || len(n.NeverMask) != 0 {
		t.Errorf("context_rule must default to on and never_mask to empty: %+v", n)
	}
	if strings.Join(n.Labels, ",") != "PERSON,ORG,LOCATION,ADDRESS" {
		t.Errorf("labels = %v", n.Labels)
	}
}

func TestPIINERConfig_Parse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", nerYAML(`
    enabled: true
    ner:
      enabled: true
      binary: /opt/voidllm-ner
      model_dir: `+dir+`
      model_file: model_quantized.onnx
      model_kind: gliner
      ort_dir: /opt/ort
      labels: [PERSON, ORG]
      min_score: 0.6
      workers: 2
      threads: 3
      timeout: 5s
      socket_dir: /var/lib/voidllm/ner
      cache:
        enabled: false
        ttl: 1m
        max_entries: 50
      common_word_min_score: 0.95
      never_mask: [Sir, "Frank Feedback"]
      context_rule: false
`)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	n := cfg.Settings.PII.NER
	if !n.Enabled || n.Binary != "/opt/voidllm-ner" || n.ModelDir != dir || n.ModelFile != "model_quantized.onnx" ||
		n.ModelKind != "gliner" || n.ORTDir != "/opt/ort" || n.MinScore != 0.6 || n.Workers != 2 || n.Threads != 3 ||
		n.Timeout != 5*time.Second || n.SocketDir != "/var/lib/voidllm/ner" || n.Cache.IsEnabled() ||
		n.Cache.TTL != time.Minute || n.Cache.MaxEntries != 50 || n.CommonWordMinScore != 0.95 {
		t.Errorf("parsed = %+v", n)
	}
	if strings.Join(n.NeverMask, "|") != "Sir|Frank Feedback" || n.ContextRuleEnabled() {
		t.Errorf("never_mask %v, context_rule %v", n.NeverMask, n.ContextRuleEnabled())
	}
	if strings.Join(n.Labels, ",") != "PERSON,ORG" {
		t.Errorf("labels = %v", n.Labels)
	}
}

func TestPIINERConfig_Validation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := writeTemp(t, "afile", "x")
	base := func(extra string) string {
		return nerYAML(`
    enabled: true
    ner:
      enabled: true
      model_dir: ` + dir + `
` + extra)
	}
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{"valid", base(""), ""},
		{"ner off is not validated", nerYAML("    enabled: true\n    ner:\n      enabled: false\n      model_kind: bogus\n"), ""},
		{"requires pii", nerYAML("    enabled: false\n    ner:\n      enabled: true\n      model_dir: " + dir + "\n"), "requires settings.pii.enabled"},
		{"default catalog model", nerYAML("    enabled: true\n    ner:\n      enabled: true\n"), ""},
		{"catalog model by id", nerYAML("    enabled: true\n    ner:\n      enabled: true\n      model: gliner-multi-pii-v1\n      registry: registry.example.com:5000\n      model_cache_dir: " + dir + "\n"), ""},
		{"unknown catalog model", nerYAML("    enabled: true\n    ner:\n      enabled: true\n      model: nope\n"), "unknown ner model"},
		{"model and model dir are exclusive", base("      model: gliner-multi-pii-v1\n"), "exclusive"},
		{"model file needs model dir", nerYAML("    enabled: true\n    ner:\n      enabled: true\n      model_file: x.onnx\n"), "model_file requires"},
		{"registry with scheme", nerYAML("    enabled: true\n    ner:\n      enabled: true\n      registry: https://example.com\n"), "registry must be"},
		{"cache dir must be absolute", nerYAML("    enabled: true\n    ner:\n      enabled: true\n      model_cache_dir: relative/dir\n"), "absolute"},
		{"registry with model dir", base("      registry: registry.example.com\n"), "only apply to a catalog model"},
		{"labels unsupported by model", nerYAML("    enabled: true\n    ner:\n      enabled: true\n      labels: [ADDRESS]\n"), "supports none"},
		{"model dir does not exist", nerYAML("    enabled: true\n    ner:\n      enabled: true\n      model_dir: " + dir + "/nope\n"), "settings.pii.ner.model_dir"},
		{"model dir is a file", nerYAML("    enabled: true\n    ner:\n      enabled: true\n      model_dir: " + file + "\n"), "is not a directory"},
		{"bad kind", base("      model_kind: onnx\n"), "model_kind"},
		{"min score zero is the default", base("      min_score: 0\n"), ""},
		{"min score too high", base("      min_score: 1.5\n"), "min_score"},
		{"min score negative", base("      min_score: -0.1\n"), "min_score"},
		{"common word score below min", base("      min_score: 0.8\n      common_word_min_score: 0.7\n"), "common_word_min_score"},
		{"common word score above one", base("      common_word_min_score: 1.1\n"), "common_word_min_score"},
		{"unknown label", base("      labels: [PERSON, EMAIL]\n"), "labels[1]"},
		{"negative workers", base("      workers: -1\n"), "workers"},
		{"negative threads", base("      threads: -1\n"), "threads"},
		{"timeout too long", base("      timeout: 5m\n"), "timeout"},
		{"negative timeout", base("      timeout: -1s\n"), "timeout"},
		{"negative ttl", base("      cache:\n        ttl: -1s\n"), "cache.ttl"},
		{"negative max entries", base("      cache:\n        max_entries: -5\n"), "cache.max_entries"},
		{"never_mask valid", base("      never_mask: [Sir, \"Frank Feedback\"]\n"), ""},
		{"never_mask empty entry", base("      never_mask: [Sir, \"  \"]\n"), "never_mask[1]"},
		{"never_mask too long", base("      never_mask: [" + strings.Repeat("x", 101) + "]\n"), "never_mask[0]"},
		{"never_mask too many", base("      never_mask: [" + strings.TrimSuffix(strings.Repeat("a, ", 1001), ", ") + "]\n"), "at most 1000"},
		{"cache off, bad ttl is not validated", base("      cache:\n        enabled: false\n        ttl: -1s\n"), ""},
		{"cache off, bad max entries is not validated", base("      cache:\n        enabled: false\n        max_entries: -5\n"), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := config.Load(writeTemp(t, "voidllm.yaml", tc.yaml))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}
