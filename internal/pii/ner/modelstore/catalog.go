// Package modelstore holds the catalog of the NER models and downloads and
// verifies them. VoidLLM and the voidllm-ner helper share it, so it is a leaf
// package: it depends on the standard library alone.
package modelstore

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// DefaultModelID is the catalog model used when NER is enabled without an
// explicit model.
const DefaultModelID = "distilbert-multilingual-ner-int8"

// GPUModelID is the catalog model to name when another one cannot run on a
// GPU.
const GPUModelID = "gliner-multi-pii-v1"

// Limits that apply to every catalog entry. They bound what a download can
// write to disk, whatever the catalog says.
const (
	// MaxFileBytes is the largest size one model file may have.
	MaxFileBytes int64 = 2 << 30
	// MaxModelBytes is the largest summed size of the files of one model.
	MaxModelBytes int64 = 4 << 30
	// maxModelFiles is the largest number of files of one model.
	maxModelFiles = 32
)

// catalogJSON is the embedded model catalog.
//
//go:embed catalog.json
var catalogJSON []byte

var (
	// ErrUnknownModel reports a model id that is not in the catalog.
	ErrUnknownModel = errors.New("unknown ner model")
	// ErrNotPublished reports a catalog model whose signed artifact has no
	// pinned manifest digest yet, so it cannot be downloaded.
	ErrNotPublished = errors.New("ner model is not published yet")

	hexSHA256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
	modelIDRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)
	fileNameRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	registryRe  = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?$`)
	repoPathRe  = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)
)

// ModelFile is one file of a catalog model.
type ModelFile struct {
	// Name is the slash separated path of the file inside the model
	// directory. It is the only source of file names: a name found in a
	// registry manifest is never used for a path.
	Name string `json:"name"`
	// SHA256 is the lowercase hex SHA-256 of the file content.
	SHA256 string `json:"sha256"`
	// Size is the exact size of the file in bytes.
	Size int64 `json:"size"`
}

// Model is a vetted NER model that is published as a signed OCI artifact.
type Model struct {
	// ID is the catalog id used in settings.pii.ner.model.
	ID string `json:"id"`
	// Ref is the OCI repository, host included, without tag or digest.
	Ref string `json:"ref"`
	// Digest is the pinned manifest digest (sha256:<hex>). Empty means the
	// artifact has not been published yet.
	Digest string `json:"digest"`
	// Kind is the helper model kind, "tokcls" or "gliner".
	Kind string `json:"kind"`
	// ONNXFile is the name of the ONNX file, one of Files.
	ONNXFile string `json:"onnx_file"`
	// Labels are the contract labels the model supports.
	Labels []string `json:"labels"`
	// Quantized says that the model is quantized to INT8. Such a model runs
	// partly on the CPU, so it cannot be used with a GPU.
	Quantized bool `json:"quantized,omitempty"`
	// License is the SPDX identifier of the model license.
	License string `json:"license"`
	// Source is the upstream location of the files; documentation only.
	Source string `json:"source"`
	// Revision is the upstream revision of the files; documentation only.
	Revision string `json:"revision"`
	// ModelSHA256 is the model hash the helper computes over the files it
	// loads (the sha256 of its ready line). VoidLLM passes it to the helper,
	// which refuses to start on any other files.
	ModelSHA256 string `json:"model_sha256"`
	// Files lists every file with its expected hash and size.
	Files []ModelFile `json:"files"`
}

// catalogFile is the JSON layout of catalog.json.
type catalogFile struct {
	Models []Model `json:"models"`
}

// Catalog returns the embedded model catalog, sorted by id. It returns an
// error when the catalog is malformed; the build tests keep that from
// happening in a release.
func Catalog() ([]Model, error) {
	models, err := loadCatalog()
	if err != nil {
		return nil, err
	}
	out := make([]Model, len(models))
	for i, m := range models {
		m.Labels = slices.Clone(m.Labels)
		m.Files = slices.Clone(m.Files)
		out[i] = m
	}
	return out, nil
}

// loadCatalog parses the embedded catalog once. Catalog hands out copies.
var loadCatalog = sync.OnceValues(func() ([]Model, error) { return parseCatalog(catalogJSON) })

// LookupModel returns the catalog model with the given id.
func LookupModel(id string) (Model, error) {
	models, err := Catalog()
	if err != nil {
		return Model{}, err
	}
	for _, m := range models {
		if m.ID == id {
			return m, nil
		}
	}
	return Model{}, fmt.Errorf("%w %q (available: %s)", ErrUnknownModel, id, strings.Join(modelIDs(models), ", "))
}

// modelIDs returns the ids of models.
func modelIDs(models []Model) []string {
	ids := make([]string, len(models))
	for i, m := range models {
		ids[i] = m.ID
	}
	return ids
}

// parseCatalog decodes and validates a catalog document.
func parseCatalog(data []byte) ([]Model, error) {
	var doc catalogFile
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse ner catalog: %w", err)
	}
	seen := make(map[string]bool, len(doc.Models))
	for _, m := range doc.Models {
		if err := m.validate(); err != nil {
			return nil, fmt.Errorf("ner catalog model %q: %w", m.ID, err)
		}
		if seen[m.ID] {
			return nil, fmt.Errorf("ner catalog: duplicate model %q", m.ID)
		}
		seen[m.ID] = true
	}
	sort.Slice(doc.Models, func(i, j int) bool { return doc.Models[i].ID < doc.Models[j].ID })
	return doc.Models, nil
}

// validate checks the invariants the download relies on.
func (m Model) validate() error {
	if !modelIDRe.MatchString(m.ID) {
		return errors.New("invalid id")
	}
	if _, _, err := splitRef(m.Ref); err != nil {
		return err
	}
	if m.Digest != "" && !validDigest(m.Digest) {
		return errors.New("invalid digest")
	}
	if !hexSHA256Re.MatchString(m.ModelSHA256) {
		return errors.New("invalid model_sha256")
	}
	if m.Kind != "tokcls" && m.Kind != "gliner" {
		return fmt.Errorf("invalid kind %q", m.Kind)
	}
	if len(m.Labels) == 0 {
		return errors.New("no labels")
	}
	if len(m.Files) == 0 || len(m.Files) > maxModelFiles {
		return errors.New("invalid number of files")
	}
	names := make(map[string]bool, len(m.Files))
	var total int64
	for _, f := range m.Files {
		if err := f.validate(); err != nil {
			return fmt.Errorf("file %q: %w", f.Name, err)
		}
		if names[f.Name] {
			return fmt.Errorf("duplicate file %q", f.Name)
		}
		names[f.Name] = true
		total += f.Size
	}
	if total > MaxModelBytes {
		return errors.New("model exceeds the total size limit")
	}
	if !names[m.ONNXFile] {
		return fmt.Errorf("onnx_file %q is not in files", m.ONNXFile)
	}
	return nil
}

// validate checks that the file name is a plain relative path of at most two
// elements and that hash and size are usable.
func (f ModelFile) validate() error {
	if !validFileName(f.Name) {
		return errors.New("invalid name")
	}
	if !hexSHA256Re.MatchString(f.SHA256) {
		return errors.New("invalid sha256")
	}
	if f.Size <= 0 || f.Size > MaxFileBytes {
		return errors.New("size out of range")
	}
	return nil
}

// validFileName reports whether name is a clean relative path of one or two
// elements, each made of safe characters and not starting with a dot.
func validFileName(name string) bool {
	if name == "" || path.Clean(name) != name {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > 2 {
		return false
	}
	for _, p := range parts {
		if !fileNameRe.MatchString(p) {
			return false
		}
	}
	return true
}

// validDigest reports whether d is a "sha256:<64 hex>" digest.
func validDigest(d string) bool {
	hexPart, ok := strings.CutPrefix(d, "sha256:")
	return ok && hexSHA256Re.MatchString(hexPart)
}

// splitRef splits an OCI repository reference into registry host and
// repository path.
func splitRef(ref string) (host, repo string, err error) {
	host, repo, ok := strings.Cut(ref, "/")
	if !ok || !ValidRegistry(host) || !repoPathRe.MatchString(repo) {
		return "", "", errors.New("invalid ref")
	}
	return host, repo, nil
}

// ValidRegistry reports whether s is a registry host with an optional port,
// without scheme or path.
func ValidRegistry(s string) bool {
	if !registryRe.MatchString(s) {
		return false
	}
	_, port, hasPort := strings.Cut(s, ":")
	if !hasPort {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// Published reports whether the model has a pinned manifest digest.
func (m Model) Published() bool { return m.Digest != "" }

// CheckPublished returns ErrNotPublished, with a hint at the local model
// directory alternative, when the model has no pinned manifest digest.
func (m Model) CheckPublished() error {
	if m.Published() {
		return nil
	}
	return fmt.Errorf("%w: %q has no pinned digest in this build; set settings.pii.ner.model_dir to a local model directory instead", ErrNotPublished, m.ID)
}
