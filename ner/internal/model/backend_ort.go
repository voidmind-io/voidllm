//go:build cgo && ORT

package model

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/knights-analytics/hugot"
	"github.com/knights-analytics/hugot/backends"
	"github.com/knights-analytics/hugot/options"
	"github.com/knights-analytics/hugot/pipelines"

	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// openBackend starts one Hugot ONNX Runtime session and cfg.Workers
// independent inference sessions on it. Hugot caches loaded models by
// path and file name, so each worker gets a distinct spelling of the model
// path (trailing separators), which makes it load its own ONNX Runtime
// session with its own intra-op thread pool.
func openBackend(ctx context.Context, cfg Config, onnxRel string) (*backend, error) {
	opts := []options.WithOption{
		options.WithOnnxLibraryPath(cfg.ORTDir),
		options.WithIntraOpNumThreads(cfg.Threads),
		options.WithInterOpNumThreads(1),
	}
	if cfg.ProfilePrefix != "" {
		opts = append(opts, options.WithProfiling(true, cfg.ProfilePrefix))
	}
	sess, err := newSession(ctx, cfg.Device, cfg.GPUID, opts)
	if err != nil {
		return nil, err
	}
	be := &backend{close: sess.Destroy}
	fail := func(err error) (*backend, error) {
		return nil, errors.Join(err, sess.Destroy())
	}
	for i := range cfg.Workers {
		if err := stopped(ctx, cfg); err != nil {
			return fail(err)
		}
		path := cfg.Dir + strings.Repeat("/", i)
		name := fmt.Sprintf("ner-%d", i)
		switch cfg.Kind {
		case KindTokCls:
			p, err := sess.NewPipeline(hugot.TokenClassificationConfig{
				ModelPath: path, OnnxFilename: onnxRel, Name: name,
				Options: []hugot.TokenClassificationOption{pipelines.WithoutAggregation()},
			})
			if err != nil {
				return fail(fmt.Errorf("load token classification model: %w", err))
			}
			be.tok = append(be.tok, &hugotTok{p: p})
			if i == 0 {
				be.native = slices.Collect(maps.Values(p.IDLabelMap))
			}
		case KindGLiNER:
			p, err := sess.NewPipeline(hugot.GLiNERConfig{
				ModelPath: path, OnnxFilename: onnxRel, Name: name,
				Options: []hugot.GLiNEROption{pipelines.WithGLiNERThreshold(float32(cfg.GLiNERThreshold))},
			})
			if err != nil {
				return fail(fmt.Errorf("load gliner model: %w", err))
			}
			be.gliner = append(be.gliner, &hugotGLiNER{p: p})
		default:
			return fail(fmt.Errorf("unknown model kind %q", cfg.Kind))
		}
	}
	var sessions []*backends.Model
	switch cfg.Kind {
	case KindTokCls:
		for _, r := range be.tok {
			sessions = append(sessions, r.(*hugotTok).p.Model)
		}
	case KindGLiNER:
		for _, r := range be.gliner {
			sessions = append(sessions, r.(*hugotGLiNER).p.Model)
		}
	}
	if err := distinct(sessions); err != nil {
		return fail(err)
	}
	return be, nil
}

// newSession starts the ONNX Runtime session, with the CUDA provider on a GPU.
// A CUDA provider that cannot be added, because the runtime is built without
// it, a library is missing or no card is visible, is an error. It is the only
// place that loads the library, and it does so with its telemetry disabled.
func newSession(ctx context.Context, device Device, gpuID int, opts []options.WithOption) (*hugot.Session, error) {
	if err := DisableRuntimeTelemetry(); err != nil {
		return nil, err
	}
	what := "start onnx runtime"
	if device == DeviceCUDA {
		// hugot ignores a nil map, so the map always names the card.
		opts = append(opts, options.WithCuda(map[string]string{"device_id": strconv.Itoa(gpuID), "use_tf32": "0"}))
		what = "start onnx runtime with cuda"
	}
	sess, err := hugot.NewORTSession(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return sess, nil
}

// CheckRuntime loads the ONNX Runtime shared library from ortDir and starts
// and closes a session without any model. It proves the library and its
// dependencies resolve in this environment, and on DeviceCUDA that the CUDA
// provider can be added for the card and cuDNN can be loaded.
func CheckRuntime(ctx context.Context, ortDir string, device Device, gpuID int) error {
	sess, err := newSession(ctx, device, gpuID, []options.WithOption{options.WithOnnxLibraryPath(ortDir)})
	if err != nil {
		return err
	}
	var libErr error
	if device == DeviceCUDA {
		if err := checkCuDNN(); err != nil {
			libErr = fmt.Errorf("start onnx runtime with cuda: %w", err)
		}
	}
	if err := sess.Destroy(); err != nil {
		return errors.Join(libErr, fmt.Errorf("close onnx runtime: %w", err))
	}
	return libErr
}

type hugotTok struct {
	p *pipelines.TokenClassificationPipeline
}

func (h *hugotTok) Cost(word string) int { return len(h.p.Model.Tokenizer.EncodeWord(word)) }

func (h *hugotTok) Classify(ctx context.Context, windows []string) ([][]spans.Token, error) {
	res, err := h.p.RunPipeline(ctx, windows)
	if err != nil {
		return nil, err
	}
	out := make([][]spans.Token, len(res.Entities))
	for i, ents := range res.Entities {
		for _, e := range ents {
			out[i] = append(out[i], spans.Token{Tag: e.Entity, Start: int(e.Start), End: int(e.End), Score: float64(e.Score)})
		}
	}
	return out, nil
}

var _ batchCounter = (*hugotGLiNER)(nil)

type hugotGLiNER struct {
	p *pipelines.GLiNERPipeline
}

// batches implements batchCounter: one call runs the model once per batch of
// windows of all its texts, and the pipeline counts the finished runs.
func (h *hugotGLiNER) batches() uint64 { return atomic.LoadUint64(&h.p.ONNXTimings.NumCalls) }

func (h *hugotGLiNER) Extract(ctx context.Context, texts, prompts []string) ([][]glinerEntity, error) {
	res, err := h.p.RunWithLabels(ctx, texts, prompts)
	if err != nil {
		return nil, err
	}
	out := make([][]glinerEntity, len(res.Entities))
	for i, ents := range res.Entities {
		for _, e := range ents {
			out[i] = append(out[i], glinerEntity{Prompt: e.Label, Start: e.Start, End: e.End, Score: float64(e.Score)})
		}
	}
	return out, nil
}
