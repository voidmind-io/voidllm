// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

//go:build cgo && ORT

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/license"
	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/ner/internal/model"
)

// TestServeRealModel runs serve mode with a license and the real runtime. The
// local test model is the catalog model, so the catalog hash has to hold with
// the settings serve mode loads catalog models with.
func TestServeRealModel(t *testing.T) {
	ort, dir := os.Getenv("NER_ORT_DIR"), os.Getenv("NER_DISTIL_DIR")
	if ort == "" || dir == "" {
		if os.Getenv("NER_REQUIRE") == "1" {
			t.Fatal("NER_ORT_DIR and NER_DISTIL_DIR are required")
		}
		t.Skip("NER_ORT_DIR and NER_DISTIL_DIR are not set")
	}
	catalog, err := modelstore.LookupModel(modelstore.DefaultModelID)
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	f.env[licenseEnv] = licenseKey(t, license.FeatureSSOOIDC)
	f.deps.open = model.Open
	f.args = append(f.args, "-listen", "127.0.0.1:0", "-model-dir", dir, "-onnx", catalog.ONNXFile,
		"-expect-model-sha", catalog.ModelSHA256, "-ort-dir", ort, "-workers", "1")
	r := f.start()
	c := &http.Client{Timeout: time.Minute}
	url := "http://" + r.addr.String()
	deadline := time.After(2 * time.Minute)
	for {
		code, body := call(t, c, http.MethodGet, url+"/readyz", "")
		if code == http.StatusOK {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("not ready: %d %s", code, body)
		case <-time.After(50 * time.Millisecond):
		}
	}
	req, err := http.NewRequest(http.MethodPost, url+"/v1/detect", strings.NewReader(`{"texts":["Gestern traf ich Peter Müller in Graz."]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	var found struct {
		Spans []struct{ Type string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&found); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || len(found.Spans) == 0 {
		t.Errorf("detect = %d, %d spans", resp.StatusCode, len(found.Spans))
	}
}
