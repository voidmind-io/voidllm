// Package model loads an ONNX NER model and exposes it as a Detector. The
// token-classification and GLiNER pipelines are implemented here on top of a
// small runner interface; only the adapter to the inference backend needs the
// ONNX Runtime build tag.
package model

import (
	"context"
	"errors"

	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// Detector finds entities in a batch of texts.
type Detector interface {
	// Detect returns the entities found in texts, restricted to the contract
	// labels given and to spans scoring at least minScore. Offsets are UTF-8
	// byte offsets into the respective text. The caller validates labels
	// against the supported set first. A canceled ctx aborts the work.
	Detect(ctx context.Context, texts []string, labels []string, minScore float64) ([]spans.Span, error)
	// Close releases the model and the inference runtime.
	Close() error
}

// stopped returns the error of ctx when cfg asks Open to stop once ctx ends.
func stopped(ctx context.Context, cfg Config) error {
	if cfg.StopWhenCanceled {
		return ctx.Err()
	}
	return nil
}

// ErrNoBackend is returned by Open when the binary was built without the
// ONNX Runtime backend (build tag ORT with cgo).
var ErrNoBackend = errors.New("built without the ONNX Runtime backend")

// pool hands out exclusive access to one of n workers.
type pool[T any] struct {
	free chan T
}

func newPool[T any](items []T) *pool[T] {
	p := &pool[T]{free: make(chan T, len(items))}
	for _, it := range items {
		p.free <- it
	}
	return p
}

// acquire waits for a free worker or for ctx to end.
func (p *pool[T]) acquire(ctx context.Context) (T, error) {
	select {
	case it := <-p.free:
		return it, nil
	case <-ctx.Done():
		var zero T
		return zero, context.Cause(ctx)
	}
}

func (p *pool[T]) release(it T) { p.free <- it }

// distinct reports an error when two workers share the same session handle.
// Workers must not share a session: they would then share one intra-op thread
// pool and the configured workers x threads layout would not exist.
func distinct[T comparable](sessions []T) error {
	seen := make(map[T]struct{}, len(sessions))
	for _, s := range sessions {
		if _, dup := seen[s]; dup {
			return errors.New("inference workers share one session")
		}
		seen[s] = struct{}{}
	}
	return nil
}
