package modelstore

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// repoModelsDir is the models directory of the repository.
var repoModelsDir = filepath.Join("..", "..", "..", "..", "models")

func TestCatalogParsesAndHasDefault(t *testing.T) {
	t.Parallel()
	models, err := Catalog()
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(models) < 2 {
		t.Fatalf("catalog has %d models, want at least 2", len(models))
	}
	m, err := LookupModel(DefaultModelID)
	if err != nil {
		t.Fatalf("LookupModel(default): %v", err)
	}
	if m.Kind != "tokcls" {
		t.Errorf("default model kind = %q, want tokcls", m.Kind)
	}
	if _, err := LookupModel("gliner-multi-pii-v1"); err != nil {
		t.Errorf("LookupModel(gliner): %v", err)
	}
}

func TestLookupModelUnknown(t *testing.T) {
	t.Parallel()
	_, err := LookupModel("nope")
	if !errors.Is(err, ErrUnknownModel) || !strings.Contains(err.Error(), DefaultModelID) {
		t.Fatalf("LookupModel(nope) = %v, want ErrUnknownModel listing the available ids", err)
	}
}

func TestCatalogValidation(t *testing.T) {
	t.Parallel()
	good := func() Model {
		return Model{
			ID: "m", Ref: "ghcr.io/voidmind-io/models/m", Kind: "tokcls", ModelSHA256: strings.Repeat("b", 64), ONNXFile: "model.onnx", Labels: []string{"PERSON"},
			Files: []ModelFile{{Name: "model.onnx", SHA256: strings.Repeat("a", 64), Size: 10}},
		}
	}
	if err := good().validate(); err != nil {
		t.Fatalf("good model: %v", err)
	}
	tests := []struct {
		name string
		edit func(*Model)
	}{
		{"bad id", func(m *Model) { m.ID = "Bad/ID" }},
		{"bad ref", func(m *Model) { m.Ref = "no-slash" }},
		{"bad digest", func(m *Model) { m.Digest = "sha256:xyz" }},
		{"bad model sha", func(m *Model) { m.ModelSHA256 = "" }},
		{"bad kind", func(m *Model) { m.Kind = "x" }},
		{"no labels", func(m *Model) { m.Labels = nil }},
		{"traversal", func(m *Model) { m.Files[0].Name = "../model.onnx"; m.ONNXFile = "../model.onnx" }},
		{"absolute", func(m *Model) { m.Files[0].Name = "/model.onnx"; m.ONNXFile = "/model.onnx" }},
		{"three levels", func(m *Model) { m.Files[0].Name = "a/b/model.onnx"; m.ONNXFile = "a/b/model.onnx" }},
		{"hidden", func(m *Model) { m.Files[0].Name = ".model.onnx"; m.ONNXFile = ".model.onnx" }},
		{"bad hash", func(m *Model) { m.Files[0].SHA256 = "abc" }},
		{"zero size", func(m *Model) { m.Files[0].Size = 0 }},
		{"huge file", func(m *Model) { m.Files[0].Size = MaxFileBytes + 1 }},
		{"onnx missing", func(m *Model) { m.ONNXFile = "other.onnx" }},
		{"duplicate file", func(m *Model) { m.Files = append(m.Files, m.Files[0]) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := good()
			tc.edit(&m)
			if err := m.validate(); err == nil {
				t.Fatal("validate succeeded, want an error")
			}
		})
	}
}

func TestCheckPublishedNamesModelDir(t *testing.T) {
	t.Parallel()
	err := Model{ID: "x"}.CheckPublished()
	if !errors.Is(err, ErrNotPublished) || !strings.Contains(err.Error(), "model_dir") {
		t.Fatalf("CheckPublished = %v, want ErrNotPublished naming model_dir", err)
	}
	if err := (Model{Digest: "sha256:" + strings.Repeat("a", 64)}).CheckPublished(); err != nil {
		t.Fatalf("published model: %v", err)
	}
}

// publishInput is the layout of models/<id>.yaml.
type publishInput struct {
	ID           string `yaml:"id"`
	Kind         string `yaml:"kind"`
	Repo         string `yaml:"repo"`
	Revision     string `yaml:"revision"`
	License      string `yaml:"license"`
	ONNXFile     string `yaml:"onnx_file"`
	Notice       string `yaml:"notice"`
	NoticeSHA256 string `yaml:"notice_sha256"`
	Files        []struct {
		Name   string `yaml:"name"`
		SHA256 string `yaml:"sha256"`
		Size   int64  `yaml:"size"`
	} `yaml:"files"`
}

// TestCatalogMatchesPublishInput keeps catalog.json and the publishing input
// of the workflow in step, and the NOTICE files at the catalog hash.
func TestCatalogMatchesPublishInput(t *testing.T) {
	t.Parallel()
	models, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range models {
		t.Run(m.ID, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(repoModelsDir, m.ID+".yaml"))
			if err != nil {
				t.Fatalf("read publish input: %v", err)
			}
			var in publishInput
			if err := yaml.Unmarshal(raw, &in); err != nil {
				t.Fatalf("parse publish input: %v", err)
			}
			if in.ID != m.ID || in.Kind != m.Kind || in.Revision != m.Revision || in.License != m.License ||
				in.ONNXFile != m.ONNXFile || m.Source != "https://huggingface.co/"+in.Repo {
				t.Errorf("publish input metadata differs from the catalog")
			}
			want := map[string]ModelFile{}
			for _, f := range m.Files {
				want[f.Name] = f
			}
			if len(in.Files)+1 != len(m.Files) {
				t.Fatalf("publish input has %d files (+ notice), catalog has %d", len(in.Files), len(m.Files))
			}
			for _, f := range in.Files {
				c, ok := want[f.Name]
				if !ok || c.SHA256 != f.SHA256 || c.Size != f.Size {
					t.Errorf("file %q differs between publish input and catalog", f.Name)
				}
			}
			notice, err := os.ReadFile(filepath.Join("..", "..", "..", "..", in.Notice))
			if err != nil {
				t.Fatalf("read notice: %v", err)
			}
			sum := sha256.Sum256(notice)
			c := want[noticeFileName]
			if hex.EncodeToString(sum[:]) != c.SHA256 || int64(len(notice)) != c.Size || in.NoticeSHA256 != c.SHA256 {
				t.Errorf("NOTICE file does not match the catalog hash or size")
			}
		})
	}
}

// TestCatalogDigestMatchesFileHashes fails as soon as a manifest digest is
// pinned that does not belong to the files of the catalog: the manifest the
// workflow published is committed as models/<id>.manifest.json, its hash must
// be the pinned digest, and its layers must carry the catalog file hashes.
func TestCatalogDigestMatchesFileHashes(t *testing.T) {
	t.Parallel()
	models, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range models {
		if !m.Published() {
			continue
		}
		t.Run(m.ID, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join(repoModelsDir, m.ID+".manifest.json"))
			if err != nil {
				t.Fatalf("a pinned digest needs the published manifest in models/%s.manifest.json: %v", m.ID, err)
			}
			sum := sha256.Sum256(body)
			if "sha256:"+hex.EncodeToString(sum[:]) != m.Digest {
				t.Fatalf("the manifest file does not hash to the pinned digest")
			}
			if _, _, err := matchManifest(m, body); err != nil {
				t.Fatalf("manifest does not match the catalog files: %v", err)
			}
		})
	}
}

// TestCatalogQuantized keeps the flag that keeps a model off the GPU: an ONNX
// file named as quantized must carry it.
func TestCatalogQuantized(t *testing.T) {
	t.Parallel()
	models, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range models {
		named := strings.Contains(m.ONNXFile, "quant") || strings.Contains(m.ONNXFile, "int8") || strings.HasSuffix(m.ID, "-int8")
		if named != m.Quantized {
			t.Errorf("%s: quantized = %v", m.ID, m.Quantized)
		}
	}
	gpu, err := LookupModel(GPUModelID)
	if err != nil || gpu.Quantized {
		t.Errorf("GPU model %+v, %v", gpu, err)
	}
}
