package recovery

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
)

// marker stands for content: it must never reach a log.
const marker = "marker-7f3a9c"

func TestRecovery(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))

	cleaned := 0
	func() {
		defer Handle(log, "handle", func() { panic(marker) }, func() { cleaned++ })
		panic(marker)
	}()
	if cleaned != 1 {
		t.Errorf("cleanups run = %d, want 1", cleaned)
	}
	func() {
		defer Handle(log, "quiet", func() { t.Error("cleanup ran without a panic") })
	}()

	if Run(log, "run", func() { panic(marker) }) || !Run(log, "run", func() {}) {
		t.Error("Run must report whether the function returned")
	}
	v, err := Value(log, "value", func() (int, error) { panic(marker) })
	if v != 0 || !errors.Is(err, ErrRecovered) {
		t.Errorf("Value = %d, %v", v, err)
	}
	v, err = Wrap(log, "wrap", func() (int, error) { return 3, nil })()
	if v != 3 || err != nil {
		t.Errorf("Wrap = %d, %v", v, err)
	}

	got := logs.String()
	for _, place := range []string{"handle", "run", "value"} {
		if !strings.Contains(got, `"place":"`+place+`"`) {
			t.Errorf("no entry for %s: %s", place, got)
		}
	}
	if strings.Contains(got, marker) || strings.Contains(got, `"quiet"`) || !strings.Contains(got, `"stack":`) {
		t.Errorf("unexpected log content: %s", got)
	}
}

// failingHandler panics on every record.
type failingHandler struct{ slog.Handler }

func (failingHandler) Handle(context.Context, slog.Record) error { panic(marker) }

func TestRecoveryWithFailingLogger(t *testing.T) {
	log := slog.New(failingHandler{slog.NewJSONHandler(io.Discard, nil)})

	cleaned := 0
	func() {
		defer Handle(log, "handle", func() { cleaned++ }, func() { panic(marker) }, func() { cleaned++ })
		panic(marker)
	}()
	if cleaned != 2 {
		t.Errorf("cleanups run = %d, want 2", cleaned)
	}
	if Run(log, "run", func() { panic(marker) }) {
		t.Error("Run reported success")
	}
	if _, err := Value(log, "value", func() (int, error) { panic(marker) }); !errors.Is(err, ErrRecovered) {
		t.Errorf("Value error = %v, want ErrRecovered", err)
	}
}
