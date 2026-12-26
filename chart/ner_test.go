package chart_test

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
)

const (
	nerToken = "0123456789abcdef0123456789abcdef"
	nerSet   = "secrets.nerToken=" + nerToken
	sidecar  = "pii.ner.mode=sidecar"
	remote   = "pii.ner.mode=remote"
	nerURL   = "pii.ner.remote.url=https://ner.example.internal:8443"
	// noSchema renders without values.schema.json, to reach the checks of the
	// templates that the schema would otherwise answer first.
	noSchema = "no schema"
)

// helmTemplate renders the chart and returns the output of helm, which holds
// the message when the render fails.
func helmTemplate(t *testing.T, sets ...string) (string, error) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	chart, args := "voidllm", []string{"--set", "secrets.adminKey=a", "--set", "secrets.encryptionKey=b"}
	for _, s := range sets {
		if s == noSchema {
			chart = chartWithoutSchema(t)
			continue
		}
		flag := "--set"
		if json, ok := strings.CutPrefix(s, "json:"); ok {
			flag, s = "--set-json", json
		}
		args = append(args, flag, s)
	}
	out, err := exec.Command(helm, append([]string{"template", "rel", chart}, args...)...).CombinedOutput()
	return string(out), err
}

// manifests renders the chart and returns its documents by kind.
func manifests(t *testing.T, sets ...string) map[string][]map[string]any {
	t.Helper()
	out, err := helmTemplate(t, sets...)
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	docs := map[string][]map[string]any{}
	dec := yaml.NewDecoder(strings.NewReader(out))
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			return docs
		} else if err != nil {
			t.Fatalf("invalid manifest: %v\n%s", err, out)
		}
		if kind, ok := doc["kind"].(string); ok {
			docs[kind] = append(docs[kind], doc)
		}
	}
}

// at walks maps by key and lists by the value of their "name" entry.
func at(v any, path ...string) any {
	for _, p := range path {
		switch node := v.(type) {
		case map[string]any:
			v = node[p]
		case []any:
			v = nil
			for _, item := range node {
				if m, ok := item.(map[string]any); ok && m["name"] == p {
					v = m
				}
			}
		default:
			return nil
		}
	}
	return v
}

func one(t *testing.T, docs map[string][]map[string]any, kind string) map[string]any {
	t.Helper()
	if len(docs[kind]) != 1 {
		t.Fatalf("got %d %s documents, want 1", len(docs[kind]), kind)
	}
	return docs[kind][0]
}

// loadConfig runs the rendered voidllm.yaml through the loader and validation
// of VoidLLM.
func loadConfig(t *testing.T, raw string) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "voidllm.yaml")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VOIDLLM_ADMIN_KEY", strings.Repeat("a", 32))
	t.Setenv("VOIDLLM_ENCRYPTION_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("VOIDLLM_NER_TOKEN", nerToken)
	cfg, _, err := config.Load(path)
	if err != nil {
		t.Fatalf("rendered config is rejected: %v\n%s", err, raw)
	}
	return cfg
}

func renderedConfig(t *testing.T, docs map[string][]map[string]any) string {
	t.Helper()
	raw, ok := at(one(t, docs, "ConfigMap"), "data", "voidllm.yaml").(string)
	if !ok {
		t.Fatal("no voidllm.yaml in the ConfigMap")
	}
	if strings.Contains(raw, nerToken) {
		t.Fatal("the token is in the ConfigMap")
	}
	return raw
}

func containers(t *testing.T, docs map[string][]map[string]any) []any {
	t.Helper()
	list, _ := at(one(t, docs, "Deployment"), "spec", "template", "spec", "containers").([]any)
	return list
}

func TestNERDisabled(t *testing.T) {
	for name, sets := range map[string][]string{
		"default":  nil,
		"explicit": {"pii.ner.mode=disabled"},
		"no key":   {"pii=null"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := helmTemplate(t, sets...)
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, out)
			}
			for _, s := range []string{"pii:", "voidllm-ner", "VOIDLLM_NER", "ner-socket", "ner-ca"} {
				if strings.Contains(out, s) {
					t.Errorf("disabled mode renders %q", s)
				}
			}
		})
	}
}

func TestNERSidecar(t *testing.T) {
	docs := manifests(t, sidecar, nerSet, "secrets.license=lic", "networkPolicy.enabled=true", "migrations.hook.enabled=true")
	cfg := loadConfig(t, renderedConfig(t, docs))
	n := cfg.Settings.PII.NER
	if !cfg.Settings.PII.IsEnabled() || !n.Enabled || n.Mode != config.NERModeSidecar || n.Token != nerToken {
		t.Fatalf("unexpected ner config: %+v", n)
	}
	if got := at(one(t, docs, "Secret"), "data", "VOIDLLM_NER_TOKEN"); got == nil {
		t.Error("the Secret holds no token")
	}

	list := containers(t, docs)
	if len(list) != 2 {
		t.Fatalf("got %d containers", len(list))
	}
	helper := at(list, "voidllm-ner")
	if got, _ := at(helper, "image").(string); !strings.HasPrefix(got, "ghcr.io/voidmind-io/voidllm-ner:") {
		t.Errorf("image = %q", got)
	}
	if at(helper, "env", "VOIDLLM_NER_SOCKET", "value") != n.Socket {
		t.Error("helper and VoidLLM use different sockets")
	}
	if dir := filepath.Dir(filepath.Dir(n.Socket)); dir != at(helper, "volumeMounts", "ner-socket", "mountPath") ||
		dir != at(list, "voidllm", "volumeMounts", "ner-socket", "mountPath") {
		t.Error("the socket is not in a private directory below the shared volume")
	}
	for _, key := range []string{"VOIDLLM_NER_TOKEN", "VOIDLLM_LICENSE"} {
		if at(helper, "env", key, "valueFrom", "secretKeyRef", "key") != key {
			t.Errorf("%s does not come from the Secret", key)
		}
	}
	if at(helper, "envFrom") != nil {
		t.Error("the helper must not get the whole Secret of VoidLLM")
	}
	for _, probe := range []string{"startupProbe", "livenessProbe", "readinessProbe"} {
		cmd, _ := at(helper, probe, "exec", "command").([]any)
		if !slices.Equal(cmd, []any{"/usr/local/bin/voidllm-ner", "healthcheck"}) || at(helper, probe, "httpGet") != nil {
			t.Errorf("%s = %v", probe, at(helper, probe))
		}
	}
	if got := at(one(t, docs, "Deployment"), "spec", "strategy"); got != nil {
		t.Errorf("strategy without persistence = %v", got)
	}
	if got := at(one(t, docs, "Deployment"), "spec", "template", "spec", "volumes", "ner-data", "emptyDir", "sizeLimit"); got != "4Gi" {
		t.Errorf("sizeLimit = %v", got)
	}
	if at(helper, "securityContext", "readOnlyRootFilesystem") != true {
		t.Error("the helper lacks the security context")
	}
	volumes := at(one(t, docs, "Deployment"), "spec", "template", "spec", "volumes")
	for _, v := range []string{"ner-socket", "ner-data"} {
		if at(volumes, v, "emptyDir") == nil {
			t.Errorf("%s is not an emptyDir", v)
		}
	}
}

func TestNERSidecarOptions(t *testing.T) {
	docs := manifests(t, sidecar, "secrets.existingSecret=mine",
		"pii.ner.model=gliner-multi-pii-v1", "pii.ner.timeout=10s",
		"pii.ner.sidecar.image.digest=sha256:abc",
		"pii.ner.sidecar.persistence.enabled=true",
		"pii.ner.sidecar.resources.limits.nvidia\\.com/gpu=1",
		"pii.ner.sidecar.extraEnv[0].name=HTTPS_PROXY", "pii.ner.sidecar.extraEnv[0].value=http://proxy:3128",
	)
	cfg := loadConfig(t, renderedConfig(t, docs))
	if n := cfg.Settings.PII.NER; n.Model != "gliner-multi-pii-v1" || n.Timeout.String() != "10s" {
		t.Errorf("unexpected ner config: %+v", n)
	}
	helper := at(containers(t, docs), "voidllm-ner")
	if at(helper, "env", "VOIDLLM_NER_MODEL", "value") != "gliner-multi-pii-v1" {
		t.Error("the helper does not get the model")
	}
	if at(helper, "env", "HTTPS_PROXY", "value") != "http://proxy:3128" {
		t.Error("extraEnv is missing")
	}
	if at(helper, "env", "VOIDLLM_NER_TOKEN", "valueFrom", "secretKeyRef", "name") != "mine" {
		t.Error("the token does not come from the existing Secret")
	}
	if got := at(helper, "image"); got != "ghcr.io/voidmind-io/voidllm-ner@sha256:abc" {
		t.Errorf("image = %v", got)
	}
	if at(helper, "resources", "limits", "nvidia.com/gpu") == nil {
		t.Error("extra resources are missing")
	}
	// Recreate would fail a server-side apply over an existing Deployment.
	strategy := at(one(t, docs, "Deployment"), "spec", "strategy")
	if at(strategy, "type") != "RollingUpdate" || at(strategy, "rollingUpdate", "maxSurge") != 0 ||
		at(strategy, "rollingUpdate", "maxUnavailable") != 1 {
		t.Errorf("strategy = %v, want maxSurge 0", strategy)
	}
	var claims []any
	for _, pvc := range docs["PersistentVolumeClaim"] {
		claims = append(claims, at(pvc, "metadata", "name"))
	}
	if !slices.Contains(claims, any("rel-voidllm-ner-data")) {
		t.Errorf("claims = %v", claims)
	}
}

func TestNERRemote(t *testing.T) {
	for name, c := range map[string]struct {
		set, source, key string
	}{
		"configmap": {"pii.ner.remote.ca.configMapName=ner-ca-cm", "configMap", "name"},
		"secret":    {"pii.ner.remote.ca.secretName=ner-ca-secret", "secret", "secretName"},
	} {
		t.Run(name, func(t *testing.T) {
			docs := manifests(t, remote, nerURL, nerSet, c.set, "migrations.hook.enabled=true")
			raw := renderedConfig(t, docs)
			if !strings.Contains(raw, "ca_file: /etc/voidllm-ner-ca/ca.crt") {
				t.Fatalf("no ca_file:\n%s", raw)
			}
			cfg := loadConfig(t, raw)
			if n := cfg.Settings.PII.NER; n.Mode != config.NERModeRemote || n.URL != "https://ner.example.internal:8443" {
				t.Errorf("unexpected ner config: %+v", n)
			}
			if len(containers(t, docs)) != 1 {
				t.Error("remote mode renders a second container")
			}
			pod := at(one(t, docs, "Deployment"), "spec", "template", "spec")
			if at(pod, "volumes", "ner-ca", c.source, c.key) == nil {
				t.Error("no CA volume")
			}
			if at(containers(t, docs)[0], "volumeMounts", "ner-ca", "mountPath") != "/etc/voidllm-ner-ca" {
				t.Error("the CA is not mounted")
			}
			// The hook Job loads the previous config and does not read the file.
			job := at(one(t, docs, "Job"), "spec", "template", "spec")
			if at(job, "volumes", "ner-ca") != nil {
				t.Error("the migration Job mounts the CA")
			}
		})
	}
	t.Run("system certificates", func(t *testing.T) {
		docs := manifests(t, remote, nerURL, nerSet, "pii.ner.modelSha256="+strings.Repeat("ab", 32))
		cfg := loadConfig(t, renderedConfig(t, docs))
		if n := cfg.Settings.PII.NER; n.CAFile != "" || n.ModelSHA256 == "" {
			t.Errorf("unexpected ner config: %+v", n)
		}
	})
}

// egressRule returns the ports of the egress rule that allows peers labelled
// app=ner.
func egressRule(t *testing.T, docs map[string][]map[string]any) []any {
	t.Helper()
	rules, _ := at(one(t, docs, "NetworkPolicy"), "spec", "egress").([]any)
	for _, r := range rules {
		to, _ := at(r, "to").([]any)
		if len(to) == 1 && at(to[0], "podSelector", "matchLabels", "app") == "ner" {
			ports, _ := at(r, "ports").([]any)
			return ports
		}
	}
	return nil
}

func TestNERRemoteNetworkPolicy(t *testing.T) {
	peer := "networkPolicy.egress.ner.to[0].podSelector.matchLabels.app=ner"
	for name, c := range map[string]struct {
		sets []string
		port int
	}{
		"port of the URL":    {[]string{nerURL}, 8443},
		"URL without a port": {[]string{"pii.ner.remote.url=https://ner.example.internal"}, 443},
		"port of the pod":    {[]string{nerURL, "networkPolicy.egress.ner.port=9443"}, 9443},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sets := append([]string{remote, nerSet, "networkPolicy.enabled=true", peer}, c.sets...)
			ports := egressRule(t, manifests(t, sets...))
			if len(ports) != 1 || at(ports[0], "port") != c.port {
				t.Errorf("ports = %v, want %d", ports, c.port)
			}
		})
	}
}

// The rules that let VoidLLM reach a helper without a peer rule.
func TestNERRemoteNetworkPolicyWithoutPeers(t *testing.T) {
	rules := func(t *testing.T, sets ...string) (https, extra []any) {
		t.Helper()
		docs := manifests(t, append([]string{remote, nerSet, "networkPolicy.enabled=true"}, sets...)...)
		all, _ := at(one(t, docs, "NetworkPolicy"), "spec", "egress").([]any)
		for _, r := range all {
			to, _ := at(r, "to").([]any)
			switch {
			case len(to) == 1 && at(to[0], "ipBlock", "cidr") == "0.0.0.0/0":
				https = append(https, r)
			case len(to) == 1 && at(to[0], "podSelector", "matchLabels", "app") == "helper":
				extra = append(extra, r)
			}
		}
		return https, extra
	}
	port := func(t *testing.T, rules []any, want int) {
		t.Helper()
		if len(rules) != 1 {
			t.Fatalf("rules = %v, want one", rules)
		}
		ports, _ := at(rules[0], "ports").([]any)
		if len(ports) != 1 || at(ports[0], "port") != want {
			t.Errorf("ports = %v, want %d", ports, want)
		}
	}
	// A public host on 443 is covered by the https rule.
	for name, url := range map[string]string{
		"public name":                 "https://ner.example.com",
		"public name that starts 10.": "https://10.example.com",
		"public address":              "https://203.0.113.7",
		"port written with zeros":     "https://ner.example.com:00443",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			https, _ := rules(t, "pii.ner.remote.url="+url)
			port(t, https, 443)
			if except, _ := at(https[0], "to").([]any); len(at(except[0], "ipBlock", "except").([]any)) != 6 {
				t.Errorf("rule = %v", https[0])
			}
		})
	}
	// extraEgress is an explicit way to allow any other helper.
	for name, c := range map[string]struct {
		url  string
		port int
	}{
		"extraEgress and a port":    {"https://ner.example.internal:8443", 8443},
		"extraEgress and a service": {"https://ner.ns.svc", 443},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, extra := rules(t, "pii.ner.remote.url="+c.url,
				"networkPolicy.extraEgress[0].to[0].podSelector.matchLabels.app=helper",
				fmt.Sprintf("networkPolicy.extraEgress[0].ports[0].port=%d", c.port))
			port(t, extra, c.port)
		})
	}
	t.Run("changed except list", func(t *testing.T) {
		t.Parallel()
		https, _ := rules(t, "pii.ner.remote.url=https://ner.ns.svc",
			"networkPolicy.egress.https.except={169.254.0.0/16}")
		port(t, https, 443)
		to, _ := at(https[0], "to").([]any)
		if except, _ := at(to[0], "ipBlock", "except").([]any); len(except) != 1 || except[0] != "169.254.0.0/16" {
			t.Errorf("except = %v", except)
		}
	})
}

// Without a peer rule the https rule is the only way out on 443, and it
// excludes private ranges.
func TestNERRemoteNetworkPolicyPrivateHost(t *testing.T) {
	for _, host := range []string{
		"10.1.2.3", "172.16.0.1", "172.31.255.1", "192.168.1.1:443", "169.254.1.1", "100.64.0.1", "127.0.0.1",
		"[fd00::1]", "ner:00443", "10.1.2.3:00443", "ner", "ner.", "ner.ns.svc", "ner.ns.svc.cluster.local", "NER.ns.SVC",
	} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			out, err := helmTemplate(t, remote, nerSet, "networkPolicy.enabled=true",
				"pii.ner.remote.url=https://"+strings.NewReplacer("[", `\[`, "]", `\]`).Replace(host))
			if err == nil || !strings.Contains(out, "inside the cluster or a private network") {
				t.Errorf("err = %v\n%s", err, out)
			}
		})
	}
}

// Null and missing maps must not crash the templates.
func TestNERMissingValues(t *testing.T) {
	for name, sets := range map[string][]string{
		"null ner":            {"pii.ner=null"},
		"null persistence":    {sidecar, nerSet, "pii.ner.sidecar.persistence=null"},
		"null resources":      {sidecar, nerSet, "pii.ner.sidecar.resources=null"},
		"null ca":             {remote, nerSet, nerURL, "pii.ner.remote.ca=null"},
		"null egress ner":     {remote, nerSet, "pii.ner.remote.url=https://ner.example.com", "networkPolicy.enabled=true", "networkPolicy.egress.ner=null"},
		"null sidecar unused": {remote, nerSet, nerURL, "pii.ner.sidecar=null"},
		"null remote unused":  {sidecar, nerSet, "pii.ner.remote=null"},
		"bare claim": {sidecar, nerSet, "pii.ner.sidecar.persistence.enabled=true", "pii.ner.sidecar.persistence.size=null",
			"pii.ner.sidecar.persistence.accessModes=null"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			manifests(t, sets...)
		})
	}
}

func TestNERRenderFailures(t *testing.T) {
	for name, c := range map[string]struct {
		sets []string
		want string
	}{
		"unknown mode":          {[]string{"pii.ner.mode=managed"}, "must be disabled, sidecar or remote"},
		"sidecar without token": {[]string{sidecar}, "needs a token"},
		"null sidecar":          {[]string{sidecar, nerSet, "pii.ner.sidecar=null"}, "--reset-then-reuse-values"},
		"null image":            {[]string{sidecar, nerSet, "pii.ner.sidecar.image=null"}, "--reset-then-reuse-values"},
		"null remote":           {[]string{remote, nerSet, "pii.ner.remote=null"}, "needs pii.ner.remote.url"},
		"short model hash":      {[]string{sidecar, nerSet, "pii.ner.modelSha256=abc"}, "64 lowercase hex"},
		"upper case model hash": {[]string{sidecar, nerSet, "pii.ner.modelSha256=" + strings.Repeat("AB", 32)}, "64 lowercase hex"},
		"port 0":                {[]string{remote, nerSet, "pii.ner.remote.url=https://ner:0"}, "between 1 and 65535"},
		"port too large":        {[]string{remote, nerSet, "pii.ner.remote.url=https://ner:65536"}, "between 1 and 65535"},
		"port not a number":     {[]string{remote, nerSet, "pii.ner.remote.url=https://ner:abc"}, "needs pii.ner.remote.url"},
		"remote without token":  {[]string{remote, nerURL}, "needs a token"},
		"short token":           {[]string{sidecar, "secrets.nerToken=short"}, "at least 32"},
		"quote in token":        {[]string{sidecar, "secrets.nerToken=" + strings.Repeat("a", 32) + "'"}, "at least 32"},
		"two models":            {[]string{sidecar, nerSet, "pii.ner.model=x", "pii.ner.modelSha256=y"}, "are exclusive"},
		"remote without url":    {[]string{remote, nerSet}, "needs pii.ner.remote.url"},
		"http url":              {[]string{remote, nerSet, "pii.ner.remote.url=http://ner:8443"}, "needs pii.ner.remote.url"},
		"url with user":         {[]string{remote, nerSet, "pii.ner.remote.url=https://u:p@ner"}, "needs pii.ner.remote.url"},
		"two CA sources": {[]string{remote, nerSet, nerURL, "pii.ner.remote.ca.secretName=a", "pii.ner.remote.ca.configMapName=b"},
			"set only one of"},
		"netpol without peers": {[]string{remote, nerSet, nerURL, "networkPolicy.enabled=true"}, "set networkPolicy.egress.ner.to"},
		"netpol without https rule": {[]string{remote, nerSet, "pii.ner.remote.url=https://ner", "networkPolicy.enabled=true",
			"networkPolicy.egress.https.enabled=false"}, "set networkPolicy.egress.ner.to"},
		"extraEgress under egress": {[]string{remote, nerSet, nerURL, "networkPolicy.enabled=true",
			"networkPolicy.egress.extraEgress[0].ports[0].port=8443"}, "set networkPolicy.egress.ner.to"},
		"volume with replicas": {[]string{sidecar, nerSet, "pii.ner.sidecar.persistence.enabled=true", "replicaCount=2",
			"allowPerInstanceLimits=true"}, "belongs to that helper alone"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := helmTemplate(t, append([]string{noSchema}, c.sets...)...)
			if err == nil {
				t.Fatal("render succeeded")
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("message does not say %q:\n%s", c.want, out)
			}
		})
	}
}

func TestNERSidecarGPU(t *testing.T) {
	const gpu = "pii.ner.sidecar.device=cuda"
	docs := manifests(t, sidecar, nerSet, gpu, "pii.ner.model="+modelstore.GPUModelID,
		"pii.ner.sidecar.runtimeClassName=nvidia", "migrations.hook.enabled=true", `pii.ner.sidecar.resources.limits.nvidia\.com/gpu=1`)
	pod := at(one(t, docs, "Deployment"), "spec", "template", "spec")
	if got := at(pod, "runtimeClassName"); got != "nvidia" {
		t.Errorf("runtimeClassName = %v", got)
	}
	helper := at(pod, "containers", "voidllm-ner")
	if got := at(helper, "env", "VOIDLLM_NER_DEVICE", "value"); got != "cuda" {
		t.Errorf("device = %v", got)
	}
	if got := at(helper, "resources", "limits", "nvidia.com/gpu"); got != 1 {
		t.Errorf("gpu limit = %v", got)
	}
	// The migration Job runs no helper and takes no GPU runtime.
	if len(docs["Job"]) == 0 {
		t.Fatal("no migration Job rendered")
	}
	for _, job := range docs["Job"] {
		if got := at(job, "spec", "template", "spec", "runtimeClassName"); got != nil {
			t.Errorf("migration Job has runtimeClassName %v", got)
		}
	}
	loadConfig(t, renderedConfig(t, docs))

	// An own model is checked by the helper.
	manifests(t, sidecar, nerSet, gpu, "pii.ner.modelSha256="+strings.Repeat("ab", 32))

	cpu := manifests(t, sidecar, nerSet)
	for _, c := range containers(t, cpu) {
		if at(c, "env", "VOIDLLM_NER_DEVICE") != nil {
			t.Error("the CPU sets VOIDLLM_NER_DEVICE")
		}
	}
}

func TestNERSidecarGPURefused(t *testing.T) {
	const gpu = "pii.ner.sidecar.device=cuda"
	for name, c := range map[string]struct {
		sets []string
		want string
	}{
		"default model":  {[]string{gpu}, "needs a model that is not quantized"},
		"int8 model":     {[]string{gpu, "pii.ner.model=" + modelstore.DefaultModelID}, "is quantized (INT8)"},
		"unknown device": {[]string{"pii.ner.sidecar.device=rocm"}, "must be cpu or cuda"},
	} {
		out, err := helmTemplate(t, append([]string{noSchema, sidecar, nerSet}, c.sets...)...)
		if err == nil || !strings.Contains(out, c.want) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}

// TestNERQuantizedModelsMatchCatalog keeps the list the chart refuses on a GPU
// equal to the catalog.
func TestNERQuantizedModelsMatchCatalog(t *testing.T) {
	models, err := modelstore.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range models {
		out, err := helmTemplate(t, sidecar, nerSet, "pii.ner.sidecar.device=cuda", "pii.ner.model="+m.ID)
		if (err != nil) != m.Quantized {
			t.Errorf("%s (quantized %v): %v\n%s", m.ID, m.Quantized, err, out)
		}
	}
}

// TestNERSidecarExtraEnv checks that extraEnv cannot override what the chart
// sets for the helper, where the later entry would win without a word.
func TestNERSidecarExtraEnv(t *testing.T) {
	env := func(name, value string) []string {
		return []string{"pii.ner.sidecar.extraEnv[0].name=" + name, "pii.ner.sidecar.extraEnv[0].value=" + value}
	}
	list := func(items string) []string { return []string{"json:pii.ner.sidecar.extraEnv=[" + items + "]"} }
	gpuID := list(`{"name":"VOIDLLM_NER_GPU_ID","value":"1"}`)
	cuda := []string{"pii.ner.sidecar.device=cuda", "pii.ner.model=" + modelstore.GPUModelID}
	for name, c := range map[string]struct {
		sets    []string
		refused bool
	}{
		"cuda against cpu":     {env("VOIDLLM_NER_DEVICE", "cuda"), true},
		"cpu against cuda":     {append(env("VOIDLLM_NER_DEVICE", "cpu"), cuda...), true},
		"empty against cuda":   {append(env("VOIDLLM_NER_DEVICE", ""), cuda...), true},
		"same device":          {append(env("VOIDLLM_NER_DEVICE", "cuda"), cuda...), false},
		"cpu stated":           {env("VOIDLLM_NER_DEVICE", "cpu"), false},
		"device from a secret": {append([]string{"pii.ner.sidecar.extraEnv[0].name=VOIDLLM_NER_DEVICE", "pii.ner.sidecar.extraEnv[0].valueFrom.fieldRef.fieldPath=metadata.name"}, cuda...), true},
		"gpu id on the cpu":    {gpuID, true},
		"gpu id on the gpu":    {append(gpuID, cuda...), false},
		"empty gpu id":         {env("VOIDLLM_NER_GPU_ID", ""), false},
		"null element":         {list(`null,{"name":"HTTPS_PROXY","value":"http://proxy:3128"}`), false},
		"null before override": {list(`null,{"name":"VOIDLLM_NER_DEVICE","value":"cuda"}`), true},
		"null valueFrom":       {list(`{"name":"VOIDLLM_NER_DEVICE","value":"cpu","valueFrom":null}`), false},
		"empty model":          {env("VOIDLLM_NER_MODEL", ""), false},
		"empty over a model":   {append(env("VOIDLLM_NER_MODEL", ""), "pii.ner.model="+modelstore.GPUModelID), true},
		"token":                {env("VOIDLLM_NER_TOKEN", nerToken), true},
		"socket":               {env("VOIDLLM_NER_SOCKET", "/tmp/s.sock"), true},
		"other model":          {env("VOIDLLM_NER_MODEL", modelstore.GPUModelID), true},
		"default model stated": {env("VOIDLLM_NER_MODEL", modelstore.DefaultModelID), false},
		"model and own model":  {append(env("VOIDLLM_NER_MODEL", modelstore.DefaultModelID), "pii.ner.modelSha256="+strings.Repeat("ab", 32)), true},
		"unrelated":            {env("HTTPS_PROXY", "http://proxy:3128"), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := helmTemplate(t, append([]string{sidecar, nerSet}, c.sets...)...)
			if (err != nil) != c.refused {
				t.Errorf("refused %v, want %v\n%s", err != nil, c.refused, out)
			}
			if c.refused && !strings.Contains(out, "pii.ner.sidecar.extraEnv") {
				t.Errorf("the message does not name extraEnv:\n%s", out)
			}
		})
	}
}
