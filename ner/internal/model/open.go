package model

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/voidmind-io/voidllm/ner/internal/labels"
)

// Kind selects the inference pipeline for a model.
type Kind string

// Supported model kinds.
const (
	// KindTokCls is a token-classification model (for example DistilBERT NER).
	KindTokCls Kind = "tokcls"
	// KindGLiNER is a zero-shot GLiNER model.
	KindGLiNER Kind = "gliner"
)

// Config describes the model to load.
type Config struct {
	// Dir holds config.json, tokenizer.json and the ONNX file.
	Dir string
	// ONNX is the ONNX file relative to Dir (for example "onnx/model.onnx").
	// When empty, Dir (or Dir/onnx) must hold exactly one .onnx file.
	ONNX string
	// Name is the human-readable model name used in the model id.
	Name string
	// Kind selects the pipeline.
	Kind Kind
	// ORTDir is the directory holding the ONNX Runtime shared library (libonnxruntime.so).
	ORTDir string
	// Workers is the number of parallel inference sessions.
	Workers int
	// Threads is the number of intra-op threads per session.
	Threads int
	// ChunkTokens is the token budget per window for token classification.
	ChunkTokens int
	// OverlapTokens is the token overlap between windows.
	OverlapTokens int
	// GLiNERThreshold is the decode floor of a GLiNER model. Requests with a
	// lower min_score cannot see spans below it.
	GLiNERThreshold float64
}

// Loaded is an opened model.
type Loaded struct {
	// Detector runs the model.
	Detector Detector
	// ID is "<name>@sha256:<hex>" and is reported in every response.
	ID string
	// SHA256 is the hex digest of the ONNX file (and its external data).
	SHA256 string
	// Labels are the contract labels the model supports.
	Labels labels.Set
}

// backend is what the ONNX Runtime adapter returns.
type backend struct {
	tok    []tokRunner
	gliner []glinerRunner
	// native are the entity tags of a token-classification model.
	native []string
	close  func() error
}

// DefaultParallelism derives the worker and thread counts from the CPU count:
// up to four sessions with about three threads each.
func DefaultParallelism(cpus int) (workers, threads int) {
	workers = min(4, max(1, cpus/3))
	threads = max(1, cpus/workers)
	return workers, threads
}

// ResolveONNX returns the path of the ONNX file inside dir. name may be empty
// when dir (or dir/onnx) holds exactly one .onnx file.
func ResolveONNX(dir, name string) (string, error) {
	if name != "" {
		if !filepath.IsLocal(name) {
			return "", fmt.Errorf("onnx file %q must be a relative path inside the model directory", name)
		}
		for _, p := range []string{filepath.Join(dir, name), filepath.Join(dir, "onnx", name)} {
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				return p, nil
			}
		}
		return "", fmt.Errorf("onnx file %q not found in model directory", name)
	}
	for _, d := range []string{dir, filepath.Join(dir, "onnx")} {
		m, err := filepath.Glob(filepath.Join(d, "*.onnx"))
		if err != nil {
			return "", fmt.Errorf("glob onnx files: %w", err)
		}
		if len(m) == 1 {
			return m[0], nil
		}
		if len(m) > 1 {
			return "", errors.New("several .onnx files found, select one with the onnx option")
		}
	}
	return "", errors.New("no .onnx file found in model directory")
}

// HashONNX returns the hex SHA-256 over the ONNX file and, when present, its
// external weight file (<file>_data or <file>.data).
func HashONNX(path string) (string, error) {
	h := sha256.New()
	for _, p := range []string{path, path + "_data", path + ".data"} {
		f, err := os.Open(p)
		if err != nil {
			if p != path && errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", fmt.Errorf("open model file: %w", err)
		}
		_, err = io.Copy(h, f)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return "", fmt.Errorf("hash model file: %w", err)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ValidateChunking checks the window settings of a token-classification
// model. The overlap must be 0 (no overlap) or at least 2: with an overlap of
// 1 no entity is guaranteed to lie inside a single window.
func ValidateChunking(chunkTokens, overlapTokens int) error {
	if chunkTokens < 8 {
		return errors.New("chunk tokens must be at least 8")
	}
	if overlapTokens == 1 || overlapTokens < 0 || overlapTokens >= chunkTokens {
		return errors.New("overlap tokens must be 0 or at least 2, and smaller than the chunk tokens")
	}
	return nil
}

// Open loads the model and starts its inference sessions.
func Open(ctx context.Context, cfg Config) (*Loaded, error) {
	if cfg.Dir == "" {
		return nil, errors.New("model directory is required")
	}
	if cfg.Kind != KindTokCls && cfg.Kind != KindGLiNER {
		return nil, fmt.Errorf("unknown model kind %q", cfg.Kind)
	}
	if cfg.Workers < 1 || cfg.Threads < 1 {
		return nil, errors.New("workers and threads must be at least 1")
	}
	if cfg.Kind == KindTokCls {
		if err := ValidateChunking(cfg.ChunkTokens, cfg.OverlapTokens); err != nil {
			return nil, err
		}
	}
	onnxPath, err := ResolveONNX(cfg.Dir, cfg.ONNX)
	if err != nil {
		return nil, err
	}
	sum, err := HashONNX(onnxPath)
	if err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(cfg.Dir, onnxPath)
	if err != nil {
		return nil, fmt.Errorf("relative onnx path: %w", err)
	}
	be, err := openBackend(ctx, cfg, rel)
	if err != nil {
		return nil, err
	}
	name := cfg.Name
	if name == "" {
		name = filepath.Base(cfg.Dir)
	}
	l := &Loaded{ID: name + "@sha256:" + sum, SHA256: sum}
	switch cfg.Kind {
	case KindTokCls:
		var supported []string
		for _, tag := range be.native {
			_, n := labels.SplitTag(tag)
			if c, ok := labels.FromNative(n); ok {
				supported = append(supported, c)
			}
		}
		l.Labels = labels.NewSet(supported...)
		l.Detector = newTokCls(be.tok, cfg.ChunkTokens, cfg.OverlapTokens, be.close)
	case KindGLiNER:
		l.Labels = labels.NewSet(labels.PromptLabels()...)
		l.Detector = newGLiNER(be.gliner, be.close)
	}
	return l, nil
}
