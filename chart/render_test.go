package chart_test

import (
	"os/exec"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// renderConfig renders the chart with the given --set arguments and returns
// the parsed voidllm.yaml embedded in the ConfigMap.
func renderConfig(t *testing.T, sets ...string) map[string]any {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	args := []string{"template", "rel", "voidllm"}
	for _, s := range sets {
		args = append(args, "--set", s)
	}
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(out)))
	for {
		var doc struct {
			Kind string            `yaml:"kind"`
			Data map[string]string `yaml:"data"`
		}
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("no ConfigMap with voidllm.yaml found or invalid manifest: %v", err)
		}
		raw, ok := doc.Data["voidllm.yaml"]
		if doc.Kind != "ConfigMap" || !ok {
			continue
		}
		var cfg map[string]any
		if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatalf("embedded voidllm.yaml is invalid: %v\n%s", err, raw)
		}
		return cfg
	}
}

func TestEmbeddedConfigParses(t *testing.T) {
	cases := map[string][]string{
		"default":      nil,
		"redis":        {"redis.enabled=true"},
		"redis auth":   {"redis.enabled=true", "redis.auth.enabled=true", "redis.auth.password=abc123"},
		"external url": {"config.redis.url=redis://:p@r:6379"},
		"postgresql":   {"postgresql.enabled=true", "postgresql.auth.password=x"},
		"netpol":       {"networkPolicy.enabled=true"},
		"retention":    {"config.settings.retention.usageEvents=720h"},
	}
	for name, sets := range cases {
		t.Run(name, func(t *testing.T) {
			renderConfig(t, sets...)
		})
	}
}

func TestRedisURLNotInConfigMap(t *testing.T) {
	cfg := renderConfig(t, "config.redis.url=redis://:secret@r:6379")
	redis, ok := cfg["redis"].(map[string]any)
	if !ok {
		t.Fatalf("redis section missing: %v", cfg)
	}
	if got := redis["url"]; got != "${REDIS_URL}" {
		t.Fatalf("redis.url = %v, want ${REDIS_URL}", got)
	}
	if got := redis["key_prefix"]; got != "voidllm:" {
		t.Fatalf("redis.key_prefix = %v", got)
	}
}

func TestEmptyValuesAreOmitted(t *testing.T) {
	cfg := renderConfig(t,
		"config.server.proxy.readTimeout=",
		"config.cache.keyTTL=",
		"config.settings.mcp.callTimeout=",
		"config.logging.level=",
	)
	server := cfg["server"].(map[string]any)["proxy"].(map[string]any)
	if _, ok := server["read_timeout"]; ok {
		t.Errorf("read_timeout rendered despite empty value: %v", server["read_timeout"])
	}
	if _, ok := cfg["cache"].(map[string]any)["key_ttl"]; ok {
		t.Error("key_ttl rendered despite empty value")
	}
	mcp := cfg["settings"].(map[string]any)["mcp"].(map[string]any)
	if _, ok := mcp["call_timeout"]; ok {
		t.Error("call_timeout rendered despite empty value")
	}
	if _, ok := cfg["logging"].(map[string]any)["level"]; ok {
		t.Error("logging.level rendered despite empty value")
	}
	if got := server["write_timeout"]; got != "120s" {
		t.Errorf("write_timeout = %v, want 120s", got)
	}
}

func TestSSOAllowMissingEmailVerified(t *testing.T) {
	for name, c := range map[string]struct {
		sets []string
		want any
	}{
		"default": {nil, nil},
		"on":      {[]string{"config.settings.sso.allowMissingEmailVerified=true"}, true},
		// --reuse-values of an older release leaves the value out.
		"missing": {[]string{"config.settings.sso.allowMissingEmailVerified=null"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := renderConfig(t, append([]string{"config.settings.sso.enabled=true"}, c.sets...)...)
			settings, _ := cfg["settings"].(map[string]any)
			sso, ok := settings["sso"].(map[string]any)
			if !ok {
				t.Fatalf("no settings.sso in %v", cfg)
			}
			if got := sso["allow_missing_email_verified"]; got != c.want {
				t.Errorf("allow_missing_email_verified = %v, want %v", got, c.want)
			}
		})
	}
}
