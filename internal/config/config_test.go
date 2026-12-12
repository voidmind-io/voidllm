package config_test

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
)

// minimalValidYAML returns a YAML string that satisfies all validation
// rules. Individual tests override specific fields to trigger errors.
func minimalValidYAML() string {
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
`
}

// writeTemp writes content to a file inside t.TempDir() and returns its path.
func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writeTemp: %v", err)
	}
	return path
}

// ---- interpolateEnv --------------------------------------------------------
// interpolateEnv is unexported so we exercise it through Load.
// We embed env-var references inside the api_key field of a model entry
// (which has no validation constraint) so the YAML remains otherwise valid.

func modelWithAPIKey(expr string) string {
	return fmt.Sprintf(`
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
models:
  - name: gpt-4o
    provider: openai
    base_url: https://api.openai.com
    api_key: "%s"
`, expr)
}

func TestInterpolateEnv(t *testing.T) {
	// t.Setenv is used in subtests; parallel is not allowed with t.Setenv.

	tests := []struct {
		name    string
		expr    string // the expression placed in api_key
		envKey  string // env var to set (empty = don't set)
		envVal  string // value to set
		wantKey string // expected resolved api_key value
	}{
		{
			name:    "set var replaced",
			expr:    "${MY_API_KEY}",
			envKey:  "MY_API_KEY",
			envVal:  "sk-live-1234",
			wantKey: "sk-live-1234",
		},
		{
			name:    "unset var replaced with empty string",
			expr:    "${UNSET_VAR_XYZ}",
			envKey:  "",
			wantKey: "",
		},
		{
			name:    "fallback syntax with set var uses var value",
			expr:    "${MY_KEY2:-defaultval}",
			envKey:  "MY_KEY2",
			envVal:  "actual",
			wantKey: "actual",
		},
		{
			name:    "fallback syntax with unset var uses fallback",
			expr:    "${MISSING_KEY_ABC:-fallback}",
			envKey:  "",
			wantKey: "fallback",
		},
		{
			name:    "fallback syntax with empty var uses fallback",
			expr:    "${EMPTY_KEY_ABC:-fallback}",
			envKey:  "EMPTY_KEY_ABC",
			envVal:  "",
			wantKey: "fallback",
		},
		{
			name:    "no vars in string unchanged",
			expr:    "literal-key-value",
			envKey:  "",
			wantKey: "literal-key-value",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Cannot use t.Parallel() here because t.Setenv requires sequential execution.
			if tc.envKey != "" {
				t.Setenv(tc.envKey, tc.envVal)
			}

			path := writeTemp(t, "voidllm.yaml", modelWithAPIKey(tc.expr))
			cfg, _, err := config.Load(path)
			if err != nil {
				t.Fatalf("Load() unexpected error: %v", err)
			}
			if len(cfg.Models) == 0 {
				t.Fatal("expected at least one model")
			}
			if got := cfg.Models[0].APIKey; got != tc.wantKey {
				t.Errorf("api_key = %q, want %q", got, tc.wantKey)
			}
		})
	}
}

func TestInterpolateEnvMultipleVars(t *testing.T) {
	// t.Setenv requires sequential execution; no t.Parallel() here.
	t.Setenv("HOST_PART", "api.openai.com")
	t.Setenv("SCHEME_PART", "https")

	yaml := `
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
models:
  - name: gpt-4o
    provider: openai
    base_url: "${SCHEME_PART}://${HOST_PART}"
`
	path := writeTemp(t, "voidllm.yaml", yaml)
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	want := "https://api.openai.com"
	if got := cfg.Models[0].BaseURL; got != want {
		t.Errorf("base_url = %q, want %q", got, want)
	}
}

// ---- setDefaults (exercised via Load with minimal config) ------------------

func TestSetDefaults(t *testing.T) {
	t.Parallel()

	// Load a config that sets nothing except the required fields so that
	// every default-filling branch is exercised.
	path := writeTemp(t, "voidllm.yaml", minimalValidYAML())
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	tests := []struct {
		name string
		got  any
		want any
	}{
		{"proxy port", cfg.Server.Proxy.Port, 8080},
		{"proxy read timeout", cfg.Server.Proxy.ReadTimeout, 30 * time.Second},
		{"proxy write timeout", cfg.Server.Proxy.WriteTimeout, 120 * time.Second},
		{"proxy idle timeout", cfg.Server.Proxy.IdleTimeout, 60 * time.Second},
		{"database driver", cfg.Database.Driver, "sqlite"},
		{"database dsn", cfg.Database.DSN, "voidllm.db"},
		// Pool defaults are only applied for postgres; sqlite pins to 1 conn in db.Open.
		{"database max open conns", cfg.Database.MaxOpenConns, 0},
		{"database max idle conns", cfg.Database.MaxIdleConns, 0},
		{"database conn max lifetime", cfg.Database.ConnMaxLifetime, time.Duration(0)},
		{"cache key ttl", cfg.Cache.KeyTTL, 30 * time.Second},
		{"cache model ttl", cfg.Cache.ModelTTL, 60 * time.Second},
		{"cache alias ttl", cfg.Cache.AliasTTL, 60 * time.Second},
		{"redis key prefix", cfg.Redis.KeyPrefix, "voidllm:"},
		{"usage buffer size", cfg.Settings.Usage.BufferSize, 100}, // set explicitly in minimal YAML
		{"usage flush interval", cfg.Settings.Usage.FlushInterval, 5 * time.Second},
		{"soft limit threshold", cfg.Settings.GetSoftLimitThreshold(), 0.9},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.got != tc.want {
				t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
			}
		})
	}
}

func TestSetDefaults_DropOnFullNilIsTrue(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, "voidllm.yaml", minimalValidYAML())
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if !cfg.Settings.Usage.ShouldDropOnFull() {
		t.Error("ShouldDropOnFull() = false when drop_on_full not set, want true")
	}
}

func TestSetDefaults_TokenCountingNilIsEnabled(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, "voidllm.yaml", minimalValidYAML())
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if !cfg.Settings.TokenCounting.IsEnabled() {
		t.Error("IsEnabled() = false when enabled not set, want true")
	}
}

func TestSetDefaults_ExplicitDropOnFullFalse(t *testing.T) {
	t.Parallel()

	yaml := `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: aaaaaaaaaaaaaaaa
  usage:
    buffer_size: 50
    drop_on_full: false
`
	path := writeTemp(t, "voidllm.yaml", yaml)
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.Settings.Usage.ShouldDropOnFull() {
		t.Error("ShouldDropOnFull() = true, want false when drop_on_full: false is set")
	}
}

// ---- validate --------------------------------------------------------------

func TestValidate(t *testing.T) {
	t.Parallel()

	// baseModel is a valid model entry reused across cases.
	validModel := `
  - name: gpt-4o
    provider: openai
    base_url: https://api.openai.com
`

	tests := []struct {
		name        string
		yaml        string
		wantErr     bool
		errContains string
	}{
		{
			name:    "valid config no error",
			yaml:    minimalValidYAML(),
			wantErr: false,
		},
		{
			// Port 0 is filled by setDefaults to 8080 before validation runs,
			// so it never produces an error via Load. A negative port (-1)
			// bypasses the default (only 0 is defaulted) and triggers the error.
			name: "proxy port negative error",
			yaml: `
server:
  proxy:
    port: -1
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "server.proxy.port",
		},
		{
			name: "proxy port 65536 error",
			yaml: `
server:
  proxy:
    port: 65536
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "server.proxy.port",
		},
		{
			name: "admin port 65536 error",
			yaml: `
server:
  proxy:
    port: 8080
  admin:
    port: 65536
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "server.admin.port",
		},
		{
			name: "admin port 0 is ok",
			yaml: `
server:
  proxy:
    port: 8080
  admin:
    port: 0
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr: false,
		},
		{
			name: "TLS enabled empty cert error",
			yaml: `
server:
  proxy:
    port: 8080
  admin:
    tls:
      enabled: true
      key: /path/to/key.pem
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "server.admin.tls.cert",
		},
		{
			name: "TLS enabled empty key error",
			yaml: `
server:
  proxy:
    port: 8080
  admin:
    tls:
      enabled: true
      cert: /path/to/cert.pem
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "server.admin.tls.key",
		},
		{
			name: "database driver mysql error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: mysql
  dsn: root@tcp(localhost)/voidllm
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "database.driver",
		},
		{
			// An empty DSN in YAML is filled by setDefaults to "voidllm.db"
			// before validation runs, so the empty-DSN validation branch is
			// unreachable via Load(). Verify that the default is applied and
			// no error is returned.
			name: "database dsn empty gets defaulted no error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: ""
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr: false,
		},
		{
			name: "model with empty name error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
models:
  - name: ""
    provider: openai
    base_url: https://api.openai.com
`,
			wantErr:     true,
			errContains: "models[0].name",
		},
		{
			name: "model with empty base_url error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
models:
  - name: gpt-4o
    provider: openai
    base_url: ""
`,
			wantErr:     true,
			errContains: "models[0].base_url",
		},
		{
			name: "model with non-http base_url error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
models:
  - name: gpt-4o
    provider: openai
    base_url: ftp://api.openai.com
`,
			wantErr:     true,
			errContains: "models[0].base_url",
		},
		{
			name: "model with invalid provider error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
models:
  - name: gpt-4o
    provider: notaprovider
    base_url: https://api.openai.com
`,
			wantErr:     true,
			errContains: "models[0].provider",
		},
		{
			name: "azure model without azure_deployment error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
models:
  - name: gpt-4
    provider: azure
    base_url: https://myresource.openai.azure.com
`,
			wantErr:     true,
			errContains: "models[0].azure_deployment",
		},
		{
			name: "duplicate model names error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
models:
  - name: gpt-4o
    provider: openai
    base_url: https://api.openai.com
  - name: gpt-4o
    provider: openai
    base_url: https://api.openai.com
`,
			wantErr:     true,
			errContains: "models[1].name",
		},
		{
			name: "model name containing reserved tombstone marker error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
models:
  - name: "gpt-4:deleted:0198c9a2-1111-7000-8000-000000000001"
    provider: openai
    base_url: https://api.openai.com
`,
			wantErr:     true,
			errContains: "models[0].name",
		},
		{
			name: "duplicate aliases across models error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
models:
  - name: gpt-4o
    provider: openai
    base_url: https://api.openai.com
    aliases: [smart]
  - name: claude-3
    provider: anthropic
    base_url: https://api.anthropic.com
    aliases: [smart]
`,
			wantErr:     true,
			errContains: "models[1].aliases",
		},
		{
			name: "encryption_key empty error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: ""
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "settings.encryption_key",
		},
		{
			name: "buffer_size 0 error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 0
`,
			// setDefaults sets buffer_size to 1000 when 0, so we must write a
			// negative value to trigger the error.
			wantErr: false, // 0 becomes 1000 via setDefaults; no error
		},
		{
			name: "buffer_size negative error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: -1
`,
			wantErr:     true,
			errContains: "settings.usage.buffer_size",
		},
		{
			name: "soft_limit_threshold 1.1 error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  soft_limit_threshold: 1.1
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "settings.soft_limit_threshold",
		},
		{
			name: "soft_limit_threshold negative error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  soft_limit_threshold: -0.1
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "settings.soft_limit_threshold",
		},
		{
			name: "valid config with models no error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: supersecretkey
  usage:
    buffer_size: 200
models:
` + validModel,
			wantErr: false,
		},
		{
			name: "write_timeout absurdly small positive value error",
			yaml: `
server:
  proxy:
    port: 8080
    write_timeout: 1ns
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "server.proxy.write_timeout",
		},
		{
			name: "write_timeout just under the 1s floor error",
			yaml: `
server:
  proxy:
    port: 8080
    write_timeout: 999ms
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr:     true,
			errContains: "server.proxy.write_timeout",
		},
		{
			name: "write_timeout at the 1s floor is ok",
			yaml: `
server:
  proxy:
    port: 8080
    write_timeout: 1s
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr: false,
		},
		{
			// write_timeout: 0 is defaulted to 120s by setDefaults before
			// validate runs, so it never reaches the floor check.
			name: "write_timeout zero gets defaulted no error",
			yaml: `
server:
  proxy:
    port: 8080
    write_timeout: 0s
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
`,
			wantErr: false,
		},
		{
			name: "retention usage_events negative error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
  retention:
    usage_events: -1h
`,
			wantErr:     true,
			errContains: "settings.retention.usage_events must be >= 0",
		},
		{
			name: "retention audit_logs negative error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
  retention:
    audit_logs: -1h
`,
			wantErr:     true,
			errContains: "settings.retention.audit_logs must be >= 0",
		},
		{
			name: "retention usage_events exceeds 10 years error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
  retention:
    usage_events: 87660h
`,
			wantErr:     true,
			errContains: "settings.retention.usage_events exceeds maximum",
		},
		{
			name: "retention audit_logs exceeds 10 years error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
  retention:
    audit_logs: 87660h
`,
			wantErr:     true,
			errContains: "settings.retention.audit_logs exceeds maximum",
		},
		{
			name: "retention interval below minimum when enabled error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
  retention:
    usage_events: 24h
    interval: 30s
`,
			wantErr:     true,
			errContains: "settings.retention.interval must be >=",
		},
		{
			name: "retention interval irrelevant when disabled no error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
  retention:
    usage_events: 0s
    audit_logs: 0s
    interval: 1ms
`,
			wantErr: false,
		},
		{
			name: "retention all zeros no error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
  retention:
    usage_events: 0s
    audit_logs: 0s
`,
			wantErr: false,
		},
		{
			name: "retention valid configuration no error",
			yaml: `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: voidllm.db
settings:
  encryption_key: key
  usage:
    buffer_size: 100
  retention:
    usage_events: 720h
    audit_logs: 2160h
    interval: 24h
`,
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := writeTemp(t, "voidllm.yaml", tc.yaml)
			_, _, err := config.Load(path)

			if tc.wantErr {
				if err == nil {
					t.Fatal("Load() expected error, got nil")
				}
				if tc.errContains != "" && !strings.Contains(err.Error(), tc.errContains) {
					t.Errorf("error %q does not contain %q", err.Error(), tc.errContains)
				}
			} else {
				if err != nil {
					t.Errorf("Load() unexpected error: %v", err)
				}
			}
		})
	}
}

// ---- validate — mcp_servers -------------------------------------------------

// minimalValidYAMLWithMCPServers returns a valid config YAML with the provided
// mcp_servers block appended. This avoids repeating all required fields in every
// MCP server test case.
func minimalValidYAMLWithMCPServers(mcpBlock string) string {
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
mcp_servers:
` + mcpBlock
}

func TestValidate_MCPServer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		yaml        string
		wantErr     bool
		errContains string
	}{
		{
			name: "valid MCP server config passes",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "GitHub MCP"
    alias: "github"
    url: "https://mcp.github.com"
    auth_type: "none"
`),
			wantErr: false,
		},
		{
			name: "missing name returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: ""
    alias: "github"
    url: "https://mcp.github.com"
    auth_type: "none"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].name",
		},
		{
			name: "missing alias returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "GitHub MCP"
    alias: ""
    url: "https://mcp.github.com"
    auth_type: "none"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].alias",
		},
		{
			name: "alias with uppercase characters returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "GitHub MCP"
    alias: "GitHub"
    url: "https://mcp.github.com"
    auth_type: "none"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].alias",
		},
		{
			name: "alias with spaces returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "GitHub MCP"
    alias: "has spaces"
    url: "https://mcp.github.com"
    auth_type: "none"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].alias",
		},
		{
			name: "reserved alias voidllm returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "VoidLLM MCP"
    alias: "voidllm"
    url: "https://mcp.example.com"
    auth_type: "none"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].alias",
		},
		{
			name: "duplicate aliases return error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "Server One"
    alias: "shared"
    url: "https://one.example.com"
    auth_type: "none"
  - name: "Server Two"
    alias: "shared"
    url: "https://two.example.com"
    auth_type: "none"
`),
			wantErr:     true,
			errContains: "mcp_servers[1].alias",
		},
		{
			name: "missing URL returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "GitHub MCP"
    alias: "github"
    url: ""
    auth_type: "none"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].url",
		},
		{
			name: "ftp URL scheme returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "FTP MCP"
    alias: "ftpserver"
    url: "ftp://mcp.example.com"
    auth_type: "none"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].url",
		},
		{
			name: "auth_type oauth without token_url is valid (auto-discovery)",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "OAuth MCP"
    alias: "oauthserver"
    url: "https://mcp.example.com"
    auth_type: "oauth"
    oauth_client_id: "clientid"
    oauth_client_secret: "secret"
`),
			wantErr: false,
		},
		{
			name: "auth_type oauth without client_id returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "OAuth MCP"
    alias: "oauthserver"
    url: "https://mcp.example.com"
    auth_type: "oauth"
    oauth_token_url: "https://auth.example.com/token"
    oauth_client_secret: "secret"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].oauth_client_id",
		},
		{
			name: "auth_type oauth without client_secret returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "OAuth MCP"
    alias: "oauthserver"
    url: "https://mcp.example.com"
    auth_type: "oauth"
    oauth_token_url: "https://auth.example.com/token"
    oauth_client_id: "clientid"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].oauth_client_secret",
		},
		{
			name: "auth_type oauth token_url must be https",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "OAuth MCP"
    alias: "oauthserver"
    url: "https://mcp.example.com"
    auth_type: "oauth"
    oauth_token_url: "http://auth.example.com/token"
    oauth_client_id: "clientid"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].oauth_token_url",
		},
		{
			name: "valid auth_type oauth",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "OAuth MCP"
    alias: "oauthserver"
    url: "https://mcp.example.com"
    auth_type: "oauth"
    oauth_token_url: "https://auth.example.com/token"
    oauth_client_id: "clientid"
    oauth_client_secret: "secret"
`),
			wantErr: false,
		},
		{
			name: "auth_type header without auth_header returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "Header MCP"
    alias: "headerserver"
    url: "https://mcp.example.com"
    auth_type: "header"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].auth_header",
		},
		{
			name: "empty auth_type defaults to none and passes validation",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "Default Auth MCP"
    alias: "defaultauth"
    url: "https://mcp.example.com"
`),
			wantErr: false,
		},
		{
			name: "omitted protocol_version passes validation",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "No Pin MCP"
    alias: "no-pin"
    url: "https://mcp.example.com"
    auth_type: "none"
`),
			wantErr: false,
		},
		{
			name: "protocol_version auto is valid",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "Auto Pin MCP"
    alias: "auto-pin"
    url: "https://mcp.example.com"
    auth_type: "none"
    protocol_version: "auto"
`),
			wantErr: false,
		},
		{
			name: "protocol_version pinned to a supported revision is valid",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "Pinned MCP"
    alias: "pinned"
    url: "https://mcp.example.com"
    auth_type: "none"
    protocol_version: "2025-11-25"
`),
			wantErr: false,
		},
		{
			name: "protocol_version unrecognized date returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "Bad Pin MCP"
    alias: "bad-pin"
    url: "https://mcp.example.com"
    auth_type: "none"
    protocol_version: "1999-01-01"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].protocol_version",
		},
		{
			name: "protocol_version garbage string returns error",
			yaml: minimalValidYAMLWithMCPServers(`
  - name: "Garbage Pin MCP"
    alias: "garbage-pin"
    url: "https://mcp.example.com"
    auth_type: "none"
    protocol_version: "not-a-version"
`),
			wantErr:     true,
			errContains: "mcp_servers[0].protocol_version",
		},

		// ── Fallback max depth validation ────────────────────────────────────
		// Note: setDefaults converts 0 and negative values to 3 before
		// validation runs, so those cannot be tested as errors via Load().
		// Only the out-of-range upper bound (> 10) triggers a validation error.
		{
			name: "fallback_max_depth above 10 returns error",
			yaml: `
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
  fallback_max_depth: 11
`,
			wantErr:     true,
			errContains: "fallback_max_depth",
		},
		{
			name: "fallback_max_depth 1 is valid",
			yaml: `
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
  fallback_max_depth: 1
`,
			wantErr: false,
		},
		{
			name: "fallback_max_depth 10 is valid",
			yaml: `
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
  fallback_max_depth: 10
`,
			wantErr: false,
		},

		// ── Per-model fallback validation ────────────────────────────────────
		{
			name: "fallback to nonexistent model returns error",
			yaml: `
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
models:
  - name: model-a
    provider: openai
    base_url: https://api.openai.com
    fallback: does-not-exist
`,
			wantErr:     true,
			errContains: "not found",
		},
		{
			name: "fallback to self returns error",
			yaml: `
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
models:
  - name: model-a
    provider: openai
    base_url: https://api.openai.com
    fallback: model-a
`,
			wantErr:     true,
			errContains: "itself",
		},
		{
			name: "fallback cycle length 2 returns error",
			yaml: `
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
models:
  - name: model-a
    provider: openai
    base_url: https://api.openai.com
    fallback: model-b
  - name: model-b
    provider: openai
    base_url: https://api.openai.com
    fallback: model-a
`,
			wantErr:     true,
			errContains: "cycle",
		},
		{
			name: "fallback cycle length 3 returns error",
			yaml: `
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
models:
  - name: model-a
    provider: openai
    base_url: https://api.openai.com
    fallback: model-b
  - name: model-b
    provider: openai
    base_url: https://api.openai.com
    fallback: model-c
  - name: model-c
    provider: openai
    base_url: https://api.openai.com
    fallback: model-a
`,
			wantErr:     true,
			errContains: "cycle",
		},
		{
			name: "fallback chain no cycle is valid",
			yaml: `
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
models:
  - name: model-a
    provider: openai
    base_url: https://api.openai.com
    fallback: model-b
  - name: model-b
    provider: openai
    base_url: https://api.openai.com
    fallback: model-c
  - name: model-c
    provider: openai
    base_url: https://api.openai.com
`,
			wantErr: false,
		},
		{
			name: "fallback targets an alias resolves without error",
			yaml: `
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
models:
  - name: model-a
    provider: openai
    base_url: https://api.openai.com
    fallback: m-alias
  - name: model-b
    provider: openai
    base_url: https://api.openai.com
    aliases:
      - m-alias
`,
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := writeTemp(t, "voidllm.yaml", tc.yaml)
			_, _, err := config.Load(path)

			if tc.wantErr {
				if err == nil {
					t.Fatal("Load() expected error, got nil")
				}
				if tc.errContains != "" && !strings.Contains(err.Error(), tc.errContains) {
					t.Errorf("error %q does not contain %q", err.Error(), tc.errContains)
				}
			} else {
				if err != nil {
					t.Errorf("Load() unexpected error: %v", err)
				}
			}
		})
	}
}

// TestValidate_MCPAllowedOrigins verifies FIX D: settings.mcp.allowed_origins
// entries must be exactly scheme://host[:port], with no path component at
// all — not even a bare trailing "/". Browsers never send a trailing slash
// on the Origin header they generate (RFC 6454: an Origin is scheme, host,
// and port only), so an allowlist entry with one can never match a real
// request and would silently 403 every legitimate browser call.
func TestValidate_MCPAllowedOrigins(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		origin      string
		wantErr     bool
		errContains string
	}{
		{
			name:    "bare scheme://host is valid",
			origin:  "https://app.example.com",
			wantErr: false,
		},
		{
			name:    "scheme://host:port is valid",
			origin:  "https://app.example.com:8443",
			wantErr: false,
		},
		{
			name:        "trailing slash is rejected",
			origin:      "https://app.example.com/",
			wantErr:     true,
			errContains: "settings.mcp.allowed_origins[0]",
		},
		{
			name:        "a real path is rejected",
			origin:      "https://app.example.com/callback",
			wantErr:     true,
			errContains: "settings.mcp.allowed_origins[0]",
		},
		{
			name:        "missing scheme is rejected",
			origin:      "app.example.com",
			wantErr:     true,
			errContains: "settings.mcp.allowed_origins[0]",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			yaml := minimalValidYAML() + `
  mcp:
    allowed_origins:
      - "` + tc.origin + `"
`
			path := writeTemp(t, "voidllm.yaml", yaml)
			_, _, err := config.Load(path)

			if tc.wantErr {
				if err == nil {
					t.Fatal("Load() expected error, got nil")
				}
				if tc.errContains != "" && !strings.Contains(err.Error(), tc.errContains) {
					t.Errorf("error %q does not contain %q", err.Error(), tc.errContains)
				}
			} else {
				if err != nil {
					t.Errorf("Load() unexpected error: %v", err)
				}
			}
		})
	}
}

// TestValidate_MCPAllowedOrigins_NormalizesCase verifies FIX 4
// (docs/mcp-v2.md): settings.mcp.allowed_origins entries are normalized to
// lowercase scheme and host in place during validation, since RFC 6454
// defines both as case-insensitive. This keeps the in-memory allowlist
// uniform from the moment it is loaded, independent of
// mcpOriginMiddleware's own case-insensitive comparison (originEqualFold,
// internal/api/admin/mcp_origin.go) ever being reached at all.
func TestValidate_MCPAllowedOrigins_NormalizesCase(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "fully uppercase scheme and host are lowercased",
			input: "HTTPS://APP.EXAMPLE.COM",
			want:  "https://app.example.com",
		},
		{
			name:  "mixed-case scheme and host are lowercased",
			input: "HttpS://App.Example.Com",
			want:  "https://app.example.com",
		},
		{
			name:  "an already-lowercase entry is left unchanged",
			input: "https://app.example.com",
			want:  "https://app.example.com",
		},
		{
			name:  "port is preserved verbatim, only scheme/host are case-normalized",
			input: "HTTPS://App.Example.Com:8443",
			want:  "https://app.example.com:8443",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			yaml := minimalValidYAML() + `
  mcp:
    allowed_origins:
      - "` + tc.input + `"
`
			path := writeTemp(t, "voidllm.yaml", yaml)
			cfg, _, err := config.Load(path)
			if err != nil {
				t.Fatalf("Load() unexpected error: %v", err)
			}

			if len(cfg.Settings.MCP.AllowedOrigins) != 1 {
				t.Fatalf("AllowedOrigins = %v, want exactly one entry", cfg.Settings.MCP.AllowedOrigins)
			}
			if got := cfg.Settings.MCP.AllowedOrigins[0]; got != tc.want {
				t.Errorf("AllowedOrigins[0] = %q, want %q (validation must normalize case in place)", got, tc.want)
			}
		})
	}
}

func TestValidate_AllErrorsCollected(t *testing.T) {
	t.Parallel()

	// This config has multiple distinct validation errors simultaneously.
	yaml := `
server:
  proxy:
    port: 99999
  admin:
    port: 70000
    tls:
      enabled: true
database:
  driver: mysql
  dsn: ""
settings:
  encryption_key: ""
  usage:
    buffer_size: -5
  soft_limit_threshold: 2.0
models:
  - name: ""
    provider: notaprovider
    base_url: ""
`
	path := writeTemp(t, "voidllm.yaml", yaml)
	_, _, err := config.Load(path)
	if err == nil {
		t.Fatal("Load() expected error, got nil")
	}

	errStr := err.Error()
	expected := []string{
		"server.proxy.port",
		"server.admin.port",
		"server.admin.tls.cert",
		"server.admin.tls.key",
		"database.driver",
		"settings.encryption_key",
		"settings.usage.buffer_size",
		"settings.soft_limit_threshold",
		"models[0].name",
		"models[0].provider",
		"models[0].base_url",
	}

	for _, fragment := range expected {
		if !strings.Contains(errStr, fragment) {
			t.Errorf("error string missing %q\nfull error: %s", fragment, errStr)
		}
	}
}

// ---- Load — file finding ---------------------------------------------------

func TestLoad_ExplicitPath(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, "voidllm.yaml", minimalValidYAML())
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load(%q) unexpected error: %v", path, err)
	}
	if cfg == nil {
		t.Fatal("Load() returned nil config")
	}
}

func TestLoad_NonexistentExplicitPath(t *testing.T) {
	t.Parallel()

	_, _, err := config.Load("/nonexistent/path/voidllm.yaml")
	if err == nil {
		t.Fatal("Load() expected error for nonexistent path, got nil")
	}
}

func TestLoad_VoidllmConfigEnvVar(t *testing.T) {
	// t.Setenv requires sequential execution; no t.Parallel() here.
	path := writeTemp(t, "custom.yaml", minimalValidYAML())
	t.Setenv("VOIDLLM_CONFIG", path)

	cfg, _, err := config.Load("")
	if err != nil {
		t.Fatalf("Load(\"\") with VOIDLLM_CONFIG set: unexpected error: %v", err)
	}
	if cfg == nil {
		t.Fatal("Load() returned nil config")
	}
}

// isolateFromFilesystem changes into a fresh temp directory so that no
// ./voidllm.yaml is present, clears VOIDLLM_CONFIG, and also clears the two
// env-based secrets so each sub-test starts from a known baseline.
// It restores everything via t.Cleanup.
func isolateFromFilesystem(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	original, err := os.Getwd()
	if err != nil {
		t.Fatalf("isolateFromFilesystem: Getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("isolateFromFilesystem: Chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(original) })
	t.Setenv("VOIDLLM_CONFIG", "")
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", "")
	t.Setenv("VOIDLLM_ADMIN_KEY", "")
}

// TestLoad_NoPathNoEnvVarNoFile tests the new loadDefaults() fallback path.
// When no config file is found Load("") now calls loadDefaults(), which reads
// secrets from environment variables and runs validate(). Without an encryption
// key the validation error must mention "settings.encryption_key".
func TestLoad_NoPathNoEnvVarNoFile(t *testing.T) {
	// t.Setenv and os.Chdir require sequential execution; no t.Parallel() here.
	isolateFromFilesystem(t)

	_, _, err := config.Load("")
	if err == nil {
		t.Fatal("Load(\"\") with no encryption key: expected validation error, got nil")
	}
	if !strings.Contains(err.Error(), "settings.encryption_key") {
		t.Errorf("Load(\"\") error = %q, want it to mention %q", err.Error(), "settings.encryption_key")
	}
}

// TestLoad_FallbackToDefaultsWithEncryptionKey verifies that Load("") succeeds
// and returns a fully-defaulted Config (proxy port 8080) when no config file
// exists but VOIDLLM_ENCRYPTION_KEY is present in the environment.
func TestLoad_FallbackToDefaultsWithEncryptionKey(t *testing.T) {
	// t.Setenv and os.Chdir require sequential execution; no t.Parallel() here.
	isolateFromFilesystem(t)
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", "test-encryption-key-32chars-long!")

	cfg, _, err := config.Load("")
	if err != nil {
		t.Fatalf("Load(\"\") with VOIDLLM_ENCRYPTION_KEY set: unexpected error: %v", err)
	}
	if cfg == nil {
		t.Fatal("Load(\"\") returned nil config")
	}
	if cfg.Server.Proxy.Port != 8080 {
		t.Errorf("Server.Proxy.Port = %d, want 8080", cfg.Server.Proxy.Port)
	}
	if cfg.Settings.EncryptionKey != "test-encryption-key-32chars-long!" {
		t.Errorf("Settings.EncryptionKey = %q, want %q", cfg.Settings.EncryptionKey, "test-encryption-key-32chars-long!")
	}
}

// TestLoad_FallbackToDefaultsPicksUpAdminKey verifies that Load("") populates
// both Settings.EncryptionKey and Settings.AdminKey from the environment when
// no config file is present.
func TestLoad_FallbackToDefaultsPicksUpAdminKey(t *testing.T) {
	// t.Setenv and os.Chdir require sequential execution; no t.Parallel() here.
	isolateFromFilesystem(t)
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", "test-encryption-key-32chars-long!")
	t.Setenv("VOIDLLM_ADMIN_KEY", "vl_sa_testsecretadminkey")

	cfg, _, err := config.Load("")
	if err != nil {
		t.Fatalf("Load(\"\") with both env keys set: unexpected error: %v", err)
	}
	if cfg == nil {
		t.Fatal("Load(\"\") returned nil config")
	}
	if cfg.Settings.EncryptionKey != "test-encryption-key-32chars-long!" {
		t.Errorf("Settings.EncryptionKey = %q, want %q", cfg.Settings.EncryptionKey, "test-encryption-key-32chars-long!")
	}
	if cfg.Settings.AdminKey != "vl_sa_testsecretadminkey" {
		t.Errorf("Settings.AdminKey = %q, want %q", cfg.Settings.AdminKey, "vl_sa_testsecretadminkey")
	}
}

// ---- setDefaults — SchemaTTL pointer semantics -----------------------------

// ptrDuration returns a pointer to a time.Duration value. Used to set
// CodeModeConfig.SchemaTTL explicitly in tests.
func ptrDuration(d time.Duration) *time.Duration { return &d }

// minimalValidYAMLWithCodeMode returns a valid config YAML with code_mode
// enabled. Individual tests set or omit schema_ttl as needed.
func minimalValidYAMLWithCodeMode(codeModeBlock string) string {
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
  mcp:
    code_mode:
      enabled: true
` + codeModeBlock
}

// TestSetDefaults_SchemaTTL_NilDefaultsTo168h verifies that when CodeMode is
// enabled but schema_ttl is absent from YAML (nil pointer), setDefaults fills
// it in as 168h (7 days).
func TestSetDefaults_SchemaTTL_NilDefaultsTo168h(t *testing.T) {
	t.Parallel()

	// No schema_ttl key at all — SchemaTTL pointer stays nil after unmarshal.
	path := writeTemp(t, "voidllm.yaml", minimalValidYAMLWithCodeMode(""))
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.Settings.MCP.CodeMode.SchemaTTL == nil {
		t.Fatal("SchemaTTL is nil after setDefaults, want 168h")
	}
	if got := *cfg.Settings.MCP.CodeMode.SchemaTTL; got != 168*time.Hour {
		t.Errorf("*SchemaTTL = %v, want %v", got, 168*time.Hour)
	}
}

// TestSetDefaults_SchemaTTL_ExplicitZeroIsPreserved verifies that when
// schema_ttl is explicitly set to 0s in YAML the value is preserved as 0 after
// setDefaults — it must NOT be overwritten to the 168h default. This locks in
// the fix that distinguishes "absent" (nil → default) from "explicitly zero"
// (non-nil zero → keep as-is).
func TestSetDefaults_SchemaTTL_ExplicitZeroIsPreserved(t *testing.T) {
	t.Parallel()

	path := writeTemp(t, "voidllm.yaml", minimalValidYAMLWithCodeMode("      schema_ttl: 0s\n"))
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.Settings.MCP.CodeMode.SchemaTTL == nil {
		t.Fatal("SchemaTTL is nil after setDefaults, want explicit 0")
	}
	if got := *cfg.Settings.MCP.CodeMode.SchemaTTL; got != 0 {
		t.Errorf("*SchemaTTL = %v, want 0 (explicit zero must not be overwritten to 168h)", got)
	}
}

// TestSetDefaults_SchemaTTL_NilWhenCodeModeDisabled verifies that setDefaults
// does NOT fill in a SchemaTTL default when Code Mode is not enabled. The
// pointer stays nil, so any consumer that dereferences it (e.g. app.New) must
// guard against nil; see the regression for the startup panic in
// internal/app/app.go.
func TestSetDefaults_SchemaTTL_NilWhenCodeModeDisabled(t *testing.T) {
	t.Parallel()

	yaml := `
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
`
	path := writeTemp(t, "voidllm.yaml", yaml)
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.Settings.MCP.CodeMode.SchemaTTL != nil {
		t.Errorf("SchemaTTL = %v, want nil when Code Mode is disabled", *cfg.Settings.MCP.CodeMode.SchemaTTL)
	}
}

// ---- Load — full integration -----------------------------------------------

func TestLoad_FullConfig(t *testing.T) {
	// t.Setenv requires sequential execution; no t.Parallel() here.
	t.Setenv("OPENAI_API_KEY", "sk-test-openai")

	yaml := `
server:
  proxy:
    port: 9090
  admin:
    port: 9091
database:
  driver: postgres
  dsn: postgres://user:pass@localhost/voidllm
settings:
  encryption_key: supersecurekey123
  usage:
    buffer_size: 500
    flush_interval: 10s
  soft_limit_threshold: 0.8
models:
  - name: gpt-4o
    provider: openai
    base_url: https://api.openai.com
    api_key: "${OPENAI_API_KEY}"
    aliases:
      - smart
      - gpt4
    max_context_tokens: 128000
    pricing:
      input_per_1m: 2.50
      output_per_1m: 10.00
  - name: azure-gpt-4
    provider: azure
    base_url: https://myresource.openai.azure.com
    azure_deployment: my-gpt4-deployment
    azure_api_version: "2024-02-01"
    aliases:
      - fast
`
	path := writeTemp(t, "voidllm.yaml", yaml)
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	// Server
	if cfg.Server.Proxy.Port != 9090 {
		t.Errorf("proxy port = %d, want 9090", cfg.Server.Proxy.Port)
	}
	if cfg.Server.Admin.Port != 9091 {
		t.Errorf("admin port = %d, want 9091", cfg.Server.Admin.Port)
	}

	// Models
	if len(cfg.Models) != 2 {
		t.Fatalf("models count = %d, want 2", len(cfg.Models))
	}

	gpt4o := cfg.Models[0]
	if gpt4o.Name != "gpt-4o" {
		t.Errorf("model[0].Name = %q, want %q", gpt4o.Name, "gpt-4o")
	}
	if gpt4o.APIKey != "sk-test-openai" {
		t.Errorf("model[0].APIKey = %q, want %q", gpt4o.APIKey, "sk-test-openai")
	}
	if len(gpt4o.Aliases) != 2 || gpt4o.Aliases[0] != "smart" || gpt4o.Aliases[1] != "gpt4" {
		t.Errorf("model[0].Aliases = %v, want [smart gpt4]", gpt4o.Aliases)
	}
	if gpt4o.MaxContextTokens != 128000 {
		t.Errorf("model[0].MaxContextTokens = %d, want 128000", gpt4o.MaxContextTokens)
	}
	if gpt4o.Pricing.InputPer1M != 2.50 {
		t.Errorf("model[0].Pricing.InputPer1M = %g, want 2.50", gpt4o.Pricing.InputPer1M)
	}
	if gpt4o.Pricing.OutputPer1M != 10.00 {
		t.Errorf("model[0].Pricing.OutputPer1M = %g, want 10.00", gpt4o.Pricing.OutputPer1M)
	}

	azureModel := cfg.Models[1]
	if azureModel.Name != "azure-gpt-4" {
		t.Errorf("model[1].Name = %q, want %q", azureModel.Name, "azure-gpt-4")
	}
	if azureModel.AzureDeployment != "my-gpt4-deployment" {
		t.Errorf("model[1].AzureDeployment = %q, want %q", azureModel.AzureDeployment, "my-gpt4-deployment")
	}
	if azureModel.AzureAPIVersion != "2024-02-01" {
		t.Errorf("model[1].AzureAPIVersion = %q, want %q", azureModel.AzureAPIVersion, "2024-02-01")
	}
	if len(azureModel.Aliases) != 1 || azureModel.Aliases[0] != "fast" {
		t.Errorf("model[1].Aliases = %v, want [fast]", azureModel.Aliases)
	}

	// Settings
	if cfg.Settings.GetSoftLimitThreshold() != 0.8 {
		t.Errorf("GetSoftLimitThreshold() = %g, want 0.8", cfg.Settings.GetSoftLimitThreshold())
	}
	if cfg.Settings.Usage.BufferSize != 500 {
		t.Errorf("Usage.BufferSize = %d, want 500", cfg.Settings.Usage.BufferSize)
	}
	if cfg.Settings.Usage.FlushInterval != 10*time.Second {
		t.Errorf("Usage.FlushInterval = %v, want 10s", cfg.Settings.Usage.FlushInterval)
	}
}

// ---- MCPConfig.EffectiveStreamMaxBytes --------------------------------------

// TestMCPConfig_EffectiveStreamMaxBytes verifies the resolution rules
// StreamMaxBytes' own doc promises, purely through the config method itself —
// deliberately not by ever sending anywhere near the 100 MiB default over a
// real connection, which would make this check slow and memory-heavy for no
// added confidence: never set in YAML (nil) falls back to the 100 MiB
// default, while an explicit "0" is preserved as unbounded rather than being
// folded into "not set".
func TestMCPConfig_EffectiveStreamMaxBytes(t *testing.T) {
	t.Parallel()

	int64Ptr := func(v int64) *int64 { return &v }

	tests := []struct {
		name string
		cfg  config.MCPConfig
		want int64
	}{
		{
			name: "never set in YAML (nil) defaults to 100 MiB",
			cfg:  config.MCPConfig{},
			want: 100 << 20,
		},
		{
			name: "explicit zero means unbounded, not the default",
			cfg:  config.MCPConfig{StreamMaxBytes: int64Ptr(0)},
			want: 0,
		},
		{
			name: "explicit positive value is used as-is",
			cfg:  config.MCPConfig{StreamMaxBytes: int64Ptr(50 << 20)},
			want: 50 << 20,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.cfg.EffectiveStreamMaxBytes(); got != tc.want {
				t.Errorf("EffectiveStreamMaxBytes() = %d, want %d", got, tc.want)
			}
		})
	}
}

// ---- applyEnvFallbacks -----------------------------------------------------

func TestLoad_EnvFallbacks(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	const noSecretsYAML = `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: from-file.db
settings:
  usage:
    buffer_size: 100
`
	const fileSecretsYAML = `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: from-file.db
settings:
  admin_key: file-admin-key-0123456789abcdef0123456789
  encryption_key: bbbbbbbbbbbbbbbb
  usage:
    buffer_size: 100
`
	const licenseFileYAML = `
server:
  proxy:
    port: 8080
database:
  driver: sqlite
  dsn: from-file.db
settings:
  encryption_key: bbbbbbbbbbbbbbbb
  license_file: %s
  usage:
    buffer_size: 100
`
	tests := []struct {
		name        string
		yaml        string
		licenseFile string
		wantAdmin   string
		wantEncKey  string
		wantLicense string
	}{
		{
			name:        "file without secrets takes env values",
			yaml:        noSecretsYAML,
			wantAdmin:   "env-admin-key-0123456789abcdef0123456789",
			wantEncKey:  "aaaaaaaaaaaaaaaa",
			wantLicense: "env-license",
		},
		{
			name:        "file values win over env",
			yaml:        fileSecretsYAML,
			wantAdmin:   "file-admin-key-0123456789abcdef0123456789",
			wantEncKey:  "bbbbbbbbbbbbbbbb",
			wantLicense: "env-license",
		},
		{
			name:        "license_file set ignores VOIDLLM_LICENSE",
			yaml:        licenseFileYAML,
			licenseFile: "file-license-jwt\n",
			wantAdmin:   "env-admin-key-0123456789abcdef0123456789",
			wantEncKey:  "bbbbbbbbbbbbbbbb",
			wantLicense: "file-license-jwt",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VOIDLLM_ADMIN_KEY", "env-admin-key-0123456789abcdef0123456789")
			t.Setenv("VOIDLLM_ENCRYPTION_KEY", "aaaaaaaaaaaaaaaa")
			t.Setenv("VOIDLLM_LICENSE", "env-license")
			t.Setenv("VOIDLLM_DATABASE_DSN", "env.db")
			t.Setenv("VOIDLLM_DATABASE_DRIVER", "postgres")

			yamlText := tc.yaml
			if tc.licenseFile != "" {
				yamlText = fmt.Sprintf(tc.yaml, writeTemp(t, "license.jwt", tc.licenseFile))
			}
			cfg, usedDefaults, err := config.Load(writeTemp(t, "voidllm.yaml", yamlText))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if usedDefaults {
				t.Error("usedDefaults = true, want false")
			}
			if cfg.Settings.AdminKey != tc.wantAdmin {
				t.Errorf("AdminKey = %q, want %q", cfg.Settings.AdminKey, tc.wantAdmin)
			}
			if cfg.Settings.EncryptionKey != tc.wantEncKey {
				t.Errorf("EncryptionKey = %q, want %q", cfg.Settings.EncryptionKey, tc.wantEncKey)
			}
			if cfg.Settings.License != tc.wantLicense {
				t.Errorf("License = %q, want %q", cfg.Settings.License, tc.wantLicense)
			}
			// DSN and driver env must never reach a deployment configured by file.
			if cfg.Database.DSN != "from-file.db" || cfg.Database.Driver != "sqlite" {
				t.Errorf("database = %q/%q, want from-file.db/sqlite (env must not apply)", cfg.Database.DSN, cfg.Database.Driver)
			}
		})
	}
}

func TestLoad_FileWithoutDatabaseIgnoresEnvDSN(t *testing.T) {
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", "aaaaaaaaaaaaaaaa")
	t.Setenv("VOIDLLM_DATABASE_DSN", "env.db")
	t.Setenv("VOIDLLM_DATABASE_DRIVER", "sqlite")

	var logBuf strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	path := writeTemp(t, "voidllm.yaml", "server:\n  proxy:\n    port: 8080\nsettings:\n  usage:\n    buffer_size: 100\n")
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Database.DSN == "env.db" {
		t.Errorf("DSN = %q: VOIDLLM_DATABASE_DSN must not apply in the file path", cfg.Database.DSN)
	}
	logs := logBuf.String()
	for _, want := range []string{"level=WARN", "VOIDLLM_DATABASE_DSN", "VOIDLLM_DATABASE_DRIVER", "database.dsn: ${VOIDLLM_DATABASE_DSN}"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log output lacks %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "env.db") {
		t.Errorf("log output leaks the env value:\n%s", logs)
	}
}

func TestLoad_NoFileUsesEnv(t *testing.T) {
	if _, err := os.Stat("/etc/voidllm/voidllm.yaml"); err == nil {
		t.Skip("config file exists on this host at /etc/voidllm/voidllm.yaml")
	}
	t.Chdir(t.TempDir())
	t.Setenv("VOIDLLM_CONFIG", "")
	t.Setenv("VOIDLLM_ADMIN_KEY", "env-admin-key-0123456789abcdef0123456789")
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", "aaaaaaaaaaaaaaaa")
	t.Setenv("VOIDLLM_DATABASE_DSN", "env.db")
	t.Setenv("VOIDLLM_DATABASE_DRIVER", "sqlite")

	cfg, usedDefaults, err := config.Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !usedDefaults {
		t.Fatal("usedDefaults = false, want true")
	}
	if cfg.Settings.AdminKey != "env-admin-key-0123456789abcdef0123456789" || cfg.Database.DSN != "env.db" || cfg.Database.Driver != "sqlite" {
		t.Errorf("env not applied: admin=%q dsn=%q driver=%q", cfg.Settings.AdminKey, cfg.Database.DSN, cfg.Database.Driver)
	}
}

func TestLoad_BudgetAlertsSettings(t *testing.T) {
	t.Parallel()

	cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", minimalValidYAML()))
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.Settings.BudgetAlerts.AllowPrivateDestinations {
		t.Errorf("allow_private_destinations defaults to true, want false")
	}
	if cfg.Settings.Retention.BudgetAlertEvents != config.DefaultBudgetAlertEventRetention {
		t.Errorf("budget_alert_events retention = %v, want the 90 day default", cfg.Settings.Retention.BudgetAlertEvents)
	}

	yaml := strings.Replace(minimalValidYAML(), "settings:\n", "settings:\n  budget_alerts:\n    allow_private_destinations: true\n", 1)
	cfg, _, err = config.Load(writeTemp(t, "voidllm.yaml", yaml))
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if !cfg.Settings.BudgetAlerts.AllowPrivateDestinations {
		t.Errorf("allow_private_destinations = false, want true")
	}
}

func TestLoad_ServerURLEnvFallbacks(t *testing.T) {
	clearEnv := func(t *testing.T) {
		t.Helper()
		t.Setenv("VOIDLLM_CONFIG", "")
		t.Setenv("VOIDLLM_ADMIN_KEY", "env-admin-key-0123456789abcdef0123456789")
		t.Setenv("VOIDLLM_ENCRYPTION_KEY", "aaaaaaaaaaaaaaaa")
		t.Setenv("VOIDLLM_DATABASE_DSN", "")
		t.Setenv("VOIDLLM_DATABASE_DRIVER", "")
	}
	const fileURLs = "server:\n  public_url: https://file.example.com\n  oauth_client_metadata_url: https://docs.example.org/file.json\n"

	t.Run("file mode fills empty settings", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("VOIDLLM_SERVER_PUBLIC_URL", "https://env.example.com")
		t.Setenv("VOIDLLM_SERVER_OAUTH_CLIENT_METADATA_URL", "https://docs.example.org/env.json")
		cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", "settings:\n  usage:\n    buffer_size: 100\n"))
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.Server.PublicURL != "https://env.example.com" || cfg.Server.OAuthClientMetadataURL != "https://docs.example.org/env.json" {
			t.Errorf("env not applied: %q %q", cfg.Server.PublicURL, cfg.Server.OAuthClientMetadataURL)
		}
	})

	t.Run("yaml wins in file mode", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("VOIDLLM_SERVER_PUBLIC_URL", "https://env.example.com")
		t.Setenv("VOIDLLM_SERVER_OAUTH_CLIENT_METADATA_URL", "https://docs.example.org/env.json")
		cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", fileURLs))
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if cfg.Server.PublicURL != "https://file.example.com" || cfg.Server.OAuthClientMetadataURL != "https://docs.example.org/file.json" {
			t.Errorf("yaml did not win: %q %q", cfg.Server.PublicURL, cfg.Server.OAuthClientMetadataURL)
		}
	})

	t.Run("no file mode", func(t *testing.T) {
		if _, err := os.Stat("/etc/voidllm/voidllm.yaml"); err == nil {
			t.Skip("config file exists on this host at /etc/voidllm/voidllm.yaml")
		}
		t.Chdir(t.TempDir())
		clearEnv(t)
		t.Setenv("VOIDLLM_SERVER_PUBLIC_URL", "https://env.example.com")
		t.Setenv("VOIDLLM_SERVER_OAUTH_CLIENT_METADATA_URL", "https://docs.example.org/env.json")
		cfg, usedDefaults, err := config.Load("")
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if !usedDefaults {
			t.Fatal("usedDefaults = false, want true")
		}
		if cfg.Server.PublicURL != "https://env.example.com" || cfg.Server.OAuthClientMetadataURL != "https://docs.example.org/env.json" {
			t.Errorf("env not applied: %q %q", cfg.Server.PublicURL, cfg.Server.OAuthClientMetadataURL)
		}
	})

	t.Run("validation applies to env values", func(t *testing.T) {
		clearEnv(t)
		t.Setenv("VOIDLLM_SERVER_PUBLIC_URL", "http://env.example.com")
		_, _, err := config.Load(writeTemp(t, "voidllm.yaml", "settings:\n  usage:\n    buffer_size: 100\n"))
		if err == nil || !strings.Contains(err.Error(), "server.public_url") {
			t.Errorf("err = %v, want a server.public_url validation error", err)
		}
	})
}

func TestLoad_OAuthClientMetadataURLValidation(t *testing.T) {
	t.Setenv("VOIDLLM_ADMIN_KEY", "env-admin-key-0123456789abcdef0123456789")
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", "aaaaaaaaaaaaaaaa")
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{"valid", "server:\n  public_url: https://llm.example.com\n  oauth_client_metadata_url: https://docs.example.org/c/voidllm.json\n", ""},
		{"requires public url", "server:\n  oauth_client_metadata_url: https://docs.example.org/c.json\n", "requires server.public_url"},
		{"http", "server:\n  public_url: https://llm.example.com\n  oauth_client_metadata_url: http://docs.example.org/c.json\n", "must use https"},
		{"no path", "server:\n  public_url: https://llm.example.com\n  oauth_client_metadata_url: https://docs.example.org\n", "must include a path"},
		{"query", "server:\n  public_url: https://llm.example.com\n  oauth_client_metadata_url: https://docs.example.org/c.json?x=1\n", "query or fragment"},
		{"credentials", "server:\n  public_url: https://llm.example.com\n  oauth_client_metadata_url: https://u:p@docs.example.org/c.json\n", "credentials"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := config.Load(writeTemp(t, "voidllm.yaml", tc.yaml))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}
