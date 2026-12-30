package ner

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/pii/ner/modelstore"
	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestDetectBatchesRecover(t *testing.T) {
	logs := recoverytest.CaptureDefault(t)
	backend := startStub(t, &helperStub{})
	backend.client.http.Transport = recoverytest.Transport{}
	texts := make([]string, 3*maxTextsPerCall)
	for i := range texts {
		texts[i] = fmt.Sprintf("text %d", i)
	}

	spans, err := newTestService(backend, nil).Detect(context.Background(), "org", texts)

	// Unchecked texts never count as free of findings.
	if err == nil || spans != nil {
		t.Fatalf("Detect = %v, %v, want an error", spans, err)
	}
	logs.Wait(t, "pii.ner_detect", 1)
}

func TestModelResolveRecovers(t *testing.T) {
	logs := &recoverytest.Logs{}
	calls := 0
	l := &deferredLoader{done: make(chan struct{})}

	l.run(context.Background(), &Supervisor{}, func(context.Context) (modelstore.ResolvedModel, error) {
		if calls++; calls == 1 {
			panic(recoverytest.Marker)
		}
		return modelstore.ResolvedModel{}, modelstore.ErrNotPublished
	}, logs.Logger(), time.Millisecond)

	if calls != 2 {
		t.Errorf("resolve calls = %d, want 2", calls)
	}
	logs.Wait(t, "pii.ner_model_resolve", 1)
}

func TestHelperOutputRecovers(t *testing.T) {
	logs := recoverytest.CaptureDefault(t)
	var seen []string
	eachLine(strings.NewReader("first\nsecond\n"), func(line string) {
		if line == "first" {
			panic(recoverytest.Marker)
		}
		seen = append(seen, line)
	})
	if len(seen) != 1 || seen[0] != "second" {
		t.Errorf("lines read after the failure = %q", seen)
	}
	logs.Wait(t, "pii.ner_helper_output", 1)
}

// readyFailure panics when the supervisor reports a ready helper.
type readyFailure struct{ slog.Handler }

func (h readyFailure) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "ner helper ready" {
		panic(recoverytest.Marker)
	}
	return h.Handler.Handle(ctx, r)
}

func TestSupervisorRecovers(t *testing.T) {
	logs := &recoverytest.Logs{}
	sup, _ := newSupervisor(t, nertest.NewModel(t), slog.New(readyFailure{logs.Logger().Handler()}))

	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Each failed supervision ends its helper, so the next one can start.
	logs.Wait(t, "pii.ner_supervisor", 2)
	stopSupervisor(t, sup)
	if _, _, ok := sup.current(); ok {
		t.Error("a helper is still marked ready")
	}
}

// failingOnce panics the first time a message is logged.
type failingOnce struct {
	slog.Handler
	message string
	done    *atomic.Bool
}

func (h failingOnce) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.message && h.done.CompareAndSwap(false, true) {
		panic(recoverytest.Marker)
	}
	return h.Handler.Handle(ctx, r)
}

func TestSupervisorRecoversBeforeFirstStart(t *testing.T) {
	logs := &recoverytest.Logs{}
	// Logged before the helper counts as ready, for a label the model lacks.
	handler := failingOnce{logs.Logger().Handler(), "ner model does not support some configured labels", &atomic.Bool{}}
	sup, _ := newSupervisor(t, nertest.NewModel(t), slog.New(handler))
	sup.opts.Labels = append(sup.opts.Labels, "NOT_IN_MODEL")

	// The failure says nothing about the configuration: Start succeeds.
	if err := sup.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer stopSupervisor(t, sup)

	logs.Wait(t, "pii.ner_supervisor", 1)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, ok := sup.current(); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the helper was not started again")
		}
		time.Sleep(time.Millisecond)
	}
}
