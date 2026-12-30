package proxy

import (
	"bufio"
	"log/slog"

	"github.com/voidmind-io/voidllm/internal/circuitbreaker"
	"github.com/voidmind-io/voidllm/internal/recovery"
)

// streamEnd is what is left to do for a stream whose handling panicked before
// its usage was logged.
type streamEnd struct {
	format apiFormat
	// complete is true when the whole answer is with the client.
	complete           bool
	terminalSeen       bool
	abortSent          bool
	clientDisconnected bool
	// rawEventOpen and rawEventData describe the event that was being
	// forwarded as it came.
	rawEventOpen bool
	rawEventData bool
	nativeKind   nativeTerminal
	// breaker is nil once an outcome has been recorded.
	breaker *circuitbreaker.Breaker
	// logUsage is nil without a usage logger.
	logUsage func()
}

// finish ends the answer, records the breaker outcome and logs the usage. Each
// step recovers on its own, so that one that fails does not skip the others.
func (e streamEnd) finish(log *slog.Logger, w *bufio.Writer) {
	recovery.Run(log, "proxy.stream_write", func() { e.write(w) })
	recovery.Run(log, "proxy.stream_breaker", e.record)
	if e.logUsage != nil {
		recovery.Run(log, "proxy.stream_log", e.logUsage)
	}
}

// write ends what the client receives.
func (e streamEnd) write(w *bufio.Writer) {
	switch {
	case e.complete:
		// The blank line ends the terminal event if it is still open.
		if !e.terminalSeen && e.rawEventOpen && !e.clientDisconnected {
			if err := w.WriteByte('\n'); err == nil {
				_ = w.Flush() // nothing follows that a failure could affect
			}
		}
	case !e.abortSent && !e.clientDisconnected:
		// The blank line closes an event that may still be open. A native
		// event without data is left open: the error event names itself and
		// takes its place, where a blank line could end it as a terminal one.
		var err error
		if !e.format.native() || !e.rawEventOpen || e.rawEventData {
			_, err = w.WriteString("\n\n")
		}
		if err == nil {
			writeFormatAbortEvent(w, e.format, "stream_incomplete")
		}
	}
}

// record reports the outcome to the breaker.
func (e streamEnd) record() {
	if e.breaker == nil {
		return
	}
	if e.nativeKind == termFailed || (!e.complete && !e.clientDisconnected) {
		e.breaker.RecordFailure()
		return
	}
	// Only release a probe slot that may still be held.
	e.breaker.RecordNeutral()
}
