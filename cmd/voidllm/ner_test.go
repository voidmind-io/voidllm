package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

// pullFixture starts a registry with a small model and returns the catalog
// lookup for it.
func pullFixture(t *testing.T) (func(string) (modelstore.Model, error), *nertest.Registry, map[string][]byte) {
	t.Helper()
	files := map[string][]byte{
		"NOTICE.txt":      []byte("notice\n"),
		"config.json":     []byte("{}"),
		"onnx/model.onnx": bytes.Repeat([]byte("w"), 10000),
	}
	const repo = "voidmind-io/models/cli-model"
	reg := nertest.NewRegistry(t, repo, "cli-model", "tokcls", files)
	m := modelstore.Model{
		ID: "cli-model", Ref: "ghcr.io/" + repo, Digest: reg.ManifestDigest, Kind: "tokcls",
		ONNXFile: "onnx/model.onnx", Labels: []string{"PERSON"}, ModelSHA256: strings.Repeat("c", 64),
	}
	for _, l := range reg.Layers {
		m.Files = append(m.Files, modelstore.ModelFile{Name: l.Name, SHA256: l.SHA256, Size: l.Size})
	}
	lookup := func(id string) (modelstore.Model, error) {
		if id != m.ID {
			return modelstore.Model{}, modelstore.ErrUnknownModel
		}
		return m, nil
	}
	return lookup, reg, files
}

func TestRunNERPullDownloadsIntoDir(t *testing.T) {
	t.Parallel()
	lookup, reg, files := pullFixture(t)
	dir := filepath.Join(t.TempDir(), "models")
	var out, errOut bytes.Buffer
	args := []string{"--model", "cli-model", "--dir", dir, "--registry", reg.Host()}
	if err := runNERPull(context.Background(), args, &out, &errOut, lookup, reg.Client()); err != nil {
		t.Fatalf("runNERPull: %v\n%s", err, errOut.String())
	}
	if !strings.Contains(out.String(), "cli-model") || !strings.Contains(out.String(), reg.ManifestDigest) {
		t.Errorf("output %q does not name the model and digest", out.String())
	}
	modelDir := filepath.Join(dir, "cli-model@sha256-"+strings.TrimPrefix(reg.ManifestDigest, "sha256:"))
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(modelDir, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("file %q: err %v, equal %v", name, err, bytes.Equal(got, want))
		}
	}
	if strings.Contains(errOut.String(), "token") {
		t.Errorf("log output mentions a token: %q", errOut.String())
	}

	// A second pull verifies the directory and downloads nothing.
	_, manifestsBefore, _ := reg.Requests()
	if err := runNERPull(context.Background(), args, &out, &errOut, lookup, reg.Client()); err != nil {
		t.Fatalf("second runNERPull: %v", err)
	}
	if _, manifests, _ := reg.Requests(); manifests != manifestsBefore {
		t.Error("second pull contacted the registry")
	}
}

// TestRunNERPullDefaultDir verifies that without --dir the model lands in the
// user cache directory, the place the server reads.
func TestRunNERPullDefaultDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	want, err := modelstore.DefaultCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	lookup, reg, _ := pullFixture(t)
	var out, errOut bytes.Buffer
	args := []string{"--model", "cli-model", "--registry", reg.Host()}
	if err := runNERPull(context.Background(), args, &out, &errOut, lookup, reg.Client()); err != nil {
		t.Fatalf("runNERPull: %v\n%s", err, errOut.String())
	}
	if !strings.Contains(out.String(), "dir:    "+want+string(filepath.Separator)) {
		t.Errorf("output %q does not place the model in %q", out.String(), want)
	}
}

func TestRunNERPullErrors(t *testing.T) {
	t.Parallel()
	lookup, reg, _ := pullFixture(t)
	var out, errOut bytes.Buffer
	if err := runNERPull(context.Background(), []string{"--model", "nope", "--dir", t.TempDir()}, &out, &errOut, lookup, reg.Client()); !errors.Is(err, modelstore.ErrUnknownModel) {
		t.Errorf("unknown model: err = %v", err)
	}
	if err := runNERPull(context.Background(), []string{"stray"}, &out, &errOut, lookup, reg.Client()); err == nil {
		t.Error("stray argument was accepted")
	}
}
