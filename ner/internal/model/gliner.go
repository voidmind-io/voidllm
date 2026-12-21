package model

import (
	"context"
	"fmt"
	"strings"

	"github.com/voidmind-io/voidllm/ner/internal/labels"
	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// glinerEntity is one entity returned by a GLiNER runner.
type glinerEntity struct {
	Prompt     string
	Start, End int
	Score      float64
}

// glinerRunner runs a GLiNER model. A runner is used by one goroutine at a
// time.
type glinerRunner interface {
	// Extract returns, for each text, the entities found for the given label
	// prompts. GLiNER chunks long texts internally.
	Extract(ctx context.Context, texts []string, prompts []string) ([][]glinerEntity, error)
}

// GLiNER is a Detector for zero-shot GLiNER models.
type GLiNER struct {
	workers *pool[glinerRunner]
	closeFn func() error
}

// newGLiNER builds a GLiNER over the given runners. Every runner is one
// worker. closeFn releases the inference runtime.
func newGLiNER(runners []glinerRunner, closeFn func() error) *GLiNER {
	return &GLiNER{workers: newPool(runners), closeFn: closeFn}
}

// Detect implements Detector.
func (d *GLiNER) Detect(ctx context.Context, texts []string, want []string, minScore float64) ([]spans.Span, error) {
	allow := labels.NewSet(want...)
	prompts := make([]string, 0, len(want))
	for _, l := range want {
		p, ok := labels.Prompt(l)
		if !ok {
			return nil, fmt.Errorf("label %q has no prompt", l)
		}
		prompts = append(prompts, p)
	}
	var nonEmpty []string
	var idx []int
	for i, t := range texts {
		if strings.TrimSpace(t) != "" {
			nonEmpty = append(nonEmpty, t)
			idx = append(idx, i)
		}
	}
	if len(nonEmpty) == 0 || len(prompts) == 0 {
		return []spans.Span{}, nil
	}
	r, err := d.workers.acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire worker: %w", err)
	}
	defer d.workers.release(r)
	res, err := r.Extract(ctx, nonEmpty, prompts)
	if err != nil {
		return nil, fmt.Errorf("extract: %w", err)
	}
	if len(res) != len(nonEmpty) {
		return nil, fmt.Errorf("extract returned %d results for %d texts", len(res), len(nonEmpty))
	}
	out := []spans.Span{}
	for j, ents := range res {
		text := texts[idx[j]]
		for _, e := range ents {
			contract, ok := labels.FromPrompt(e.Prompt)
			score := spans.Round3(e.Score)
			if !ok || !allow.Has(contract) || score < minScore {
				continue
			}
			start, end := spans.Expand(text, e.Start, e.End)
			if start >= end {
				continue
			}
			out = append(out, spans.Span{Index: idx[j], Start: start, End: end, Type: contract, Score: score})
		}
	}
	return spans.Merge(out), nil
}

// Close implements Detector.
func (d *GLiNER) Close() error { return d.closeFn() }
