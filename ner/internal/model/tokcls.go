package model

import (
	"context"
	"fmt"
	"strings"

	"github.com/voidmind-io/voidllm/ner/internal/labels"
	"github.com/voidmind-io/voidllm/ner/internal/spans"
)

// tokBatch is the number of windows classified per inference call.
const tokBatch = 8

// tokRunner runs a token-classification model. A runner is used by one
// goroutine at a time.
type tokRunner interface {
	// Cost returns the token count of one word.
	Cost(word string) int
	// Classify returns, for each window text, the tagged tokens with offsets
	// relative to that window. Tokens tagged as outside are omitted.
	Classify(ctx context.Context, windows []string) ([][]spans.Token, error)
}

// TokCls is a Detector for token-classification models such as DistilBERT NER.
type TokCls struct {
	workers   *pool[tokRunner]
	closeFn   func() error
	maxTokens int
	overlap   int
}

// newTokCls builds a TokCls over the given runners. Every runner is one
// worker. closeFn releases the inference runtime.
func newTokCls(runners []tokRunner, maxTokens, overlap int, closeFn func() error) *TokCls {
	return &TokCls{workers: newPool(runners), closeFn: closeFn, maxTokens: maxTokens, overlap: overlap}
}

// Detect implements Detector.
func (d *TokCls) Detect(ctx context.Context, texts []string, want []string, minScore float64) ([]spans.Span, error) {
	allow := labels.NewSet(want...)
	r, err := d.workers.acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire worker: %w", err)
	}
	defer d.workers.release(r)
	out := []spans.Span{}
	for i, text := range texts {
		found, err := d.detectText(ctx, r, text, allow, minScore)
		if err != nil {
			return nil, err
		}
		for _, sp := range found {
			sp.Index = i
			out = append(out, sp)
		}
	}
	return spans.Merge(out), nil
}

func (d *TokCls) detectText(ctx context.Context, r tokRunner, text string, allow labels.Set, minScore float64) ([]spans.Span, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	wins := spans.Plan(text, r.Cost, d.maxTokens, d.overlap)
	var found []spans.Span
	for b := 0; b < len(wins); b += tokBatch {
		batch := wins[b:min(b+tokBatch, len(wins))]
		inputs := make([]string, len(batch))
		for i, w := range batch {
			inputs[i] = text[w.Start:w.End]
		}
		toks, err := r.Classify(ctx, inputs)
		if err != nil {
			return nil, fmt.Errorf("classify: %w", err)
		}
		if len(toks) != len(batch) {
			return nil, fmt.Errorf("classify returned %d results for %d windows", len(toks), len(batch))
		}
		for i, w := range batch {
			found = append(found, spans.Group(inputs[i], toks[i], w.Start)...)
		}
	}
	var out []spans.Span
	for _, sp := range found {
		contract, ok := labels.FromNative(sp.Type)
		if !ok || !allow.Has(contract) || sp.Score < minScore {
			continue
		}
		sp.Type = contract
		sp.Start, sp.End = spans.Expand(text, sp.Start, sp.End)
		if sp.Start < sp.End {
			out = append(out, sp)
		}
	}
	return out, nil
}

// Close implements Detector.
func (d *TokCls) Close() error { return d.closeFn() }
