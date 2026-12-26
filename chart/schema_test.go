package chart_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// schemaNode is the part of values.schema.json that describes one value.
type schemaNode struct {
	Description string                 `json:"description"`
	Type        any                    `json:"type"`
	Enum        []any                  `json:"enum"`
	AnyOf       []*schemaNode          `json:"anyOf"`
	Properties  map[string]*schemaNode `json:"properties"`
	Items       *schemaNode            `json:"items"`
}

func loadSchema(t *testing.T) *schemaNode {
	t.Helper()
	raw, err := os.ReadFile("voidllm/values.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var root schemaNode
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("values.schema.json: %v", err)
	}
	return &root
}

func loadValues(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("voidllm/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	return values
}

// allows reports whether the schema of a node admits the default value.
func (n *schemaNode) allows(value any) bool {
	if n.Enum != nil {
		return slices.Contains(n.Enum, value)
	}
	if n.AnyOf != nil {
		return slices.ContainsFunc(n.AnyOf, func(s *schemaNode) bool { return s.allows(value) })
	}
	var types []any
	switch typ := n.Type.(type) {
	case string:
		types = []any{typ}
	case []any:
		types = typ
	}
	var want string
	switch value.(type) {
	case nil:
		want = "null"
	case bool:
		want = "boolean"
	case string:
		want = "string"
	case int:
		want = "integer"
	case float64:
		want = "number"
	case []any:
		want = "array"
	case map[string]any:
		want = "object"
	}
	return slices.Contains(types, any(want)) || want == "integer" && slices.Contains(types, any("number"))
}

// describe checks that a value of values.yaml is described by the schema. A
// node without properties is a free-form map, whose keys are not listed.
func describe(t *testing.T, path string, node *schemaNode, value any) {
	t.Helper()
	if !node.allows(value) {
		t.Errorf("%s: the schema does not allow the default %#v", path, value)
	}
	switch v := value.(type) {
	case map[string]any:
		if node.Properties == nil {
			return
		}
		for key, child := range v {
			if node.Properties[key] == nil {
				t.Errorf("%s.%s is in values.yaml and not in values.schema.json", path, key)
				continue
			}
			describe(t, path+"."+key, node.Properties[key], child)
		}
		for key := range node.Properties {
			if _, ok := v[key]; !ok {
				t.Errorf("%s.%s is in values.schema.json and not in values.yaml", path, key)
			}
		}
	case []any:
		if node.Items == nil {
			return
		}
		for _, item := range v {
			describe(t, path+"[]", node.Items, item)
		}
	}
}

func TestSchemaDescribesValues(t *testing.T) {
	describe(t, "", loadSchema(t), loadValues(t))
}

func TestSchemaHasDescriptions(t *testing.T) {
	var walk func(path string, n *schemaNode)
	walk = func(path string, n *schemaNode) {
		for key, child := range n.Properties {
			if child.Description == "" {
				t.Errorf("%s.%s has no description", path, key)
			}
			walk(path+"."+key, child)
		}
		if n.Items != nil {
			walk(path+"[]", n.Items)
		}
	}
	walk("", loadSchema(t))
}

// Helm must not fetch anything to validate the values.
func TestSchemaIsSelfContained(t *testing.T) {
	raw, err := os.ReadFile("voidllm/values.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"$ref"`, `"$id"`} {
		if strings.Contains(string(raw), key) {
			t.Errorf("values.schema.json uses %s", key)
		}
	}
}

// valuesFile writes values to a file and returns the helm template output.
func valuesFile(t *testing.T, values string) (string, error) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	path := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(path, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(helm, "template", "rel", "voidllm", "-f", path).CombinedOutput()
	return string(out), err
}

func TestSchemaAccepts(t *testing.T) {
	for name, values := range map[string]string{
		"defaults": "",
		"numbers as strings": `
replicaCount: "1"
service: {port: "8080"}
config:
  server:
    proxy: {port: "8080", maxRequestBody: "1048576"}
    admin: {port: "8443"}
  settings:
    softLimitThreshold: "0.8"
    usage: {bufferSize: "10"}
autoscaling: {minReplicas: "1", maxReplicas: "1"}`,
		"tags that look like numbers": `
image: {tag: 1.5}
pii: {ner: {sidecar: {image: {tag: 20261224}}}}`,
		"booleans as strings": `
ingress: {enabled: "false"}
persistence: {enabled: "true"}
config: {settings: {usage: {dropOnFull: "false"}}}`,
		"empty values": `
config:
  server: {proxy: {readTimeout: "", writeTimeout: 0}}
  settings: {softLimitThreshold: "", currency: ""}
  logging: {level: "", format: ""}
podAnnotations: ""
tolerations: {}
affinity: []`,
		"removed defaults": `
resources: null
podSecurityContext: null
pii: null
config: {settings: {retention: null}}
image: {pullPolicy: null}`,
		"unknown keys outside the closed blocks": `
global: {imageRegistry: registry.example.com}
mine: {anything: 1}
autoscaling: {targetMemoryUtilizationPercentage: 80}
startupProbe: {initialDelaySeconds: 5}
persistence: {selector: {}}
config: {settings: {pii: {enabled: false}}, server: {public_url: "https://llm.example.com"}}
resources: {limits: {nvidia.com/gpu: 1}}
securityContext: {appArmorProfile: {type: RuntimeDefault}}`,
		"environment references": `
config:
  server: {proxy: {readTimeout: "${READ_TIMEOUT:-30s}"}}
  logging: {level: "${LOG_LEVEL}"}
  database: {driver: "${DB_DRIVER}"}
  settings: {usage: {bufferSize: "${BUFFER}"}, currency: "${CURRENCY}"}
secrets: {extraEnv: {READ_TIMEOUT: 10s}}`,
		"negative values VoidLLM takes as default or unlimited": `
config:
  server: {proxy: {maxRequestBody: -1, maxResponseBody: "-1"}}
  database: {driver: postgres, dsn: x, maxOpenConns: -1, maxIdleConns: -1}`,
		"unused blocks are not checked": `
config:
  database: {connMaxLifetime: forever}
  settings:
    audit: {enabled: false, flushInterval: often}
    mcp: {codeMode: {enabled: false, memoryLimitMb: 4096}}
    sso: {enabled: false, defaultRole: org_admin}
pii: {ner: {mode: disabled, sidecar: {device: gpu}, modelSha256: abc}}
secrets: {nerToken: short}`,
		"driver with the PostgreSQL subchart": `
postgresql: {enabled: true, auth: {password: x}}
config: {database: {driver: postgresql}}`,
		"short token in an existing Secret": `
pii: {ner: {mode: sidecar}}
secrets: {existingSecret: mine, nerToken: short}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if out, err := valuesFile(t, values); err != nil {
				t.Errorf("helm template: %v\n%s", err, out)
			}
		})
	}
}

func TestSchemaRefuses(t *testing.T) {
	const sidecarOn = "pii: {ner: {mode: sidecar, %s}}\nsecrets: {nerToken: " + nerToken + "}"
	ner := func(s string) string { return strings.Replace(sidecarOn, "%s", s, 1) }
	for name, c := range map[string]struct {
		values string
		// want are parts of the message: the path and what is wrong with it.
		want []string
	}{
		"replicas not a number":    {"replicaCount: two", []string{"/replicaCount", "does not match pattern"}},
		"negative replicas":        {"replicaCount: -1", []string{"/replicaCount", "minimum"}},
		"allow limits":             {"allowPerInstanceLimits: maybe", []string{"/allowPerInstanceLimits"}},
		"misspelled switch":        {"ingress: {enabled: ture}", []string{"/ingress/enabled"}},
		"pull policy":              {"image: {pullPolicy: Sometimes}", []string{"/image/pullPolicy", "'IfNotPresent'"}},
		"service type":             {"service: {type: clusterip}", []string{"/service/type", "'ClusterIP'"}},
		"path type":                {"ingress: {hosts: [{host: a, paths: [{path: /, pathType: prefix}]}]}", []string{"pathType", "'Prefix'"}},
		"port too large":           {"config: {server: {proxy: {port: 70000}}}", []string{"/config/server/proxy/port", "maximum"}},
		"port by name":             {"config: {server: {admin: {port: admin}}}", []string{"/config/server/admin/port"}},
		"duration without a unit":  {`config: {server: {proxy: {readTimeout: "30"}}}`, []string{"/config/server/proxy/readTimeout"}},
		"duration as a number":     {"config: {cache: {keyTTL: 30}}", []string{"/config/cache/keyTTL", "value must be 0"}},
		"body size with a unit":    {"config: {server: {proxy: {maxRequestBody: 20MB}}}", []string{"/config/server/proxy/maxRequestBody"}},
		"database driver":          {"config: {database: {driver: mysql}}", []string{"/config/database/driver"}},
		"postgres lifetime":        {"config: {database: {driver: postgres, connMaxLifetime: forever}}", []string{"/config/database/connMaxLifetime"}},
		"sslmode":                  {"postgresql: {enabled: true, sslmode: on}", []string{"/postgresql/sslmode"}},
		"log level":                {"config: {logging: {level: trace}}", []string{"/config/logging/level", "'debug'"}},
		"log format":               {"config: {logging: {format: yaml}}", []string{"/config/logging/format", "'json'"}},
		"currency":                 {"config: {settings: {currency: euro}}", []string{"/config/settings/currency"}},
		"soft limit":               {"config: {settings: {softLimitThreshold: 90}}", []string{"/config/settings/softLimitThreshold", "maximum"}},
		"admin email":              {"config: {settings: {bootstrap: {adminEmail: admin}}}", []string{"/adminEmail"}},
		"audit interval":           {"config: {settings: {audit: {enabled: true, flushInterval: often}}}", []string{"/audit/flushInterval"}},
		"code mode memory":         {"config: {settings: {mcp: {codeMode: {enabled: true, memoryLimitMb: 4096}}}}", []string{"/memoryLimitMb", "maximum"}},
		"sso role":                 {"config: {settings: {sso: {enabled: true, defaultRole: org_admin}}}", []string{"/sso/defaultRole"}},
		"models as a string":       {"config: {models: gpt}", []string{"/config/models"}},
		"number in extraEnv":       {"secrets: {extraEnv: {A: 1}}", []string{"/secrets/extraEnv/A", "want null or string"}},
		"unknown NER mode":         {"pii: {ner: {mode: managed}}", []string{"/pii/ner/mode", "'sidecar'"}},
		"unknown device":           {ner("sidecar: {device: rocm}"), []string{"/pii/ner/sidecar/device", "'cuda'"}},
		"model hash":               {ner("modelSha256: abc"), []string{"/pii/ner/modelSha256"}},
		"NER timeout":              {ner("timeout: 5"), []string{"/pii/ner/timeout"}},
		"short token":              {"pii: {ner: {mode: sidecar}}\nsecrets: {nerToken: short}", []string{"/secrets/nerToken", "want 32"}},
		"typo in pii":              {"pii: {nre: {mode: sidecar}}", []string{"/pii", "'nre' not allowed"}},
		"typo in pii.ner":          {"pii: {ner: {mdoe: sidecar}}", []string{"/pii/ner", "'mdoe' not allowed"}},
		"typo in the sidecar":      {"pii: {ner: {sidecar: {resource: {}}}}", []string{"/pii/ner/sidecar", "'resource' not allowed"}},
		"typo in the image":        {"pii: {ner: {sidecar: {image: {tga: x}}}}", []string{"/sidecar/image", "'tga' not allowed"}},
		"typo in the volume":       {"pii: {ner: {sidecar: {persistence: {enable: true}}}}", []string{"/sidecar/persistence", "'enable' not allowed"}},
		"typo in remote":           {"pii: {ner: {remote: {uri: x}}}", []string{"/pii/ner/remote", "'uri' not allowed"}},
		"typo in the CA":           {"pii: {ner: {remote: {ca: {secret: x}}}}", []string{"/remote/ca", "'secret' not allowed"}},
		"typo in the egress rule":  {"networkPolicy: {egress: {ner: {too: []}}}", []string{"/networkPolicy/egress/ner", "'too' not allowed"}},
		"helper env not an object": {ner("sidecar: {extraEnv: [A=1]}"), []string{"/pii/ner/sidecar/extraEnv/0"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := valuesFile(t, c.values)
			if err == nil {
				t.Fatal("render succeeded")
			}
			for _, want := range append(c.want, "schema") {
				if !strings.Contains(out, want) {
					t.Errorf("message does not say %q:\n%s", want, out)
				}
			}
		})
	}
}

// A refused value must not show up in the output where it is a credential.
func TestSchemaMessagesHoldNoSecrets(t *testing.T) {
	const secret = "hunter2hunter2"
	for name, values := range map[string]string{
		"short token":     "pii: {ner: {mode: sidecar}}\nsecrets: {nerToken: " + secret + "}",
		"token as a list": "secrets: {nerToken: [" + secret + "]}",
		"key as a list":   "secrets: {adminKey: [" + secret + "]}",
		"env as a map":    "secrets: {extraEnv: {A: {b: " + secret + "}}}",
		"other error":     "replicaCount: x\nsecrets: {adminKey: " + secret + "}\nconfig: {redis: {url: \"redis://:" + secret + "@r\"}}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := valuesFile(t, values)
			if err == nil {
				t.Fatal("render succeeded")
			}
			if strings.Contains(out, secret) {
				t.Errorf("the message holds the secret:\n%s", out)
			}
		})
	}
}

var (
	yamlBlock   = regexp.MustCompile("(?s)```yaml\n(.*?)```")
	helmCommand = regexp.MustCompile(`(?m)^helm (?:install|upgrade)(?:.*\\\n)*.*$`)
	setArgument = regexp.MustCompile(`--set[ =]("[^"]*"|(?:\$\([^)]*\)|[^\s"]|"[^"]*")+)`)
	// The placeholders are what the docs write where a value of the reader goes.
	blockPlaceholders = strings.NewReplacer(
		"<openssl rand -hex 32>", nerToken,
		"<the token of the helper>", nerToken,
	)
	commandPlaceholders = strings.NewReplacer(
		"$(openssl rand -hex 32)", nerToken,
		"$(openssl rand -base64 32)", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
		"$(openssl rand -base64 16)", "MDEyMzQ1Njc4OWFiY2Rl",
		`"`, "",
	)
)

// Every values block of the chart and Kubernetes documentation validates.
func TestSchemaDocumentedValues(t *testing.T) {
	for _, path := range []string{"voidllm/README.md", "../docs/deployment/kubernetes.md"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		blocks := yamlBlock.FindAllStringSubmatch(string(raw), -1)
		if len(blocks) == 0 {
			t.Errorf("%s: no values blocks found", path)
		}
		for _, block := range blocks {
			t.Run(filepath.Base(path), func(t *testing.T) {
				t.Parallel()
				values := blockPlaceholders.Replace(block[1])
				if out, err := valuesFile(t, values); err != nil {
					t.Errorf("%v\n%s\n%s", err, values, out)
				}
			})
		}
	}
}

// The --set arguments of every documented helm command validate.
func TestSchemaDocumentedCommands(t *testing.T) {
	files := []string{"../README.md", "voidllm/README.md"}
	err := filepath.WalkDir("../docs", func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".md") {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	commands := 0
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, command := range helmCommand.FindAllString(string(raw), -1) {
			var sets []string
			for _, m := range setArgument.FindAllStringSubmatch(command, -1) {
				sets = append(sets, commandPlaceholders.Replace(m[1]))
			}
			if len(sets) == 0 {
				continue
			}
			commands++
			t.Run(filepath.Base(path), func(t *testing.T) {
				t.Parallel()
				if out, err := helmTemplate(t, sets...); err != nil {
					t.Errorf("%v\n%s\n%s", err, command, out)
				}
			})
		}
	}
	if commands < 5 {
		t.Errorf("found %d helm commands with --set in the docs", commands)
	}
}

// TestSchemaUpgradeFrom0039 validates the values of an installation of the
// published chart 0.0.39, whose values.yaml is in testdata, with the settings
// users typically changed.
func TestSchemaUpgradeFrom0039(t *testing.T) {
	for name, sets := range map[string][]string{
		"as published": nil,
		"ingress": {"ingress.enabled=true", "ingress.className=nginx", "ingress.hosts[0].host=llm.example.com",
			"ingress.hosts[0].paths[0].path=/", "ingress.hosts[0].paths[0].pathType=Prefix"},
		"postgresql and redis": {"postgresql.enabled=true", "postgresql.auth.password=x", "redis.enabled=true",
			"replicaCount=3", "secrets.license=lic", "migrations.hook.enabled=true"},
		"external": {"config.database.driver=postgres", "config.database.dsn=postgres://u:p@db:5432/v",
			"secrets.existingSecret=mine", "config.redis.urlFromSecret=true"},
		"models": {"config.models[0].name=m", "config.models[0].provider=ollama", "config.models[0].base_url=http://o:11434/v1",
			"secrets.extraEnv.OPENAI_KEY=sk", "image.tag=0.0.39", "networkPolicy.enabled=true", "istio.enabled=true"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			helm, err := exec.LookPath("helm")
			if err != nil {
				t.Skip("helm not installed")
			}
			args := []string{"template", "rel", "voidllm", "-f", "testdata/values-0.0.39.yaml"}
			for _, s := range sets {
				args = append(args, "--set", s)
			}
			if raw, err := exec.Command(helm, args...).CombinedOutput(); err != nil {
				t.Errorf("helm template: %v\n%s", err, raw)
			}
		})
	}
}

// helm upgrade --reuse-values leaves out the defaults of values the installed
// chart did not have, so the schema must not require any.
func TestSchemaReuseValues(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("voidllm")); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile("testdata/values-0.0.39.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "values.yaml"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(helm, "template", "rel", dir).CombinedOutput(); err != nil {
		t.Errorf("helm template: %v\n%s", err, out)
	}
}

// The schema has to reach the users of the packaged chart.
func TestSchemaIsPackaged(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	dir := t.TempDir()
	if out, err := exec.Command(helm, "package", "voidllm", "--destination", dir).CombinedOutput(); err != nil {
		t.Fatalf("helm package: %v\n%s", err, out)
	}
	packages, err := filepath.Glob(filepath.Join(dir, "voidllm-*.tgz"))
	if err != nil || len(packages) != 1 {
		t.Fatalf("packages = %v, %v", packages, err)
	}
	raw, err := exec.Command("tar", "-tzf", packages[0]).CombinedOutput()
	if err != nil {
		t.Fatalf("tar: %v\n%s", err, raw)
	}
	if !slices.Contains(strings.Fields(string(raw)), "voidllm/values.schema.json") {
		t.Errorf("the package holds no values.schema.json:\n%s", raw)
	}
}
