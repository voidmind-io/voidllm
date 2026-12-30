package ner

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/internal/recovery"
)

// Backoff of the background model resolution after a registry error.
const (
	loaderBackoffMin = 30 * time.Second
	loaderBackoffMax = 10 * time.Minute
)

// ModelResolver makes a model directory available, downloading it if needed.
type ModelResolver func(ctx context.Context) (modelstore.ResolvedModel, error)

// deferredLoader resolves the model in the background and starts the helper
// once the model is verified. Until then the service is not ready, so
// requests that need detection fail closed.
type deferredLoader struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// NewDeferredService returns a Service whose helper starts after resolve has
// produced a verified model. The resolution runs in the background and
// retries registry errors with backoff; an integrity or storage error ends it
// and leaves the service not ready, because retrying cannot fix it. Close
// stops the resolution before it stops the helper.
func NewDeferredService(sup *Supervisor, resolve ModelResolver, opts ServiceOptions, log *slog.Logger) *Service {
	svc := newService(sup, opts)
	ctx, cancel := context.WithCancel(context.Background())
	l := &deferredLoader{cancel: cancel, done: make(chan struct{})}
	svc.loader = l
	go l.run(ctx, sup, resolve, log, loaderBackoffMin)
	return svc
}

// run resolves the model and starts the helper.
func (l *deferredLoader) run(ctx context.Context, sup *Supervisor, resolve ModelResolver, log *slog.Logger, backoff time.Duration) {
	defer close(l.done)
	// A GPU that cannot be used is found once, before the first download. Not
	// inside the retry loop: a GPU that fails for a moment during a later
	// attempt would end the start for good.
	if err := sup.CheckDevice(ctx); err != nil {
		if ctx.Err() == nil {
			log.LogAttrs(ctx, slog.LevelError, "ner model unavailable; pii detection stays unavailable",
				slog.String("reason", resolveReason(err)))
		}
		return
	}
	delay := backoff
	for {
		m, err := recovery.Value(log, "pii.ner_model_resolve", func() (modelstore.ResolvedModel, error) { return resolve(ctx) })
		if err == nil {
			sup.opts.ModelDir = m.Dir
			sup.opts.ModelFile = m.ONNXFile
			sup.opts.ModelKind = m.Kind
			sup.opts.ExpectModelSHA = m.ModelSHA256
			if err := sup.Start(ctx); err != nil {
				if ctx.Err() == nil {
					log.LogAttrs(ctx, slog.LevelError, "ner helper did not start; pii detection stays unavailable",
						slog.String("model", m.ID), slog.String("reason", resolveReason(err)))
				}
				return
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		reason := resolveReason(err)
		if !errors.Is(err, modelstore.ErrRegistry) && !errors.Is(err, recovery.ErrRecovered) {
			log.LogAttrs(ctx, slog.LevelError, "ner model unavailable; pii detection stays unavailable",
				slog.String("reason", reason))
			return
		}
		log.LogAttrs(ctx, slog.LevelWarn, "ner model download failed; pii detection is unavailable until it succeeds",
			slog.String("reason", reason), slog.Duration("retry_in", delay))
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, loaderBackoffMax)
	}
}

// stop cancels the resolution and waits for it to end.
func (l *deferredLoader) stop(ctx context.Context) error {
	l.cancel()
	select {
	case <-l.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// resolveReason maps an error to a fixed category for logs. The error text is
// not logged: it can carry host names and paths.
func resolveReason(err error) string {
	switch {
	case errors.Is(err, ErrDeviceUnavailable):
		return "gpu_unavailable"
	case errors.Is(err, modelstore.ErrNotPublished):
		return "not_published"
	case errors.Is(err, modelstore.ErrIntegrity):
		return "integrity"
	case errors.Is(err, modelstore.ErrStorage):
		return "storage"
	case errors.Is(err, modelstore.ErrRegistry):
		return "registry"
	}
	return "helper_start"
}
