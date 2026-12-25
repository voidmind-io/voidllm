package model

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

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
	// Device is where the model runs; empty means DeviceCPU.
	Device Device
	// GPUID is the number of the GPU of DeviceCUDA.
	GPUID int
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
	// ExpectSHA256 is the model hash (see HashModel) the loaded files must
	// have. When set, Open refuses a model that hashes differently, both
	// before and after the inference sessions are created, so files swapped
	// after the caller checked them are not loaded. Empty disables the check.
	ExpectSHA256 string
	// ProfilePrefix, when set, makes ONNX Runtime write a profile of every run
	// to files starting with it, when the model is closed. It names the
	// processor of every operator and holds no texts. The GPU test sets it;
	// the helper has no flag for it.
	ProfilePrefix string
	// StopWhenCanceled makes Open give up, between the steps it can, once its
	// context ends. Creating one inference session cannot be interrupted.
	StopWhenCanceled bool
	// StuckTimeout is the longest one run of the model, one batch, may take.
	// A longer one is reported to OnStuck. Waiting for a free worker and
	// loading the model, with the first run on a GPU, do not count. Zero, or
	// no OnStuck, times nothing.
	StuckTimeout time.Duration
	// OnStuck is called once, from its own goroutine, with the time the run
	// has taken so far and the limit. The run cannot be interrupted.
	OnStuck func(run, limit time.Duration)
}

// Loaded is an opened model.
type Loaded struct {
	// Detector runs the model.
	Detector Detector
	// ID is "<name>@sha256:<hex>" and is reported in every response.
	ID string
	// SHA256 is the hex digest of every inference asset, see HashModel.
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

// assetFiles are the files next to the ONNX file that the loaders read. A
// change in any of them changes what the model returns.
var assetFiles = []string{
	"config.json", "gliner_config.json", "special_tokens_map.json",
	"tokenizer.json", "tokenizer_config.json",
}

// HashModel returns the hex SHA-256 that identifies everything that decides
// what the model returns: the ONNX file and its external weights, the
// tokenizer and config files that exist in the model directory (sorted by
// name), and the decoding settings (kind, window and overlap, GLiNER floor).
// Every part is length prefixed, so bytes cannot move between parts without
// changing the hash. A cache keyed by this value never serves a result of
// another tokenizer, label map or window setting.
func HashModel(cfg Config, onnxPath string) (string, error) {
	h := sha256.New()
	part := func(name string, data []byte) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(name)))
		h.Write(n[:])
		h.Write([]byte(name))
		binary.BigEndian.PutUint64(n[:], uint64(len(data)))
		h.Write(n[:])
		h.Write(data)
	}
	weights, err := HashONNX(onnxPath)
	if err != nil {
		return "", err
	}
	part("onnx", []byte(weights))
	files := append([]string(nil), assetFiles...)
	sort.Strings(files)
	for _, name := range files {
		data, err := os.ReadFile(filepath.Join(cfg.Dir, name))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", fmt.Errorf("read %s: %w", name, err)
		}
		part(name, data)
	}
	part("settings", []byte(fmt.Sprintf("%s|%d|%d|%g", cfg.Kind, cfg.ChunkTokens, cfg.OverlapTokens, cfg.GLiNERThreshold)))
	return hex.EncodeToString(h.Sum(nil)), nil
}

// checkExpected compares the hash of the model files with the expected one in
// constant time. An empty expectation accepts every model.
func checkExpected(expect, got string) error {
	if expect == "" {
		return nil
	}
	if len(expect) != 64 {
		return errors.New("expected model hash must be 64 hex characters")
	}
	if subtle.ConstantTimeCompare([]byte(expect), []byte(got)) != 1 {
		return errors.New("model hash does not match the expected hash")
	}
	return nil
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

// Open loads the model and starts its inference sessions. With DeviceCUDA it
// refuses a quantized model and runs a first inference on the GPU before it
// returns; it never falls back to the CPU.
func Open(ctx context.Context, cfg Config) (*Loaded, error) {
	return openWith(ctx, cfg, openBackend)
}

// openWith is Open with the given adapter to the inference runtime.
func openWith(ctx context.Context, cfg Config, start func(context.Context, Config, string) (*backend, error)) (*Loaded, error) {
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
	if err := ValidateDevice(cfg.Device, cfg.GPUID, cfg.GPUID != 0); err != nil {
		return nil, err
	}
	if cfg.Device == DeviceCUDA {
		if err := checkGPUModel(onnxPath); err != nil {
			return nil, err
		}
	}
	sum, err := HashModel(cfg, onnxPath)
	if err != nil {
		return nil, err
	}
	if err := checkExpected(cfg.ExpectSHA256, sum); err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(cfg.Dir, onnxPath)
	if err != nil {
		return nil, fmt.Errorf("relative onnx path: %w", err)
	}
	// Hashing a large model takes a while: look again before the runtime
	// starts.
	if err := stopped(ctx, cfg); err != nil {
		return nil, err
	}
	be, err := start(ctx, cfg, rel)
	if err != nil {
		return nil, err
	}
	if cfg.ExpectSHA256 != "" {
		// The files were read again by the runtime: hash what is on disk now.
		again, err := HashModel(cfg, onnxPath)
		if err == nil {
			err = checkExpected(cfg.ExpectSHA256, again)
		}
		if err != nil {
			return nil, errors.Join(err, be.close())
		}
	}
	if cfg.Device == DeviceCUDA {
		// No ready model before a real inference has run on the GPU, and no
		// second attempt on the CPU.
		if err := warmUp(ctx, be, cfg); err != nil {
			return nil, errors.Join(err, be.close())
		}
	}
	closeFn := be.close
	// Watched only from here on: what ran so far was part of loading.
	if cfg.StuckTimeout > 0 && cfg.OnStuck != nil {
		stop := sync.OnceFunc(watch(be, cfg.StuckTimeout, cfg.OnStuck))
		// The watching ends after the model is closed, so that a close that
		// waits for a hanging run does not end it.
		closeFn = func() error {
			err := be.close()
			stop()
			return err
		}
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
		l.Detector = newTokCls(be.tok, cfg.ChunkTokens, cfg.OverlapTokens, closeFn)
	case KindGLiNER:
		l.Labels = labels.NewSet(labels.PromptLabels()...)
		l.Detector = newGLiNER(be.gliner, closeFn)
	}
	return l, nil
}
