package ner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

// waitFor polls cond until it holds or a deadline passes.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDeferredServiceStartsHelperAfterResolve(t *testing.T) {
	m := nertest.NewModel(t)
	m.SetNames(t, "PERSON\tAnna\t0.9")
	sup, _ := newSupervisor(t, m, nil)
	sup.opts.ModelDir, sup.opts.ModelFile = "", ""

	release := make(chan struct{})
	resolve := func(context.Context) (modelstore.ResolvedModel, error) {
		<-release
		return modelstore.ResolvedModel{ID: "m", Dir: m.Dir, ONNXFile: "model.onnx", Kind: "tokcls"}, nil
	}
	svc := NewDeferredService(sup, resolve, ServiceOptions{}, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { _ = svc.Close(context.Background()) })

	if svc.Ready(context.Background()) {
		t.Fatal("service is ready before the model is resolved")
	}
	if _, err := svc.Detect(context.Background(), "org", []string{"Hello Anna"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Detect before the model is resolved = %v, want ErrUnavailable (fail closed)", err)
	}
	close(release)
	waitFor(t, "helper ready", func() bool { return svc.Ready(context.Background()) })
	spans, err := svc.Detect(context.Background(), "org", []string{"Hello Anna"})
	if err != nil || len(spans) != 1 || len(spans[0]) != 1 {
		t.Fatalf("Detect after resolve = %v, %v", spans, err)
	}
}

func TestDeferredServiceStaysDownOnIntegrityError(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	var calls atomic.Int64
	resolve := func(context.Context) (modelstore.ResolvedModel, error) {
		calls.Add(1)
		return modelstore.ResolvedModel{}, fmt.Errorf("%w: bad", modelstore.ErrIntegrity)
	}
	svc := NewDeferredService(sup, resolve, ServiceOptions{}, slog.New(slog.DiscardHandler))
	waitFor(t, "resolve call", func() bool { return calls.Load() == 1 })
	if err := svc.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if svc.Ready(context.Background()) || calls.Load() != 1 {
		t.Errorf("ready=%v calls=%d, want a down service that resolved once", svc.Ready(context.Background()), calls.Load())
	}
}

func TestDeferredLoaderRetriesRegistryErrors(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	var calls atomic.Int64
	resolve := func(context.Context) (modelstore.ResolvedModel, error) {
		if calls.Add(1) < 3 {
			return modelstore.ResolvedModel{}, fmt.Errorf("%w: down", modelstore.ErrRegistry)
		}
		return modelstore.ResolvedModel{ID: "m", Dir: m.Dir, ONNXFile: "model.onnx", Kind: "tokcls"}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &deferredLoader{cancel: cancel, done: make(chan struct{})}
	go l.run(ctx, sup, resolve, slog.New(slog.DiscardHandler), 5*time.Millisecond)
	waitFor(t, "helper ready", func() bool { return sup.Ready(context.Background()) })
	if calls.Load() != 3 {
		t.Errorf("resolve calls = %d, want 3", calls.Load())
	}
	if err := l.stop(context.Background()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := sup.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}

func TestDeferredServiceCloseStopsPendingResolve(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	resolve := func(ctx context.Context) (modelstore.ResolvedModel, error) {
		<-ctx.Done()
		return modelstore.ResolvedModel{}, ctx.Err()
	}
	svc := NewDeferredService(sup, resolve, ServiceOptions{}, slog.New(slog.DiscardHandler))
	if err := svc.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestCloseStopsSupervisorWhenResolveIgnoresCancel(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	release := make(chan struct{})
	resolve := func(context.Context) (modelstore.ResolvedModel, error) {
		<-release
		return modelstore.ResolvedModel{ID: "m", Dir: m.Dir, ONNXFile: "model.onnx", Kind: "tokcls"}, nil
	}
	svc := NewDeferredService(sup, resolve, ServiceOptions{}, slog.New(slog.DiscardHandler))

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := svc.Close(ctx); err == nil {
		t.Fatal("Close succeeded although the resolution did not end")
	}
	// The resolution now finishes and tries to start the helper: the stopped
	// supervisor must refuse it, so no process is left behind.
	close(release)
	<-svc.loader.done
	if svc.Ready(context.Background()) {
		t.Error("a helper is running after Close")
	}
	if n := m.Starts(t); n != 0 {
		t.Errorf("helper was started %d times after Close", n)
	}
}

func TestCloseStopsRunningHelperWithExpiredContext(t *testing.T) {
	m := nertest.NewModel(t)
	sup, _ := newSupervisor(t, m, nil)
	resolve := func(context.Context) (modelstore.ResolvedModel, error) {
		return modelstore.ResolvedModel{ID: "m", Dir: m.Dir, ONNXFile: "model.onnx", Kind: "tokcls"}, nil
	}
	svc := NewDeferredService(sup, resolve, ServiceOptions{}, slog.New(slog.DiscardHandler))
	waitFor(t, "helper ready", func() bool { return svc.Ready(context.Background()) })
	expired, cancel := context.WithCancel(context.Background())
	cancel()
	_ = svc.Close(expired)
	if svc.Ready(context.Background()) {
		t.Error("helper still ready after Close with an expired context")
	}
}

func TestSupervisorPassesExpectedModelHash(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{ModelDir: "/m", ModelKind: "tokcls", ExpectModelSHA: strings.Repeat("a", 64)}, slog.New(slog.DiscardHandler))
	args := strings.Join(s.helperArgs("/s", "/t"), " ")
	if !strings.Contains(args, "-expect-model-sha "+strings.Repeat("a", 64)) {
		t.Errorf("helper args %q lack the expected model hash", args)
	}
	s = NewSupervisor(SupervisorOptions{ModelDir: "/m", ModelKind: "tokcls"}, slog.New(slog.DiscardHandler))
	if strings.Contains(strings.Join(s.helperArgs("/s", "/t"), " "), "expect-model-sha") {
		t.Error("custom model got an expected hash")
	}
}
