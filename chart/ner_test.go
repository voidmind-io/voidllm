package chart_test

import (
	"encoding/pem"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/voidmind-io/voidllm/internal/config"
)

const (
	nerToken = "0123456789abcdef0123456789abcdef"
	nerSet   = "secrets.nerToken=" + nerToken
	sidecar  = "pii.ner.mode=sidecar"
	remote   = "pii.ner.mode=remote"
	nerURL   = "pii.ner.remote.url=https://ner.example.internal:8443"
)

// helmTemplate renders the chart and returns the output of helm, which holds
// the message when the render fails.
func helmTemplate(t *testing.T, sets ...string) (string, error) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not installed")
	}
	args := []string{"template", "rel", "voidllm", "--set", "secrets.adminKey=a", "--set", "secrets.encryptionKey=b"}
	for _, s := range sets {
		args = append(args, "--set", s)
	}
	out, err := exec.Command(helm, args...).CombinedOutput()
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
	if got := at(one(t, docs, "Deployment"), "spec", "strategy", "type"); got != "Recreate" {
		t.Errorf("strategy = %v", got)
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
	ca := filepath.Join(t.TempDir(), "unused")
	for name, c := range map[string]struct {
		set, source, key string
	}{
		"configmap": {"pii.ner.remote.ca.configMapName=ner-ca-cm", "configMap", "name"},
		"secret":    {"pii.ner.remote.ca.secretName=ner-ca-secret", "secret", "secretName"},
	} {
		t.Run(name, func(t *testing.T) {
			docs := manifests(t, remote, nerURL, nerSet, c.set, "migrations.hook.enabled=true")
			raw := renderedConfig(t, docs)
			// The loader reads the CA file, which only exists in the pod.
			if !strings.Contains(raw, "ca_file: /etc/voidllm-ner-ca/ca.crt") {
				t.Fatalf("no ca_file:\n%s", raw)
			}
			writeCA(t, ca)
			cfg := loadConfig(t, strings.Replace(raw, "/etc/voidllm-ner-ca/ca.crt", ca, 1))
			if n := cfg.Settings.PII.NER; n.Mode != config.NERModeRemote || n.URL != "https://ner.example.internal:8443" {
				t.Errorf("unexpected ner config: %+v", n)
			}
			if len(containers(t, docs)) != 1 {
				t.Error("remote mode renders a second container")
			}
			// The hook Job validates the same config and needs the file too.
			for _, kind := range []string{"Deployment", "Job"} {
				pod := at(one(t, docs, kind), "spec", "template", "spec")
				if at(pod, "volumes", "ner-ca", c.source, c.key) == nil {
					t.Errorf("%s: no CA volume", kind)
				}
				list, _ := at(pod, "containers").([]any)
				if at(list[0], "volumeMounts", "ner-ca", "mountPath") != "/etc/voidllm-ner-ca" {
					t.Errorf("%s: the CA is not mounted", kind)
				}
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
			sets := append([]string{remote, nerSet, "networkPolicy.enabled=true", peer}, c.sets...)
			ports := egressRule(t, manifests(t, sets...))
			if len(ports) != 1 || at(ports[0], "port") != c.port {
				t.Errorf("ports = %v, want %d", ports, c.port)
			}
		})
	}
	// A public helper on 443 is covered by the https rule.
	manifests(t, remote, nerSet, "pii.ner.remote.url=https://ner.example.com", "networkPolicy.enabled=true")
}

func TestNERRenderFailures(t *testing.T) {
	for name, c := range map[string]struct {
		sets []string
		want string
	}{
		"unknown mode":          {[]string{"pii.ner.mode=managed"}, "must be disabled, sidecar or remote"},
		"sidecar without token": {[]string{sidecar}, "needs a token"},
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
		"volume with replicas": {[]string{sidecar, nerSet, "pii.ner.sidecar.persistence.enabled=true", "replicaCount=2",
			"allowPerInstanceLimits=true"}, "belongs to that helper alone"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := helmTemplate(t, c.sets...)
			if err == nil {
				t.Fatal("render succeeded")
			}
			if !strings.Contains(out, c.want) {
				t.Errorf("message does not say %q:\n%s", c.want, out)
			}
		})
	}
}

// writeCA writes a self-signed certificate to path.
func writeCA(t *testing.T, path string) {
	t.Helper()
	srv := httptest.NewTLSServer(nil)
	defer srv.Close()
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
