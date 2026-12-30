// Package recovery keeps the process running when work that handles outside
// data panics on a goroutine of its own, where no request handler recovers it.
//
// A recovered panic is logged with a fixed message, the place and the stack.
// The panic value is never logged or returned, because it can carry request or
// response content.
package recovery

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
)

// ErrRecovered is the error returned for work that ended in a panic.
var ErrRecovered = errors.New("recovery: task failed")

// Handle recovers a panic and runs cleanup, which releases what the failed work
// left open. It must be deferred directly. The cleanup runs before the failure
// is logged, so that the log cannot keep it from running. A panic in cleanup is
// recovered and logged as well. A nil log means slog.Default.
func Handle(log *slog.Logger, place string, cleanup ...func()) {
	r := recover()
	if r == nil {
		return
	}
	// Taken here, while it still shows where the panic came from.
	stack := debug.Stack()
	for _, f := range cleanup {
		Run(log, place, f)
	}
	report(log, place, stack)
}

// Run calls fn and reports whether it returned without a panic.
func Run(log *slog.Logger, place string, fn func()) (ok bool) {
	defer Handle(log, place)
	fn()
	return true
}

// Value calls fn and returns its results. A panic in fn becomes ErrRecovered.
func Value[T any](log *slog.Logger, place string, fn func() (T, error)) (v T, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero T
			v, err = zero, ErrRecovered
			report(log, place, debug.Stack())
		}
	}()
	return fn()
}

// Wrap returns fn with a panic in it turned into ErrRecovered, for callbacks
// that another package runs on a goroutine of its own.
func Wrap[T any](log *slog.Logger, place string, fn func() (T, error)) func() (T, error) {
	return func() (T, error) { return Value(log, place, fn) }
}

// report logs one recovered panic. The stack holds function names, positions
// and raw argument words, never the content the arguments point to. A log
// handler that panics loses the record and nothing else.
func report(log *slog.Logger, place string, stack []byte) {
	// The value is dropped: there is no log left to report it to.
	defer func() { _ = recover() }()
	if log == nil {
		log = slog.Default()
	}
	log.LogAttrs(context.Background(), slog.LevelError, "background task failed",
		slog.String("place", place),
		slog.String("stack", string(stack)))
}
