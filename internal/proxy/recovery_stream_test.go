package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gofiber/fiber/v3"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/voidmind-io/voidllm/internal/circuitbreaker"
	"github.com/voidmind-io/voidllm/internal/config"
	"github.com/voidmind-io/voidllm/internal/pii"
	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
	"github.com/voidmind-io/voidllm/internal/usage"
)

// failingAdapter panics with recoverytest.Marker while it handles a stream.
type failingAdapter struct {
	Adapter
	line, usage, wrap, abort bool
}

func (a *failingAdapter) TransformStreamLine(line []byte) ([][]byte, error) {
	if strings.Contains(string(line), "second") {
		if a.abort {
			return nil, errStreamTransformAborted
		}
		if a.line {
			panic(recoverytest.Marker)
		}
	}
	return [][]byte{line}, nil
}

func (a *failingAdapter) StreamUsage() UsageInfo {
	if a.usage {
		panic(recoverytest.Marker)
	}
	return UsageInfo{}
}

// StreamContentType makes failingAdapter wrap the stream body.
func (a *failingAdapter) StreamContentType() string { return "text/event-stream" }

func (a *failingAdapter) WrapStreamBody(body io.ReadCloser) io.ReadCloser {
	if a.wrap {
		panic(recoverytest.Marker)
	}
	return body
}

// failingBody returns text and then panics with recoverytest.Marker.
type failingBody struct{ text io.Reader }

func (b failingBody) Read(p []byte) (int, error) {
	n, err := b.text.Read(p)
	if err == io.EOF {
		panic(recoverytest.Marker)
	}
	return n, err
}

func (failingBody) Close() error { return nil }

// failingClose panics with recoverytest.Marker when it is closed.
type failingClose struct{ io.Reader }

func (failingClose) Close() error { panic(recoverytest.Marker) }

// failingMessage panics with recoverytest.Marker on log messages that contain
// text.
type failingMessage struct {
	slog.Handler
	text string
}

func (h failingMessage) Handle(ctx context.Context, r slog.Record) error {
	if strings.Contains(r.Message, h.text) {
		panic(recoverytest.Marker)
	}
	return h.Handler.Handle(ctx, r)
}

// completes reports whether an SSE client takes stream for a finished answer.
// What follows the last blank line is never dispatched.
func completes(stream string) bool {
	events := strings.Split(stream, "\n\n")
	for _, event := range events[:len(events)-1] {
		var name, data string
		for _, line := range strings.Split(event, "\n") {
			if v, ok := strings.CutPrefix(line, "event:"); ok {
				name = strings.TrimSpace(v)
			}
			if v, ok := strings.CutPrefix(line, "data:"); ok {
				data += strings.TrimSpace(v)
			}
		}
		// A name alone counts too: not every client skips an event without data.
		if strings.HasPrefix(data, "[DONE]") || name == "message_stop" || name == "response.completed" {
			return true
		}
	}
	return false
}

func TestStreamWriterRecovers(t *testing.T) {
	t.Parallel()
	const first = `data: {"id":"1","choices":[{"index":0,"delta":{"content":"first"}}]}` + "\n\n"
	const second = `data: {"id":"1","choices":[{"index":0,"delta":{"content":"second"}}]}` + "\n\n"
	const counts = `data: {"id":"1","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}` + "\n\n"
	const stop = `data: {"id":"1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	const done = "data: [DONE]\n\n"
	const nativeFirst = "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"first\"}}\n"
	const nativeStop = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n"
	const responsesDone = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{}}\n"
	text := func(s string) io.ReadCloser { return io.NopCloser(strings.NewReader(s)) }
	failing := func(s string) io.ReadCloser { return failingBody{strings.NewReader(s)} }
	// dataThenError returns s together with a read error.
	dataThenError := func(s string) io.ReadCloser {
		return io.NopCloser(iotest.DataErrReader(io.MultiReader(strings.NewReader(s), iotest.ErrReader(io.ErrUnexpectedEOF))))
	}

	tests := []struct {
		name     string
		path     string
		adapter  Adapter
		body     io.ReadCloser
		pii      bool
		complete bool
		// tokens is the number of prompt tokens of the usage event.
		tokens int
		// failOn makes the logger panic on a message containing it.
		failOn string
		// once requires one error event and one breaker failure.
		once bool
		// openDone is set where the unfinished event holds a done value, which
		// a lenient client would take for the end.
		openDone bool
		// stream is the exact answer, when set.
		stream string
	}{
		{name: "adapter", adapter: &failingAdapter{line: true}, body: text(first + second)},
		{name: "adapter with restore", adapter: &failingAdapter{line: true}, body: text(first + second), pii: true},
		{name: "passthrough, open event", body: failing(strings.TrimSuffix(first, "\n"))},
		{name: "passthrough with restore", body: failing(first), pii: true},
		{name: "after the done line", body: failing(first + "data: [DONE]\n"), complete: true, stream: first + done},
		{name: "after the done line and a comment", body: failing(first + "data: [DONE]\n: note\n"), complete: true,
			stream: first + "data: [DONE]\n: note\n\n"},
		{name: "more data after the done line", body: failing(first + "data: [DONE]\ndata: more\n"), openDone: true},
		{name: "done value with a suffix", body: failing(first + "data: [DONE] more\n"), openDone: true},
		{name: "rerank total only", path: "/v1/rerank", body: failing(`data: {"usage":{"total_tokens":7}}` + "\n\n"), tokens: 7},
		{name: "native", path: "/v1/messages", body: failing(nativeFirst)},
		{name: "native with restore", path: "/v1/messages", body: failing(nativeFirst + "\n"), pii: true},
		{name: "native after the last data line", path: "/v1/messages", body: failing(nativeFirst + "\n" + nativeStop),
			complete: true, stream: nativeFirst + "\n" + nativeStop + "\n"},
		{name: "responses after the last data line", path: "/v1/responses", body: failing(responsesDone),
			complete: true, stream: responsesDone + "\n"},
		{name: "native name of the last event only", path: "/v1/messages", body: failing(nativeFirst + "\nevent: message_stop\n")},
		{name: "responses name of the last event only", path: "/v1/responses", body: failing("event: response.completed\n")},
		{name: "after the last event", adapter: &failingAdapter{usage: true}, body: text(counts + done), complete: true, tokens: 3},
		{name: "after the last event with restore", adapter: &failingAdapter{usage: true}, body: text(counts + stop + done), pii: true, complete: true, tokens: 3},
		{name: "adapter fails twice", adapter: &failingAdapter{line: true, usage: true}, body: text(counts + second), tokens: 3},
		{name: "adapter fails twice with restore", adapter: &failingAdapter{line: true, usage: true}, body: text(counts + second), pii: true, tokens: 3},
		{name: "body wrapper", adapter: &failingAdapter{wrap: true}, body: text(first)},
		{name: "body close", body: failingClose{strings.NewReader(counts + done)}, complete: true, tokens: 3},
		{name: "after the error event", adapter: &failingAdapter{abort: true}, body: dataThenError(first + second), failOn: "scan error", once: true},
		{name: "after the error event with restore", adapter: &failingAdapter{abort: true}, body: dataThenError(first + second), pii: true, failOn: "scan error", once: true},
	}
	// One database and one PII engine serve all cases: setting them up is the
	// expensive part. Every case is told apart by its request ID.
	database := openStage0cDB(t)
	engine := newTestPIIEngine(t)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &recoverytest.Logs{}
			log := logs.Logger()
			if tc.failOn != "" {
				log = slog.New(failingMessage{log.Handler(), tc.failOn})
			}
			// A logger of its own, so that stopping it writes every event.
			events := usage.NewLogger(database, config.UsageConfig{BufferSize: 8, FlushInterval: time.Hour}, log, nil)
			events.Start()
			handler := NewProxyHandler(bhRegistry(t, "http://127.0.0.1:1"), log)
			handler.UsageLogger = events
			var filter *pii.Filter
			if tc.pii {
				filter = engine.NewFilter("")
				if _, err := filter.AnonymizeJSON([]byte(chatBody("m", "mail someone@piitest.example"))); err != nil {
					t.Fatal(err)
				}
			}
			var released, cancelled atomic.Int32
			// An open breaker lets a probe through at once, except where the
			// case counts failures.
			threshold, openFor := 1, time.Nanosecond
			if tc.once {
				threshold, openFor = 2, time.Minute
			}
			breaker := circuitbreaker.NewRegistry(circuitbreaker.Config{
				Enabled: true, Threshold: threshold, Timeout: openFor, HalfOpenMax: 1,
			}).Get("m")
			// The request holds the one probe slot of a half-open breaker, so
			// that a slot that is not released shows.
			if !tc.once {
				breaker.RecordFailure()
				if !breaker.Allow() || breaker.Allow() {
					t.Fatal("no probe slot reserved")
				}
			}
			keyInfo := terminationKeyInfo("org-recovery")
			spans := tracetest.NewSpanRecorder()
			tracer := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)).Tracer("test")
			handler.Tracer = tracer
			app := fiber.New()
			app.All("/v1/*", func(c fiber.Ctx) error {
				ctx, span := tracer.Start(c.Context(), "proxy.handle")
				defer func() { span.End() }()
				c.SetContext(ctx)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: tc.body}
				return handler.handleStreamingResponse(c, resp, context.CancelFunc(func() { cancelled.Add(1) }),
					Model{Name: "m"}, &keyInfo, tc.adapter, Deployment{Name: "m"}, time.Now(), tc.name, "m",
					time.Minute, 1<<20, func() { released.Add(1) }, breaker, filter)
			})
			path := tc.path
			if path == "" {
				path = "/v1/chat/completions"
			}
			req, err := http.NewRequest(http.MethodPost, path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := app.Test(req, testTimeout)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(testTimeout.Timeout)
			for (released.Load() == 0 || !strings.Contains(logs.String(), "background task failed")) && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}

			failed := strings.Contains(string(got), `"error"`)
			if failed == tc.complete || (!tc.openDone && completes(string(got)) != tc.complete) {
				t.Errorf("complete = %v, stream = %q", tc.complete, got)
			}
			if tc.stream != "" && string(got) != tc.stream {
				t.Errorf("stream = %q, want %q", got, tc.stream)
			}
			if !tc.complete && !tc.openDone {
				for _, terminal := range []string{"[DONE]", `"type":"message_stop"`, `"type":"response.completed"`} {
					if strings.Contains(string(got), terminal) {
						t.Errorf("aborted stream holds %s: %q", terminal, got)
					}
				}
			}
			switch {
			case tc.once:
				if n := strings.Count(string(got), `"error"`); n != 1 {
					t.Errorf("error events = %d, want 1: %q", n, got)
				}
				// Exactly one failure was counted: the next one opens a breaker
				// that takes two.
				if state := breaker.CurrentState(); state != circuitbreaker.Closed {
					t.Errorf("breaker = %v after one failed request, want closed", state)
				}
				breaker.RecordFailure()
				if state := breaker.CurrentState(); state != circuitbreaker.Open {
					t.Errorf("breaker = %v after a second failure, want open", state)
				}
			case tc.complete:
				if state := breaker.CurrentState(); state == circuitbreaker.Open || !breaker.Allow() {
					t.Errorf("breaker = %v, want the probe slot released", state)
				}
			default:
				if state := breaker.CurrentState(); state != circuitbreaker.Open {
					t.Errorf("breaker = %v, want open", state)
				}
			}
			events.Stop()
			want := http.StatusBadGateway
			if tc.complete {
				want = http.StatusOK
			}
			var rows, status, tokens int
			if err := database.SQL().QueryRowContext(context.Background(),
				"SELECT COUNT(*), COALESCE(MAX(status_code), 0), COALESCE(MAX(prompt_tokens), 0) FROM usage_events WHERE request_id = ?", tc.name).
				Scan(&rows, &status, &tokens); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || status != want || tokens != tc.tokens {
				t.Errorf("usage events = %d, status = %d, prompt tokens = %d, want 1, %d, %d", rows, status, tokens, want, tc.tokens)
			}
			if released.Load() != 1 || cancelled.Load() == 0 {
				t.Errorf("released = %d, cancelled = %d", released.Load(), cancelled.Load())
			}
			logged := logs.String()
			if !strings.Contains(logged, `"place":"proxy.stream`) {
				t.Errorf("recovery not logged: %s", logged)
			}
			if strings.Contains(logged, recoverytest.Marker) {
				t.Errorf("panic value in logs: %s", logged)
			}
			ended := spans.Ended()
			if len(ended) == 0 {
				t.Fatal("no span ended")
			}
			for _, s := range ended {
				exported := fmt.Sprint(s.Name(), s.Attributes(), s.Events(), s.Status())
				if strings.Contains(exported, recoverytest.Marker) {
					t.Errorf("panic value in span: %s", exported)
				}
			}
		})
	}
}

// TestStreamForwardsDoneLineAtOnce keeps the upstream open after a last line
// that has no blank line yet: the client gets the line without waiting.
func TestStreamForwardsDoneLineAtOnce(t *testing.T) {
	t.Parallel()
	upstream, send := io.Pipe()
	finished := make(chan struct{})
	handler := NewProxyHandler(bhRegistry(t, "http://127.0.0.1:1"), slog.New(slog.DiscardHandler))
	app := fiber.New()
	app.All("/v1/*", func(c fiber.Ctx) error {
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: upstream}
		keyInfo := terminationKeyInfo("org-open")
		return handler.handleStreamingResponse(c, resp, func() {}, Model{Name: "m"}, &keyInfo, nil,
			Deployment{Name: "m"}, time.Now(), "req", "m", time.Minute, 1<<20, func() { close(finished) }, nil, nil)
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true}) }()
	t.Cleanup(func() { _ = app.Shutdown() })
	// Runs before the shutdown, which waits for the open stream.
	t.Cleanup(func() { _ = send.Close() })
	go func() { _, _ = io.WriteString(send, "data: [DONE]\n") }()

	resp, err := (&http.Client{Timeout: testTimeout.Timeout}).Post(
		"http://"+listener.Addr().String()+"/v1/chat/completions", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "data: [DONE]\n" {
		t.Fatalf("line = %q, %v", line, err)
	}
	select {
	case <-finished:
		t.Error("the stream ended although the upstream is still open")
	default:
	}
}

// failingWriter panics with recoverytest.Marker when it is written to.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { panic(recoverytest.Marker) }

// TestStreamEndStepsRecover lets one step of the end of a failed stream panic:
// the others still run.
func TestStreamEndStepsRecover(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		complete  bool
		failWrite bool
		failUsage bool
	}{
		{name: "write of the error event", failWrite: true},
		{name: "write of the blank line", complete: true, failWrite: true},
		{name: "usage", failUsage: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &recoverytest.Logs{}
			breaker := circuitbreaker.NewRegistry(circuitbreaker.Config{
				Enabled: true, Threshold: 1, Timeout: time.Nanosecond, HalfOpenMax: 1,
			}).Get("m")
			breaker.RecordFailure()
			if !breaker.Allow() || breaker.Allow() {
				t.Fatal("no probe slot reserved")
			}
			out := io.Writer(io.Discard)
			if tc.failWrite {
				out = failingWriter{}
			}
			logged := false
			streamEnd{complete: tc.complete, rawEventOpen: true, breaker: breaker, logUsage: func() {
				logged = true
				if tc.failUsage {
					panic(recoverytest.Marker)
				}
			}}.finish(logs.Logger(), bufio.NewWriter(out))
			if !logged {
				t.Error("usage not logged")
			}
			if state := breaker.CurrentState(); (state == circuitbreaker.Open) == tc.complete {
				t.Errorf("breaker = %v, complete = %v", state, tc.complete)
			}
			if tc.complete && !breaker.Allow() {
				t.Error("probe slot not released")
			}
			if got := logs.String(); !strings.Contains(got, `"place":"proxy.stream_`) || strings.Contains(got, recoverytest.Marker) {
				t.Errorf("logs = %s", got)
			}
		})
	}
}
