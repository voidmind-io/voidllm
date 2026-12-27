package chart_test

import (
	"os/exec"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/voidmind-io/voidllm/internal/config"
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
	const enabled = "config: {settings: {sso: {enabled: true"
	for name, c := range map[string]struct {
		// value is the YAML of the setting; empty leaves it out.
		value string
		want  any
		fails bool
	}{
		"default":      {value: ""},
		"true":         {value: "true", want: true},
		"string true":  {value: `"true"`, want: true},
		"string TRUE":  {value: `"TRUE"`, want: true},
		"false":        {value: "false"},
		"string false": {value: `"False"`},
		// --reuse-values of an older release leaves the value out.
		"null":        {value: "null"},
		"empty":       {value: `""`},
		"no":          {value: `"no"`, fails: true},
		"off":         {value: `"off"`, fails: true},
		"zero":        {value: "0", fails: true},
		"string zero": {value: `"0"`, fails: true},
		"other word":  {value: "hunter2", fails: true},
		"list":        {value: "[hunter2]", fails: true},
		"empty list":  {value: "[]", fails: true},
		"map":         {value: "{a: hunter2}", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			values := enabled
			if c.value != "" {
				values += ", allowMissingEmailVerified: " + c.value
			}
			manifests, stderr, err := render(t, "voidllm", values+"}}}")
			if c.fails {
				const message = "config.settings.sso.allowMissingEmailVerified must be true or false"
				if err == nil || !strings.Contains(stderr, message) {
					t.Fatalf("want the render to fail with %q: %v\n%s", message, err, stderr)
				}
				if strings.Contains(stderr, "hunter2") {
					t.Errorf("the message holds the value:\n%s", stderr)
				}
				return
			}
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, stderr)
			}
			var cfg struct {
				Settings struct {
					SSO map[string]any `yaml:"sso"`
				} `yaml:"settings"`
			}
			if err := yaml.Unmarshal([]byte(configOf(t, manifests)), &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.Settings.SSO == nil {
				t.Fatal("no settings.sso")
			}
			if got := cfg.Settings.SSO["allow_missing_email_verified"]; got != c.want {
				t.Errorf("allow_missing_email_verified = %v, want %v", got, c.want)
			}
		})
	}
}

// allBlocks switches on what the fixtures of testdata/working leave empty, so
// that the template writes its conditional keys.
const allBlocks = `
config:
  server:
    trusted_proxies: [private]
    admin: {port: 8443, tls: {enabled: true, cert: /c, key: /k}}
  database: {driver: postgres, dsn: "postgres://u:p@db/v"}
  redis: {url: "redis://r:6379"}
  settings:
    bootstrap: {orgSlug: a}
    retention: {usageEvents: 1h, auditLogs: 1h, budgetAlertEvents: 1h, interval: 1h}
    audit: {enabled: true}
    circuitBreaker: {enabled: true}
    otel: {enabled: true}
    sso: {enabled: true, allowedDomains: [a.example], defaultOrg: a, allowMissingEmailVerified: true}
  models: [{name: m, provider: ollama, base_url: "http://o:11434/v1"}]
  mcpServers: [{name: s, alias: s, url: "https://mcp.example.com", auth_type: none}]
secrets: {license: lic}
`

// The application ignores a key it does not know, so a misspelled key of the
// chart silently does nothing. Decode the rendered file strictly.
func TestEmbeddedConfigHasOnlyKnownKeys(t *testing.T) {
	values := workingValues(t)
	values["all blocks"] = allBlocks
	// The files that set defaultOrg with SSO on, and the slug they set.
	orgSlugs := map[string]string{"all blocks": "a", "blocks-on.yaml": "sso-org"}
	for name, v := range values {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			manifests, stderr, err := render(t, "voidllm", v)
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, stderr)
			}
			raw := configOf(t, manifests)
			dec := yaml.NewDecoder(strings.NewReader(raw))
			dec.KnownFields(true)
			var cfg config.Config
			if err := dec.Decode(&cfg); err != nil {
				t.Errorf("%v\n%s", err, raw)
			}
			if got, want := cfg.Settings.SSO.DefaultOrgSlug, orgSlugs[name]; got != want {
				t.Errorf("DefaultOrgSlug = %q, want %q", got, want)
			}
		})
	}
}
