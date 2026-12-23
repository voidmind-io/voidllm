package config_test

// pii_ner_mode_test.go covers settings.pii.ner.mode and the keys of a sidecar
// or remote helper.

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
)

const nerModeToken = "tok-0123456789abcdefghijklmnopqrstuv"

func nerModeYAML(keys ...string) string {
	return nerYAML("    enabled: true\n    ner:\n      enabled: true\n      " + strings.Join(keys, "\n      ") + "\n")
}

func testCAFile(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ca"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return writeTemp(t, "ca.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
}

func TestPIINERMode_Valid(t *testing.T) {
	t.Setenv("NER_MODE_TEST_TOKEN", nerModeToken)
	custom := strings.Repeat("ab", 32)
	for name, keys := range map[string][]string{
		"managed explicit": {"mode: managed"},
		"sidecar":          {"mode: sidecar", "socket: /run/ner/ner.sock", "token: ${NER_MODE_TEST_TOKEN}"},
		"remote":           {"mode: remote", "url: https://ner.example:8443/base", "token: " + nerModeToken, "ca_file: " + testCAFile(t)},
		"custom model":     {"mode: sidecar", "socket: /s", "token: " + nerModeToken, "model_sha256: " + custom},
	} {
		cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", nerModeYAML(keys...)))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		n := cfg.Settings.PII.NER
		if !n.Managed() {
			if n.Binary != "" || n.ModelKind != "" || n.Token != nerModeToken {
				t.Errorf("%s: binary %q kind %q", name, n.Binary, n.ModelKind)
			}
			want := modelstore.DefaultModelID
			if n.ModelSHA256 != "" {
				want = ""
			}
			if n.Model != want {
				t.Errorf("%s: model = %q, want %q", name, n.Model, want)
			}
		}
	}
}

func TestPIINERMode_Invalid(t *testing.T) {
	t.Parallel()
	catalog, err := modelstore.LookupModel(modelstore.DefaultModelID)
	if err != nil {
		t.Fatal(err)
	}
	sidecar := []string{"mode: sidecar", "socket: /s", "token: " + nerModeToken}
	remote := []string{"mode: remote", "token: " + nerModeToken}
	type tc struct {
		keys []string
		want string
	}
	cases := []tc{
		{[]string{"mode: other"}, "mode must be"},
		{[]string{"token: " + nerModeToken}, "token only applies"},
		{[]string{"socket: /s"}, "socket only applies"},
		{[]string{"url: https://h"}, "url only applies"},
		{[]string{"ca_file: /x"}, "ca_file only applies"},
		{[]string{"model_sha256: " + strings.Repeat("a", 64)}, "model_sha256 only applies"},
		{[]string{"mode: sidecar", "token: " + nerModeToken}, "socket must be an absolute path"},
		{[]string{"mode: sidecar", "socket: rel/s", "token: " + nerModeToken}, "socket must be an absolute path"},
		{[]string{"mode: sidecar", "socket: /s"}, "token must be at least 32"},
		{[]string{"mode: sidecar", "socket: /s", "token: " + nerModeToken[:31]}, "token must be at least 32"},
		{append(sidecar[:3:3], "url: https://h"), "url only applies to mode remote"},
		{append(remote[:2:2], "url: http://h"), "https URL"},
		{append(remote[:2:2], "url: https://user:pw-secret@h"), "https URL"},
		{append(remote[:2:2], "url: https://h/?k=pw-secret"), "https URL"},
		{append(remote[:2:2], "url: \"https://h/#f\""), "https URL"},
		{append(remote[:2:2], "url: https://h?"), "https URL"},
		{remote, "https URL"},
		{append(remote[:2:2], "url: https://h:0"), "https URL"},
		{append(remote[:2:2], "url: https://h:65536"), "https URL"},
		{append(remote[:2:2], "url: \"https://h:\""), "https URL"},
		{append(remote[:2:2], "url: https://h", "socket: /s"), "socket only applies to mode sidecar"},
		{append(remote[:2:2], "url: https://h", "ca_file: certs/ca.pem"), "ca_file must be an absolute path"},
		{append(sidecar[:3:3], "model_sha256: "+strings.Repeat("A", 64)), "64 lowercase hex"},
		{append(sidecar[:3:3], "model_sha256: "+strings.Repeat("a", 64), "model: "+modelstore.DefaultModelID), "exclusive"},
		{append(sidecar[:3:3], "model_sha256: "+catalog.ModelSHA256), "set settings.pii.ner.model instead"},
		{append(sidecar[:3:3], "model: nope"), "unknown ner model"},
	}
	for key, value := range map[string]string{
		"binary": "voidllm-ner", "model_dir": "/m", "model_file": "m.onnx", "model_kind": "tokcls",
		"model_cache_dir": "/c", "registry": "h", "ort_dir": "/o", "workers": "1", "threads": "1", "socket_dir": "/d",
	} {
		cases = append(cases, tc{append(sidecar[:3:3], key+": "+value), "settings.pii.ner." + key + " only applies to mode managed"})
	}
	for _, c := range cases {
		_, _, err := config.Load(writeTemp(t, "voidllm.yaml", nerModeYAML(c.keys...)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: error = %v, want %q", c.keys, err, c.want)
			continue
		}
		if strings.Contains(err.Error(), "pw-secret") || strings.Contains(err.Error(), nerModeToken[:31]) {
			t.Errorf("%v: the error repeats a secret: %v", c.keys, err)
		}
	}
}

func TestPIINERConfig_JSONOmitsToken(t *testing.T) {
	t.Parallel()
	out, err := json.Marshal(config.PIINERConfig{Token: nerModeToken})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), nerModeToken) {
		t.Errorf("json = %s", out)
	}
}

func TestPIINERConfig_LogValueRedacts(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", slog.Any("ner", config.PIINERConfig{
		Token: nerModeToken, URL: "https://u:pw-secret@h:1/path-secret",
	}))
	if out := buf.String(); strings.Contains(out, nerModeToken) || strings.Contains(out, "secret") || !strings.Contains(out, "[REDACTED]") {
		t.Errorf("log = %s", out)
	}
}

func TestPIINERDevice(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gpuModel := "model: " + modelstore.GPUModelID
	for name, c := range map[string]struct {
		keys   []string
		device string
		want   string
	}{
		"default":             {nil, "cpu", ""},
		"cpu":                 {[]string{"device: cpu"}, "cpu", ""},
		"cuda with gliner":    {[]string{"device: cuda", "gpu_id: 1", gpuModel}, "cuda", ""},
		"cuda with model dir": {[]string{"device: cuda", "model_dir: " + dir}, "cuda", ""},
		"cuda default model":  {[]string{"device: cuda"}, "", "set settings.pii.ner.model: " + modelstore.GPUModelID},
		"cuda int8 model":     {[]string{"device: cuda", "model: " + modelstore.DefaultModelID}, "", "quantized"},
		"unknown device":      {[]string{"device: rocm"}, "", "must be cpu or cuda"},
		"gpu id with cpu":     {[]string{"gpu_id: 1"}, "", "gpu_id needs"},
		"negative gpu id":     {[]string{"device: cuda", "gpu_id: -1", gpuModel}, "", "gpu_id must be >= 0"},
		"sidecar device":      {[]string{"mode: sidecar", "socket: /s", "token: " + nerModeToken, "device: cpu"}, "", "settings.pii.ner.device only applies to mode managed"},
		"remote gpu id":       {[]string{"mode: remote", "url: https://ner.example", "token: " + nerModeToken, "gpu_id: 1"}, "", "settings.pii.ner.gpu_id only applies to mode managed"},
	} {
		cfg, _, err := config.Load(writeTemp(t, "voidllm.yaml", nerModeYAML(c.keys...)))
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want == "" && cfg.Settings.PII.NER.Device != c.device:
			t.Errorf("%s: device = %q, want %q", name, cfg.Settings.PII.NER.Device, c.device)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: error = %v, want %q", name, err, c.want)
		}
	}
}
