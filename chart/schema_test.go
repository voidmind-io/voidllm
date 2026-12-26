package chart_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/voidmind-io/voidllm/internal/config"
)

// The schema is a help for editors and against obvious mistakes; the templates
// and VoidLLM stay the check. A values file that renders and works must never
// be refused. Refusing more than before is a breaking change.

var update = flag.Bool("update", false, "rewrite testdata/schema-constraints.txt")

func readMap(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	// yaml reads JSON too.
	if err := yaml.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return m
}

func loadSchema(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("voidllm/values.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("values.schema.json: %v", err)
	}
	return m
}

// same compares a default of the schema with one of values.yaml as JSON, which
// does not tell 1 from 1.0.
func same(a, b any) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && string(x) == string(y)
}

// describe checks that the schema node of a value of values.yaml documents it.
// A node without properties stands for the whole value.
func describe(t *testing.T, path string, node map[string]any, value any) {
	t.Helper()
	for _, key := range []string{"title", "description"} {
		if s, _ := node[key].(string); s == "" {
			t.Errorf("%s has no %s", path, key)
		}
	}
	properties, ok := node["properties"].(map[string]any)
	if !ok {
		if def, ok := node["default"]; !ok || !same(def, value) {
			t.Errorf("%s: default %#v in values.schema.json, %#v in values.yaml", path, def, value)
		}
		return
	}
	children, ok := value.(map[string]any)
	if !ok {
		t.Errorf("%s: the schema has properties, the default is %#v", path, value)
		return
	}
	for key, child := range children {
		if sub, ok := properties[key].(map[string]any); ok {
			describe(t, path+"."+key, sub, child)
		} else {
			t.Errorf("%s.%s is in values.yaml and not in values.schema.json", path, key)
		}
	}
	for key := range properties {
		if _, ok := children[key]; !ok {
			t.Errorf("%s.%s is in values.schema.json and not in values.yaml", path, key)
		}
	}
}

func TestSchemaDescribesValues(t *testing.T) {
	properties := loadSchema(t)["properties"].(map[string]any)
	values := readMap(t, "voidllm/values.yaml")
	for key, value := range values {
		if node, ok := properties[key].(map[string]any); ok {
			describe(t, key, node, value)
		} else {
			t.Errorf("%s is in values.yaml and not in values.schema.json", key)
		}
	}
	for key := range properties {
		if _, ok := values[key]; !ok {
			t.Errorf("%s is in values.schema.json and not in values.yaml", key)
		}
	}
}

// constraints lists every keyword of the schema that can refuse a value.
func constraints(path string, node map[string]any, out *[]string) {
	for key, value := range node {
		switch key {
		case "$schema", "title", "description", "default", "examples":
		case "properties":
			for name, sub := range value.(map[string]any) {
				constraints(path+"."+name, sub.(map[string]any), out)
			}
		case "allOf":
			for _, rule := range value.([]any) {
				raw, _ := json.Marshal(rule)
				*out = append(*out, fmt.Sprintf("%s rule %s", path, raw))
			}
		default:
			raw, _ := json.Marshal(value)
			*out = append(*out, fmt.Sprintf("%s %s %s", path, key, raw))
		}
	}
}

// A new or changed rule can refuse values that worked, so it has to be made
// twice: in the schema and, with go test ./chart -update, in testdata.
func TestSchemaConstraints(t *testing.T) {
	var lines []string
	constraints("", loadSchema(t), &lines)
	sort.Strings(lines)
	got := strings.Join(lines, "\n") + "\n"
	const golden = "testdata/schema-constraints.txt"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		for _, line := range lines {
			if !strings.Contains(string(want), line+"\n") {
				t.Errorf("new or changed: %s", line)
			}
		}
		t.Errorf("the rules of values.schema.json differ from %s", golden)
	}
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

// chartWithoutSchema returns a copy of the chart without values.schema.json.
// It works with every Helm version, unlike --skip-schema-validation.
func chartWithoutSchema(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("voidllm")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "values.schema.json")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// render renders a chart with a values file and returns the manifests, or the
// error output of helm.
func render(t *testing.T, chart, values string) (manifests, stderr string, err error) {
	t.Helper()
	helm, lookErr := exec.LookPath("helm")
	if lookErr != nil {
		t.Skip("helm not installed")
	}
	path := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(path, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut strings.Builder
	cmd := exec.Command(helm, "template", "rel", chart, "-f", path)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

// configOf returns the voidllm.yaml of rendered manifests.
func configOf(t *testing.T, manifests string) string {
	t.Helper()
	dec := yaml.NewDecoder(strings.NewReader(manifests))
	for {
		var doc struct {
			Data map[string]string `yaml:"data"`
		}
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("no voidllm.yaml in the manifests: %v\n%s", err, manifests)
		}
		if raw, ok := doc.Data["voidllm.yaml"]; ok {
			return raw
		}
	}
}

// workingValues holds values files with odd but working forms of every value.
func workingValues(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("testdata/working/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no working values: %v", err)
	}
	all := map[string]string{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		all[filepath.Base(file)] = string(raw)
	}
	return all
}

// Every odd form renders without the schema into a config VoidLLM loads, so
// the schema has to accept it and must not change the result.
func TestSchemaAcceptsWorkingValues(t *testing.T) {
	bare := chartWithoutSchema(t)
	for name, values := range workingValues(t) {
		t.Run(name, func(t *testing.T) {
			want, stderr, err := render(t, bare, values)
			if err != nil {
				t.Fatalf("not working without the schema: %v\n%s", err, stderr)
			}
			t.Setenv("VOIDLLM_SSO_CLIENT_SECRET", "secret")
			t.Setenv("POSTGRES_PASSWORD", "password")
			t.Setenv("REDIS_PASSWORD", "password")
			t.Setenv("REDIS_URL", "redis://r:6379")
			loadConfig(t, configOf(t, want))
			got, stderr, err := render(t, "voidllm", values)
			if err != nil {
				t.Fatalf("the schema refuses working values:\n%s", stderr)
			}
			if got != want {
				t.Error("the schema changes the manifests")
			}
		})
	}
}

// leaves calls found for every value of a map that is not a map with entries.
func leaves(path string, value any, found func(path string, value any)) {
	if m, ok := value.(map[string]any); ok && len(m) > 0 {
		for key, child := range m {
			leaves(path+"."+key, child, found)
		}
		return
	}
	found(path, value)
}

// Every value of values.yaml has to appear in testdata/working in a form that
// is not its default.
func TestSchemaWorkingValuesCoverEveryValue(t *testing.T) {
	var files []map[string]any
	for name := range workingValues(t) {
		files = append(files, readMap(t, filepath.Join("testdata/working", name)))
	}
	defaults := readMap(t, "voidllm/values.yaml")
	properties := loadSchema(t)["properties"].(map[string]any)
	var check func(path []string, node map[string]any, def any)
	check = func(path []string, node map[string]any, def any) {
		if sub, ok := node["properties"].(map[string]any); ok {
			for key, child := range sub {
				check(append(slices.Clone(path), key), child.(map[string]any), def.(map[string]any)[key])
			}
			return
		}
		if !slices.ContainsFunc(files, func(file map[string]any) bool {
			var value any = file
			for _, key := range path {
				m, ok := value.(map[string]any)
				if !ok {
					return false
				}
				if value, ok = m[key]; !ok {
					return false
				}
			}
			return !reflect.DeepEqual(value, def)
		}) {
			t.Errorf("%s has no odd form in testdata/working", strings.Join(path, "."))
		}
	}
	check(nil, map[string]any{"properties": properties}, defaults)
}

// set returns a values file that sets one dotted path to a YAML value.
func set(path, value string) string {
	keys := strings.Split(path, ".")
	for i := len(keys) - 1; i >= 0; i-- {
		value = "{" + keys[i] + ": " + value + "}"
	}
	return value
}

// What the schema refuses cannot work: the templates fail, VoidLLM rejects the
// config, or Kubernetes rejects the field. Messages differ between Helm
// versions, so only the name of the value is asserted.
func TestSchemaRefuses(t *testing.T) {
	const (
		app  = "voidllm"
		kube = "kubernetes"
		tmpl = "template"
	)
	type refusal struct{ path, value, by string }
	cases := []refusal{
		{"replicaCount", "two", kube},
		{"config.server.proxy.port", "http", kube},
		{"service.port", "http", kube},
		{"service.type", "clusterip", kube},
		{"image.pullPolicy", "Sometimes", kube},
		{"config.logging.level", "trace", app},
		{"config.logging.format", "yaml", app},
		{"config.settings.usage.bufferSize", "many", app},
		{"config.settings.softLimitThreshold", "high", app},
		{"config.settings.mcp.codeMode.memoryLimitMb", "lots", app},
		{"config.settings.mcp.codeMode.poolSize", "true", app},
		{"config.settings.mcp.codeMode.maxToolCalls", "[1]", app},
		{"config.settings.usage.dropOnFull", "maybe", app},
		{"config.settings.tokenCounting.enabled", "1", app},
		{"config.settings.mcp.allowPrivateUrls", "ture", app},
		{"config.settings.mcp.codeMode.enabled", "[true]", app},
		{"config.settings.healthCheck.health.enabled", "enabled", app},
		{"config.settings.healthCheck.functional.enabled", "2", app},
		{"pii.ner.mode", "managed", tmpl},
	}
	bare := chartWithoutSchema(t)
	t.Setenv("VOIDLLM_ADMIN_KEY", nerToken)
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", nerToken)
	const secrets = "secrets: {adminKey: " + nerToken + ", encryptionKey: b}\n"
	for _, c := range cases {
		t.Run(c.path, func(t *testing.T) {
			t.Parallel()
			values := secrets + strings.TrimSuffix(strings.TrimPrefix(set(c.path, c.value), "{"), "}")
			_, stderr, err := render(t, "voidllm", values)
			name := c.path[strings.LastIndex(c.path, ".")+1:]
			if err == nil || !strings.Contains(stderr, "schema") || !strings.Contains(stderr, name) {
				t.Errorf("want a schema error about %s: %v\n%s", name, err, stderr)
			}
			manifests, stderr, err := render(t, bare, values)
			switch c.by {
			case tmpl:
				if err == nil {
					t.Error("the templates accept it")
				}
			case app:
				if err != nil {
					return
				}
				path := filepath.Join(t.TempDir(), "voidllm.yaml")
				if err := os.WriteFile(path, []byte(configOf(t, manifests)), 0o600); err != nil {
					t.Fatal(err)
				}
				if _, _, err := config.Load(path); err == nil {
					t.Error("VoidLLM accepts it")
				}
			case kube:
				if err != nil {
					t.Errorf("helm template without the schema: %v\n%s", err, stderr)
				}
			}
		})
	}
}

// The blocks of the new features refuse unknown keys.
func TestSchemaRefusesUnknownKeys(t *testing.T) {
	for _, path := range []string{
		"pii", "pii.ner", "pii.ner.sidecar", "pii.ner.sidecar.image", "pii.ner.sidecar.persistence",
		"pii.ner.remote", "pii.ner.remote.ca", "networkPolicy.egress.ner",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			_, stderr, err := render(t, "voidllm", strings.TrimSuffix(strings.TrimPrefix(set(path+".typo", "1"), "{"), "}"))
			if err == nil || !strings.Contains(stderr, "schema") || !strings.Contains(stderr, "typo") {
				t.Errorf("want a schema error about typo: %v\n%s", err, stderr)
			}
		})
	}
}

// --set-string passes numbers as strings, which must not change the verdict.
func TestSchemaStringsLikeNumbers(t *testing.T) {
	ner := []string{"pii.ner.mode=sidecar", nerSet}
	for name, c := range map[string]struct {
		path, value string
		refused     bool
	}{
		"timeout without a unit": {"pii.ner.timeout", "5", true},
		"timeout zero":           {"pii.ner.timeout", "0", false},
		"port over the range":    {"networkPolicy.egress.ner.port", "70000", false},
		"negative port":          {"networkPolicy.egress.ner.port", "-1", false},
		"port":                   {"networkPolicy.egress.ner.port", "9443", false},
		"replicas":               {"replicaCount", "1", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, flag := range []string{"--set", "--set-string"} {
				helm, err := exec.LookPath("helm")
				if err != nil {
					t.Skip("helm not installed")
				}
				args := []string{"template", "rel", "voidllm", "--set", ner[0], "--set", ner[1], flag, c.path + "=" + c.value}
				out, err := exec.Command(helm, args...).CombinedOutput()
				if (err != nil) != c.refused {
					t.Errorf("%s: refused %v, want %v\n%s", flag, err != nil, c.refused, out)
				}
			}
		})
	}
	// The app refuses more than a minute; the schema leaves the range to it.
	t.Run("timeout over the limit", func(t *testing.T) {
		if out, err := helmTemplate(t, sidecar, nerSet, "pii.ner.timeout=2m"); err != nil {
			t.Errorf("%v\n%s", err, out)
		}
	})
}

// A refused value must not show up in the output where it is a credential.
func TestSchemaMessagesHoldNoSecrets(t *testing.T) {
	const secret = "hunter2hunter2"
	for name, c := range map[string]struct {
		values string
		// about names the value the schema has to complain about.
		about string
	}{
		"short token": {"pii: {ner: {mode: sidecar}}\nsecrets: {nerToken: " + secret + "}", "nerToken"},
		"beside another mistake": {"replicaCount: two\nsecrets: {adminKey: " + secret + ", encryptionKey: " + secret +
			"}\nconfig: {database: {dsn: \"postgres://u:" + secret + "@db/v\"}, redis: {url: \"redis://:" + secret + "@r\"}}", "replicaCount"},
		"typo beside a helper URL": {"pii: {ner: {typo: 1, remote: {url: \"https://u:" + secret + "@ner\"}}}", "typo"},
		"token in an unknown key":  {"pii: {ner: {token: " + secret + "}}", "token"},
		// The other mistake makes the schema speak; it must not add these.
		"address as database driver": {"replicaCount: two\nconfig: {database: {driver: \"postgres://u:" + secret + "@db/v\"}}", "replicaCount"},
		"address as egress port":     {"replicaCount: two\nnetworkPolicy: {egress: {ner: {port: \"https://u:" + secret + "@ner:8443\"}}}", "replicaCount"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, stderr, err := render(t, "voidllm", c.values)
			if err == nil || !strings.Contains(stderr, "schema") || !strings.Contains(stderr, c.about) {
				t.Fatalf("want a schema error about %s: %v\n%s", c.about, err, stderr)
			}
			if strings.Contains(stderr, secret) {
				t.Errorf("the message holds the secret:\n%s", stderr)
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
				if _, stderr, err := render(t, "voidllm", values); err != nil {
					t.Errorf("%v\n%s\n%s", err, values, stderr)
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

// userValues are settings users typically changed with the chart 0.0.39.
var userValues = map[string]string{
	"none": "",
	"ingress": `
ingress:
  enabled: true
  className: nginx
  hosts: [{host: llm.example.com, paths: [{path: /, pathType: Prefix}]}]`,
	"postgresql and redis": `
postgresql: {enabled: true, auth: {password: x}}
redis: {enabled: true}
replicaCount: 3
secrets: {license: lic}
migrations: {hook: {enabled: true}}`,
	"external": `
config: {database: {driver: postgres, dsn: "postgres://u:p@db:5432/v"}, redis: {urlFromSecret: true}}
secrets: {existingSecret: mine}`,
	"models": `
config: {models: [{name: m, provider: ollama, base_url: "http://o:11434/v1"}]}
secrets: {extraEnv: {OPENAI_KEY: sk}}
image: {tag: 0.0.39}
networkPolicy: {enabled: true}
istio: {enabled: true}`,
}

// An upgrade from the published chart 0.0.39, whose values.yaml is in
// testdata. --reset-then-reuse-values puts the stored user values over the new
// defaults. --reuse-values puts them over the old ones, which lack every value
// the chart gained, so the schema must not require any.
func TestSchemaUpgradeFrom0039(t *testing.T) {
	old, err := os.ReadFile("testdata/values-0.0.39.yaml")
	if err != nil {
		t.Fatal(err)
	}
	reuse := t.TempDir()
	if err := os.CopyFS(reuse, os.DirFS("voidllm")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reuse, "values.yaml"), old, 0o600); err != nil {
		t.Fatal(err)
	}
	for mode, chart := range map[string]string{"reset then reuse": "voidllm", "reuse": reuse} {
		for name, values := range userValues {
			t.Run(mode+"/"+name, func(t *testing.T) {
				t.Parallel()
				if _, stderr, err := render(t, chart, values); err != nil {
					t.Errorf("helm template: %v\n%s", err, stderr)
				}
			})
		}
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
