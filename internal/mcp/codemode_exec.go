package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/fastschema/qjs"

	"github.com/voidmind-io/voidllm/internal/jsonx"
)

// sandboxScript removes dangerous global objects exposed by QuickJS's std and
// os modules, deletes the timer APIs, replaces console with a capture buffer,
// and returns the helper functions the executor calls from Go. It runs as its
// own eval before the script, and everything it returns is captured while the
// globals are still the engine's own, so a script that replaces JSON, String
// or Promise cannot change how its result or its logs are read.
//
// The helpers exist because the binding's own JSONStringify frees the string
// it returns before Go reads it, which corrupts large results; every value
// leaves the engine as a JS string read with String(), which copies first.
//
//   - enc(v) returns 'J' + JSON text, or 'W' + a note line + JSON text when the
//     value could not be represented and was reduced.
//   - track(v) / settled(t) await a Promise or thenable completion value
//     without blocking: pending jobs are drained by the caller in between.
//   - logs() returns the captured console output as JSON text.
const sandboxScript = `(() => {
const stringify = JSON.stringify, parse = JSON.parse, toStr = String;
const isFinite_ = Number.isFinite, ErrorCtor = Error, PromiseCtor = Promise;
delete globalThis.std;
delete globalThis.os;
delete globalThis.bjson;
delete globalThis.setTimeout;
delete globalThis.setInterval;
delete globalThis.clearTimeout;
delete globalThis.clearInterval;
delete globalThis.print;
delete globalThis.eval;
delete globalThis.Function;
const refuse = () => { throw new TypeError('code generation from strings is not available'); };
for (const f of [function () {}, async function () {}, function* () {}, async function* () {}]) {
  Object.defineProperty(Object.getPrototypeOf(f), 'constructor', {value: refuse, writable: false, configurable: false});
}
const logs = [];
const MAX_LOG_ENTRIES = 1000, MAX_LOG_BYTES = 262144, MAX_LOG_MSG = 65536;
let logBytes = 0, logsFull = false;
const show = (v) => { try { return toStr(v); } catch (e) { return '[unprintable]'; } };
const logger = (level) => (...a) => {
  let msg = '';
  for (let i = 0; i < a.length; i++) { if (i > 0) msg += ' '; msg += show(a[i]); }
  if (logsFull) return;
  if (msg.length > MAX_LOG_MSG) msg = msg.slice(0, MAX_LOG_MSG) + '...';
  if (logs.length >= MAX_LOG_ENTRIES || logBytes + msg.length > MAX_LOG_BYTES) {
    logsFull = true;
    logs.push({level: 'warn', msg: '[logs truncated]'});
    return;
  }
  logBytes += msg.length;
  logs.push({level: level, msg: msg});
};
globalThis.console = {log: logger('log'), warn: logger('warn'), error: logger('error'), info: logger('info'), debug: logger('debug')};
const NOTE_NULL = 'the result could not be encoded as JSON and was returned as null';
const NOTE_TEXT = 'the result could not be encoded as JSON and was returned as text';
const replacer = (k, val) => (val instanceof ErrorCtor) ? {name: show(val.name), message: show(val.message)} : val;
const enc = (v) => {
  try {
    const t = typeof v;
    if (v === undefined || v === null || t === 'function' || t === 'symbol') return 'Jnull';
    if (t === 'string') {
      const s = v.trim();
      if (s.length > 0 && (s[0] === '{' || s[0] === '[')) {
        try { parse(s); return 'J' + s; } catch (e) { /* plain text */ }
      }
      return 'J' + stringify(v);
    }
    if (t === 'number') return 'J' + (isFinite_(v) ? stringify(v) : 'null');
    if (t === 'boolean') return 'J' + stringify(v);
    if (t === 'bigint') return 'W' + NOTE_TEXT + '\n' + stringify(toStr(v));
    const out = stringify(v, replacer);
    if (out === undefined) return 'W' + NOTE_NULL + '\nnull';
    return 'J' + out;
  } catch (e) {
    return 'W' + NOTE_NULL + '\nnull';
  }
};
const track = (v) => {
  const t = {s: 0, v: undefined};
  try { PromiseCtor.resolve(v).then((x) => { t.s = 1; t.v = x; }, (e) => { t.s = 2; t.v = e; }); } catch (e) { t.s = 2; t.v = e; }
  return t;
};
const settled = (t) => {
  if (t.s === 0) return 'P';
  if (t.s === 1) return enc(t.v);
  const e = t.v;
  let text = 'the script ended with a rejected promise';
  try {
    if (e instanceof ErrorCtor) {
      text = show(e);
      try {
        const st = e.stack;
        if (typeof st === 'string' && st !== '') text += '\n' + st;
      } catch (x) { /* a stack that cannot be read is left out */ }
    } else if (typeof e === 'string') {
      text = e;
    }
  } catch (x) { /* keep the generic text */ }
  return 'R' + stringify(text);
};
return {enc: enc, track: track, settled: settled, logs: () => stringify(logs)};
})()`

// ToolCaller executes a single MCP tool call through the VoidLLM gateway,
// preserving authentication, access control, session management, metrics,
// and usage logging. serverAlias identifies the upstream MCP server, toolName
// is the tool to invoke, and args is the JSON-encoded arguments object.
type ToolCaller func(ctx context.Context, serverAlias, toolName string, args jsonx.RawMessage) (jsonx.RawMessage, error)

// ExecuteParams holds the input for a Code Mode script execution.
type ExecuteParams struct {
	// Code is the JavaScript source code to execute.
	Code string
	// ServerTools maps server alias to the list of tools available from that
	// server. Only these tools are injected into the sandbox.
	ServerTools map[string][]Tool
	// CallTool routes individual tool calls through the VoidLLM gateway.
	CallTool ToolCaller
	// MaxToolCalls is the maximum number of tool calls allowed per execution.
	// Zero means no limit.
	MaxToolCalls int
	// ExecutionID is a UUIDv7 generated by the caller that uniquely identifies
	// this execute_code invocation. It is threaded through to every tool call
	// log so that all tool calls from one execution can be grouped together.
	ExecutionID string
	// OnToolResult is an optional hook called after each successful tool call
	// with the unwrapped result. It is invoked in a separate goroutine and must
	// not block. serverAlias and toolName identify the tool; result is the
	// unwrapped JSON payload.
	OnToolResult func(serverAlias, toolName string, result jsonx.RawMessage)
}

// ExecuteResult holds the output of a Code Mode script execution.
type ExecuteResult struct {
	// ExecutionID is the UUIDv7 that was passed in via ExecuteParams. It
	// groups all tool call log entries for this execution.
	ExecutionID string `json:"execution_id"`
	// Result is the final return value of the script, JSON-encoded.
	Result jsonx.RawMessage `json:"result"`
	// ToolCalls records every tool invocation made during execution.
	ToolCalls []ToolCallLog `json:"tool_calls"`
	// Logs captures console.log/warn/error/info/debug output from the script.
	// Each entry has "level" and "msg" fields.
	Logs []ConsoleLog `json:"logs"`
	// DurationMS is the total wall-clock execution time in milliseconds.
	DurationMS int64 `json:"duration_ms"`
	// Error is non-empty when the script failed (syntax error, timeout, OOM,
	// or unhandled exception).
	Error string `json:"error,omitempty"`
	// ErrorKind is ErrorKindTimeout when the run's context deadline expired;
	// it is empty for every other failure and for success.
	ErrorKind ErrorKind `json:"-"`
}

// ErrorKind classifies why a Code Mode run was stopped.
type ErrorKind string

const (
	// ErrorKindNone means the run was not stopped by a runtime limit.
	ErrorKindNone ErrorKind = ""
	// ErrorKindTimeout means the run exceeded its time limit.
	ErrorKindTimeout ErrorKind = "timeout"
)

// ConsoleLog is a single console output captured from a Code Mode script.
type ConsoleLog struct {
	// Level is the console method that was called (log, warn, error, info, debug).
	Level string `json:"level"`
	// Msg is the concatenated string representation of all arguments.
	Msg string `json:"msg"`
}

// ToolCallLog records a single tool invocation made from within a Code Mode script.
type ToolCallLog struct {
	// Server is the MCP server alias.
	Server string `json:"server"`
	// Tool is the tool name as registered on the upstream server.
	Tool string `json:"tool"`
	// DurationMS is the tool call round-trip time in milliseconds.
	DurationMS int64 `json:"duration_ms"`
	// Status is "success" or "error".
	Status string `json:"status"`
}

// Executor runs Code Mode scripts in sandboxed QJS runtimes.
type Executor struct {
	pool *RuntimePool
}

// NewExecutor creates a Code Mode executor backed by the given runtime pool.
func NewExecutor(pool *RuntimePool) *Executor {
	return &Executor{pool: pool}
}

// Execute runs JavaScript code in a sandboxed QJS runtime with MCP tools
// injected as async functions. Returns the execution result including all
// tool call logs. The runtime is acquired from the pool and always discarded
// after execution to prevent cross-user JS global state leakage.
func (e *Executor) Execute(ctx context.Context, params ExecuteParams) (res *ExecuteResult, retErr error) {
	rt, rc, err := e.pool.acquire(ctx, e.pool.Timeout())
	if err != nil {
		return nil, fmt.Errorf("acquire runtime: %w", err)
	}
	// From here on the run is bound to rc, which ends at the configured time
	// limit: the engine is stopped when it expires, and tool calls in flight
	// see it as their context.
	ctx = rc.ctx
	defer rc.cancel()

	// Always release with healthy=false. Runtimes are never reused across
	// executions — this prevents cross-user JS global state leakage.
	defer func() {
		rc.cancel()
		e.pool.Release(rt, false)
	}()

	start := time.Now()

	result := &ExecuteResult{
		ExecutionID: params.ExecutionID,
	}

	var (
		logMu    sync.Mutex
		toolLogs []ToolCallLog
	)

	qctx := rt.Context()

	// toolCallCount tracks the number of tool calls made so far. The counter
	// is shared across all registered tool functions via closure.
	var toolCallCount atomic.Int64

	// Build dispatch map keyed by "alias/toolName"
	dispatchMap := make(map[string]struct {
		call  func(jsonx.RawMessage) (jsonx.RawMessage, error)
		alias string
		tool  string
	})
	for alias, tools := range params.ServerTools {
		for _, tool := range tools {
			key := alias + "/" + tool.Name
			capturedAlias, capturedTool := alias, tool.Name
			dispatchMap[key] = struct {
				call  func(jsonx.RawMessage) (jsonx.RawMessage, error)
				alias string
				tool  string
			}{
				call: func(args jsonx.RawMessage) (jsonx.RawMessage, error) {
					if params.CallTool != nil {
						return params.CallTool(ctx, capturedAlias, capturedTool, args)
					}
					return nil, errors.New("no tool caller configured")
				},
				alias: capturedAlias,
				tool:  capturedTool,
			}
		}
	}

	// Every __callTool call settles with a {ok, value} or {ok:false, error}
	// record: settle resolves the call's promise with a JSON record, resolve
	// builds that record from a map and fail builds the error record. The JS
	// preamble turns a failed record into a thrown Error, so scripts always
	// see a real Error object: a host-side rejection would reach them as an
	// exception sentinel that cannot be read.
	settle := func(this *qjs.This, payload string) {
		if err := this.Promise().Resolve(qctx.ParseJSON(payload)); err == nil {
			return
		}
		// Resolving failed: reject instead so the script is not left waiting.
		// If that fails too the promise stays pending until the run's time
		// limit ends the execution.
		this.Promise().Reject(qctx.NewString("tool call failed")) //nolint:errcheck // last resort, nothing further to do on failure
	}
	resolve := func(this *qjs.This, rec map[string]any) {
		b, mErr := jsonx.Marshal(rec)
		if mErr != nil {
			b = []byte(`{"ok":false,"error":"tool call failed"}`)
		}
		settle(this, string(b))
	}
	fail := func(this *qjs.This, msg string) {
		resolve(this, map[string]any{"ok": false, "error": boundErrorText(msg)})
	}

	// Register a single async dispatch function. The JS Proxy preamble calls
	// __callTool(alias, toolName, argsJSON) for every tool invocation.
	qctx.SetAsyncFunc("__callTool", func(this *qjs.This) {
		if params.MaxToolCalls > 0 && toolCallCount.Add(1) > int64(params.MaxToolCalls) {
			fail(this, fmt.Sprintf("tool call limit exceeded (max %d)", params.MaxToolCalls))
			return
		}

		args := this.Args()
		if len(args) < 3 {
			for _, a := range args {
				a.Free()
			}
			fail(this, "__callTool requires 3 arguments")
			return
		}
		alias := args[0].String()
		toolName := args[1].String()
		rawArgs := jsonx.RawMessage(args[2].String())
		for _, a := range args {
			a.Free()
		}
		if len(rawArgs) == 0 {
			rawArgs = jsonx.RawMessage("{}")
		}

		key := alias + "/" + toolName
		entry, ok := dispatchMap[key]
		if !ok {
			logMu.Lock()
			toolLogs = append(toolLogs, ToolCallLog{Server: alias, Tool: toolName, Status: "error"})
			logMu.Unlock()
			fail(this, fmt.Sprintf("unknown tool: %s/%s", alias, toolName))
			return
		}

		callStart := time.Now()
		callResult, callErr := entry.call(rawArgs)
		durationMS := time.Since(callStart).Milliseconds()

		// A failed call rejects, as does a tool result flagged isError (with
		// its text as the message) and a result that cannot be read. The tool
		// log records every one of those as an error.
		var (
			failText  string
			unwrapped jsonx.RawMessage
		)
		switch {
		case callErr != nil:
			if failText = callErr.Error(); failText == "" {
				failText = "tool call failed"
			}
		default:
			if text, isErr := toolResultError(callResult); isErr {
				failText = text
			} else if unwrapped = unwrapToolResult(callResult); !jsonx.Valid(unwrapped) {
				failText = "tool returned an unreadable response"
			}
		}
		status := "success"
		if failText != "" {
			status = "error"
		}

		logMu.Lock()
		toolLogs = append(toolLogs, ToolCallLog{
			Server: entry.alias, Tool: entry.tool, DurationMS: durationMS, Status: status,
		})
		logMu.Unlock()

		if failText != "" {
			fail(this, failText)
			return
		}
		const maxCaptureSize = 1 << 20 // 1 MB — skip inference for huge responses to bound memory.
		if params.OnToolResult != nil && len(unwrapped) <= maxCaptureSize {
			captured := make(jsonx.RawMessage, len(unwrapped))
			copy(captured, unwrapped)
			go params.OnToolResult(entry.alias, entry.tool, captured)
		}
		rec := make([]byte, 0, len(unwrapped)+24)
		rec = append(rec, `{"ok":true,"value":`...)
		rec = append(rec, unwrapped...)
		rec = append(rec, '}')
		settle(this, string(rec))
	})

	// Everything that reads values back out of the engine goes through helper
	// functions captured before the script runs.
	helpers, helpersErr := loadSandboxHelpers(rt)
	if helpersErr != nil {
		return nil, fmt.Errorf("prepare sandbox: %w", helpersErr)
	}
	defer guard(helpers.free)

	preamble := buildProxyPreamble(params.ServerTools)
	// The trailing "undefined;" statement makes undefined, not the last
	// statement of the preamble, the completion value of a script that
	// produces none of its own (for example a lone declaration).
	prefix := preamble + "undefined;\n"
	lineOffset := strings.Count(prefix, "\n")

	// Recover from any panic inside the engine (e.g. WASM OOM) and mark the
	// runtime as unhealthy so the pool replaces it. The text of the panic
	// (which can carry a Go stack trace) is never returned; the run is
	// classified from the context and from the engine's own report.
	defer func() {
		if r := recover(); r != nil {
			result.DurationMS = time.Since(start).Milliseconds()
			result.ToolCalls = snapshotToolLogs(&logMu, toolLogs)
			result.ErrorKind = kindFromContext(ctx)
			result.Error = "runtime panic"
			if result.ErrorKind != ErrorKindNone {
				result.Error += ": " + string(result.ErrorKind)
			}
			res = result
			retErr = nil
		}
	}()

	// The execution mode is decided before anything runs: compiling the plain
	// form executes nothing. A script that compiles runs as is (its completion
	// value is the result). A top-level return is only legal inside a
	// function, so such a script runs as the body of an async function, where
	// top-level await keeps working; there the returned value is the result
	// and a trailing expression is ignored. The decision relies on QuickJS
	// reporting that case as "return not in a function"; any other compile
	// error is reported as is. Exactly one eval ever executes.
	// The script is named with a random token, so only stack frames the
	// engine itself produced carry it; text a script throws cannot be
	// mistaken for a frame when locations are rebased.
	fileName := newScriptFileName()
	if usesDynamicImport(params.Code) {
		result.DurationMS = time.Since(start).Milliseconds()
		result.ToolCalls = snapshotToolLogs(&logMu, toolLogs)
		result.Logs = helpers.consoleLogs()
		result.Error = "dynamic import is not available in Code Mode"
		return result, nil
	}

	fullCode := prefix + params.Code
	scriptLines := 0
	_, compileErr := rt.Compile(fileName, qjs.Code(fullCode), qjs.FlagAsync())
	if compileErr != nil && strings.Contains(compileErr.Error(), "return not in a function") {
		// The opening of the wrapper shares the first line of the user's
		// code, so line numbers are those of the plain form. A returned
		// Error is reduced to {name, message}, as the engine would otherwise
		// report it as a thrown exception.
		const wrapOpen = "await (v => v instanceof Error ? {name: v.name, message: v.message} : v)(await (async () => {"
		scriptLines = strings.Count(params.Code, "\n") + 1
		fullCode = prefix + wrapOpen + params.Code + "\n})())"
		_, compileErr = rt.Compile(fileName, qjs.Code(fullCode), qjs.FlagAsync())
	}

	var (
		evalResult *qjs.Value
		evalErr    = compileErr
	)
	if compileErr == nil {
		evalResult, evalErr = rt.Eval(fileName, qjs.Code(fullCode), qjs.FlagAsync())
	}

	var (
		encoded jsonx.RawMessage
		note    string
	)
	if evalErr == nil && evalResult != nil {
		encoded, note, evalErr = helpers.finish(rt, evalResult)
		guard(evalResult.Free)
	}

	// Reading the result runs script code (toJSON, then, promise jobs); if
	// the time limit ended the engine meanwhile, the reader reports a
	// failure that is really the limit.
	if evalErr == nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		evalErr = errors.New("execution time limit exceeded")
	}

	result.DurationMS = time.Since(start).Milliseconds()
	result.ToolCalls = snapshotToolLogs(&logMu, toolLogs)
	result.Logs = helpers.consoleLogs()

	if evalErr != nil {
		result.Error = relocateScriptLines(evalErr.Error(), fileName, lineOffset, scriptLines)
		result.ErrorKind = kindFromContext(ctx)
		return result, nil
	}

	if encoded != nil {
		result.Result = encoded
		if note != "" {
			result.Logs = append(result.Logs, ConsoleLog{Level: "warn", Msg: note})
		}
	}

	return result, nil
}

// sandboxHelpers holds the helper functions sandboxScript returned, captured
// before any script code ran.
type sandboxHelpers struct {
	ctx                           *qjs.Context
	enc, track, settled, logsFunc *qjs.Value
}

// loadSandboxHelpers runs sandboxScript and captures its helper functions.
func loadSandboxHelpers(rt *qjs.Runtime) (*sandboxHelpers, error) {
	obj, err := rt.Eval("code_mode_sandbox.js", qjs.Code(sandboxScript))
	if err != nil {
		return nil, err
	}
	defer obj.Free()
	h := &sandboxHelpers{
		ctx:      rt.Context(),
		enc:      obj.GetPropertyStr("enc"),
		track:    obj.GetPropertyStr("track"),
		settled:  obj.GetPropertyStr("settled"),
		logsFunc: obj.GetPropertyStr("logs"),
	}
	return h, nil
}

// free releases the captured functions.
func (h *sandboxHelpers) free() {
	h.enc.Free()
	h.track.Free()
	h.settled.Free()
	h.logsFunc.Free()
}

// guard runs fn and contains a panic from it. Releasing engine values after
// the engine was stopped (time limit, shutdown) fails; that is expected and
// must not surface.
func guard(fn func()) {
	defer func() { _ = recover() }()
	fn()
}

// call invokes fn with args and returns the string it produced.
func (h *sandboxHelpers) call(fn *qjs.Value, args ...*qjs.Value) (string, error) {
	this := h.ctx.NewUndefined()
	defer this.Free()
	out, err := h.ctx.Invoke(fn, this, args...)
	if err != nil {
		return "", err
	}
	defer out.Free()
	return out.String(), nil
}

// consoleLogs returns the captured console output, or an empty non-nil slice
// when there is none or it cannot be read.
func (h *sandboxHelpers) consoleLogs() (logs []ConsoleLog) {
	logs = []ConsoleLog{}
	defer func() {
		if r := recover(); r != nil {
			logs = []ConsoleLog{}
		}
	}()
	text, err := h.call(h.logsFunc)
	if err != nil {
		return logs
	}
	var parsed []ConsoleLog
	if jsonx.Unmarshal([]byte(text), &parsed) == nil && parsed != nil {
		logs = parsed
	}
	return logs
}

// finish turns the script's completion value into its JSON result. A Promise
// or other thenable is followed to its settled value without blocking: the
// engine has already drained its jobs once the script ended, so a promise that
// is still pending now can never settle and is reported as such. Encoding
// never fails a run that got this far: a value that cannot be encoded is
// reduced (note says how) and a failure inside the encoder itself yields null.
func (h *sandboxHelpers) finish(rt *qjs.Runtime, v *qjs.Value) (raw jsonx.RawMessage, note string, err error) {
	nullNote := "the result could not be encoded as JSON and was returned as null"
	defer func() {
		if r := recover(); r != nil {
			raw, note, err = jsonx.RawMessage("null"), nullNote, nil
		}
	}()

	out, callErr := h.encode(rt, v)
	if callErr != nil {
		return jsonx.RawMessage("null"), nullNote, nil
	}
	switch {
	case out == "P":
		return nil, "", errors.New("the script ended with a Promise that never settles")
	case strings.HasPrefix(out, "R"):
		var text string
		if jsonx.Unmarshal([]byte(strings.TrimPrefix(out, "R")), &text) != nil || text == "" {
			text = "the script ended with a rejected promise"
		}
		return nil, "", errors.New(text)
	case strings.HasPrefix(out, "J"):
		text := out[1:]
		if !utf8.ValidString(text) {
			return quoteInvalidUTF8(text), "the result held text that is not valid UTF-8 and was returned as an escaped string", nil
		}
		if jsonx.Valid([]byte(text)) {
			return jsonx.RawMessage(text), "", nil
		}
	case strings.HasPrefix(out, "W"):
		n, text, _ := strings.Cut(out[1:], "\n")
		if !utf8.ValidString(text) {
			return quoteInvalidUTF8(text), n, nil
		}
		if jsonx.Valid([]byte(text)) {
			return jsonx.RawMessage(text), n, nil
		}
	}
	return jsonx.RawMessage("null"), nullNote, nil
}

// quoteInvalidUTF8 returns text as a JSON string, with every invalid byte
// sequence replaced by U+FFFD.
func quoteInvalidUTF8(text string) jsonx.RawMessage {
	b, err := jsonx.Marshal(strings.ToValidUTF8(text, "\uFFFD"))
	if err != nil {
		return jsonx.RawMessage("null")
	}
	return jsonx.RawMessage(b)
}

// encode runs the encoder (or, for a Promise or thenable, the tracker and
// then the settled-value reader) and returns the helper's output.
func (h *sandboxHelpers) encode(rt *qjs.Runtime, v *qjs.Value) (string, error) {
	if !isThenable(v) {
		return h.call(h.enc, v)
	}
	tracker, err := h.ctx.Invoke(h.track, h.ctx.NewUndefined(), v)
	if err != nil {
		return "", err
	}
	defer tracker.Free()
	// Evaluating anything runs the jobs queued behind the tracker's handlers.
	drained, err := rt.Eval("code_mode_drain.js", qjs.Code("0"))
	if err != nil {
		return "", err
	}
	drained.Free()
	return h.call(h.settled, tracker)
}

// isThenable reports whether v is a Promise or an object with a callable then.
func isThenable(v *qjs.Value) bool {
	if v.IsPromise() {
		return true
	}
	if !v.IsObject() || v.IsFunction() {
		return false
	}
	then := v.GetPropertyStr("then")
	defer then.Free()
	return then.IsFunction()
}

// dynamicImportRe matches the import keyword followed (past whitespace and
// comments) by an opening parenthesis, the form of a dynamic import call.
var dynamicImportRe = regexp.MustCompile(`\bimport(?:\s|/\*[\s\S]*?\*/|//[^\n]*\n)*\(`)

// usesDynamicImport reports whether code contains a dynamic import call. The
// engine resolves its built-in modules without consulting any loader, so
// they cannot be withheld at that level; instead the call itself is refused
// before anything runs, and eval and the Function constructors that could
// build such a call from a string are removed by sandboxScript. A property
// access such as x.import(...) is an ordinary method call and is allowed.
// The scan is deliberately conservative: the text of a string or comment that
// looks like a call is refused as well.
func usesDynamicImport(code string) bool {
	for _, loc := range dynamicImportRe.FindAllStringIndex(code, -1) {
		i := loc[0] - 1
		for i >= 0 && (code[i] == ' ' || code[i] == '\t' || code[i] == '\n' || code[i] == '\r') {
			i--
		}
		if i >= 0 && code[i] == '.' {
			continue
		}
		return true
	}
	return false
}

// kindFromContext classifies a failed run. The only typed signal available is
// the context: an expired deadline is a timeout. Nothing else is classified,
// deliberately: engine errors and panic texts can be forged by a script
// (a thrown error can carry any text), and memory exhaustion is no longer
// detected reliably, so those runs are plain errors. The "oom" metric label
// stays defined but is not emitted.
func kindFromContext(ctx context.Context) ErrorKind {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrorKindTimeout
	}
	return ErrorKindNone
}

// buildProxyPreamble generates a JavaScript preamble that uses ES6 Proxy
// objects to dispatch tool calls dynamically. The Proxy intercepts property
// access on the `tools` object: tools.alias.toolName(args) calls
// __callTool(alias, toolName, JSON.stringify(args || {})).
//
// All helpers live inside the closure that builds `tools`, so the only global
// binding the preamble adds is `tools` itself and user scripts are free to
// declare their own helpers of any name; JSON.stringify is captured there
// too. Property access never dispatches names that collide with JS protocol
// or prototype members: `then`, `toJSON` and non-string keys read as
// undefined, and the Object.prototype members (toString, valueOf,
// constructor, hasOwnProperty, __proto__, ...) resolve normally, so
// `await tools.alias`, String(), console.log and JSON.stringify of a proxy
// never make a tool call. A tool with such a name is reached with
// tools.call(alias, toolName, args), which dispatches any registered tool by
// name. A server alias named "call" shadows tools.call.
func buildProxyPreamble(serverTools map[string][]Tool) string {
	if len(serverTools) == 0 {
		return "delete globalThis.__callTool;\nconst tools = {};\n"
	}

	var aliases []string
	for alias := range serverTools {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)

	var sb strings.Builder
	sb.WriteString("const tools = (() => {\n")
	sb.WriteString("const __stringify = JSON.stringify;\n")
	sb.WriteString("const __callTool = globalThis.__callTool;\n")
	sb.WriteString("delete globalThis.__callTool;\n")
	sb.WriteString("const __servers = new Map([")
	for i, alias := range aliases {
		if i > 0 {
			sb.WriteString(",")
		}
		a, _ := jsonx.Marshal(alias)
		names := make([]string, 0, len(serverTools[alias]))
		for _, tool := range serverTools[alias] {
			names = append(names, tool.Name)
		}
		n, _ := jsonx.Marshal(names)
		sb.WriteString("[")
		sb.Write(a)
		sb.WriteString(",new Set(")
		sb.Write(n)
		sb.WriteString(")]")
	}
	sb.WriteString("]);\n")
	sb.WriteString("const __call = (alias, toolName, argsJSON) => __callTool(alias, toolName, argsJSON).then(r => {\n")
	sb.WriteString("  if (r && r.ok) return r.value;\n")
	sb.WriteString("  throw new Error(r && typeof r.error === 'string' ? r.error : 'tool call failed');\n")
	sb.WriteString("});\n")
	sb.WriteString("const __direct = (alias, toolName, args) => {\n")
	sb.WriteString("  const names = typeof alias === 'string' ? __servers.get(alias) : undefined;\n")
	sb.WriteString("  if (names === undefined || typeof toolName !== 'string' || !names.has(toolName)) return Promise.reject(new Error('unknown tool: ' + String(alias) + '/' + String(toolName)));\n")
	sb.WriteString("  return __call(alias, toolName, __stringify(args || {}));\n")
	sb.WriteString("};\n")
	sb.WriteString("const __plain = (target, key) => (typeof key === 'string' && key !== 'then' && key !== 'toJSON') ? Reflect.get(target, key) : undefined;\n")
	sb.WriteString("return new Proxy({}, {\n")
	sb.WriteString("  get(target, alias) {\n")
	sb.WriteString("    if (typeof alias !== 'string' || !__servers.has(alias)) return alias === 'call' ? __direct : __plain(target, alias);\n")
	sb.WriteString("    return new Proxy({}, {\n")
	sb.WriteString("      get(inner, toolName) {\n")
	sb.WriteString("        if (typeof toolName !== 'string' || toolName === 'then' || toolName === 'toJSON' || Reflect.has(Object.prototype, toolName)) return __plain(inner, toolName);\n")
	sb.WriteString("        return (args) => __call(alias, toolName, __stringify(args || {}));\n")
	sb.WriteString("      }\n")
	sb.WriteString("    });\n")
	sb.WriteString("  }\n")
	sb.WriteString("});\n")
	sb.WriteString("})();\n")
	return sb.String()
}

// maxErrorTextBytes bounds every error text handed to a script.
const maxErrorTextBytes = 1024

// boundErrorText truncates msg to maxErrorTextBytes on a rune boundary.
func boundErrorText(msg string) string {
	if len(msg) <= maxErrorTextBytes {
		return msg
	}
	cut := maxErrorTextBytes
	for cut > 0 && !utf8.RuneStart(msg[cut]) {
		cut--
	}
	return msg[:cut] + "..."
}

// newScriptFileName returns a file name for one run's script: "code_mode_"
// plus a random token. The token never leaves the executor; relocateScriptLines
// replaces it with "code_mode.js".
func newScriptFileName() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "code_mode_0.js"
	}
	return "code_mode_" + hex.EncodeToString(b[:]) + ".js"
}

// relocateScriptLines rewrites the source locations in the stack frames of an
// error so that line 1 is the first line of the user's script rather than of
// the internal preamble placed in front of it, and names the file
// "code_mode.js". Only lines that are frames of fileName (the run's own token
// name) are touched, never message text. A frame inside the preamble, or past
// the end of the script (scriptLines > 0, where the executor's own closing
// wrapper sits), becomes "code_mode.js:internal". Columns are dropped: the
// engine reports them relative to code the executor added.
func relocateScriptLines(msg, fileName string, lineOffset, scriptLines int) string {
	frame := regexp.MustCompile(`^([ \t]+at .*?)` + regexp.QuoteMeta(fileName) + `:(\d+)(?::\d+)?(\)?)$`)
	lines := strings.Split(msg, "\n")
	for i, l := range lines {
		m := frame.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		line, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		if line <= lineOffset || (scriptLines > 0 && line > lineOffset+scriptLines) {
			lines[i] = m[1] + "code_mode.js:internal" + m[3]
			continue
		}
		lines[i] = m[1] + "code_mode.js:" + strconv.Itoa(line-lineOffset) + m[3]
	}
	return strings.Join(lines, "\n")
}

// snapshotToolLogs returns a copy of the accumulated tool call logs under the
// provided mutex. It always returns a non-nil slice so that JSON serialisation
// produces an array rather than null.
func snapshotToolLogs(mu *sync.Mutex, logs []ToolCallLog) []ToolCallLog {
	mu.Lock()
	defer mu.Unlock()
	out := make([]ToolCallLog, len(logs))
	copy(out, logs)
	return out
}
