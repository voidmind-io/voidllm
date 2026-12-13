package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

// scriptCase is one script and the result (or error text) it must produce.
type scriptCase struct {
	name      string
	code      string
	want      string // exact result JSON; empty when wantErr is set
	wantErr   string // substring of result.Error
	wantCalls int64  // -1 skips the check
	wantLog   string // substring of one console log entry, if non-empty
}

func runCases(t *testing.T, cases []scriptCase) {
	t.Helper()
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var n atomic.Int64
			res := runScript(t, tt.code, countingCaller(&n))
			if tt.wantErr != "" {
				if !strings.Contains(res.Error, tt.wantErr) {
					t.Errorf("result.Error = %q, want it to contain %q", res.Error, tt.wantErr)
				}
			} else {
				if res.Error != "" {
					t.Fatalf("result.Error = %q", res.Error)
				}
				if string(res.Result) != tt.want {
					t.Errorf("Result = %s, want %s", res.Result, tt.want)
				}
			}
			if tt.wantCalls >= 0 && n.Load() != tt.wantCalls {
				t.Errorf("tool calls = %d, want %d", n.Load(), tt.wantCalls)
			}
			if tt.wantLog != "" {
				found := false
				for _, l := range res.Logs {
					found = found || strings.Contains(l.Msg, tt.wantLog)
				}
				if !found {
					t.Errorf("logs = %+v, want an entry containing %q", res.Logs, tt.wantLog)
				}
			}
		})
	}
}

// Item 1: the preamble leaves user names alone and proxies are not thenables.
func TestExecute_PreambleAndProxies(t *testing.T) {
	t.Parallel()
	runCases(t, []scriptCase{
		{name: "UserMayDeclareCall", code: "const __call = 1; const __servers = 2; return __call + __servers", want: "3", wantCalls: 0},
		{name: "AwaitAlias", code: "const a = await tools.svc; return typeof a", want: `"object"`, wantCalls: 0},
		{name: "AwaitTools", code: "const a = await tools; return typeof a", want: `"object"`, wantCalls: 0},
		{name: "ReturnAlias", code: "return tools.svc", want: `{}`, wantCalls: 0},
		{name: "ConsoleLogAlias", code: "console.log('x', tools.svc, tools); return 1", want: "1", wantCalls: 0, wantLog: "[object Object]"},
		{name: "StringOfAlias", code: "return String(tools.svc)", want: `"[object Object]"`, wantCalls: 0},
		{name: "JSONOfAlias", code: "return JSON.stringify(tools.svc)", want: `{}`, wantCalls: 0},
		{name: "ToolsStillCallable", code: "return await tools.svc.read({})", want: `"done"`, wantCalls: 1},
		{name: "SymbolKeyOnAlias", code: "return typeof tools.svc[Symbol.iterator]", want: `"undefined"`, wantCalls: 0},
	})
}

// Item 2: a plain script's completion value is awaited.
func TestExecute_CompletionValuesAreAwaited(t *testing.T) {
	t.Parallel()
	runCases(t, []scriptCase{
		{name: "AsyncMainCall", code: "async function main() { await tools.svc.write({}); return 5 }\nmain()", want: "5", wantCalls: 1},
		{name: "BarePromise", code: "Promise.resolve(7)", want: "7", wantCalls: 0},
		{name: "Thenable", code: "({ then(r) { r(9) } })", want: "9", wantCalls: 0},
		{name: "RejectedPromise", code: "Promise.reject(new Error('nope'))", wantErr: "nope", wantCalls: 0},
		{name: "PlainObjectNotAwaited", code: "({ a: 1 })", want: `{"a":1}`, wantCalls: 0},
		{name: "TrailingExpressionIgnoredOnceReturnExists", code: "return 1\n2", want: "1", wantCalls: 0},
	})
}

// Item 4: encoding never fails a run.
func TestExecute_ResultEncodingNeverFails(t *testing.T) {
	t.Parallel()
	runCases(t, []scriptCase{
		{name: "BigInt", code: "return 10n", want: `"10"`, wantCalls: 0, wantLog: "could not be encoded"},
		{name: "Cyclic", code: "const a = {}; a.a = a; return a", want: `null`, wantCalls: 0, wantLog: "could not be encoded"},
		{name: "CyclicArray", code: "const a = [1]; a.push(a); return a", want: `null`, wantCalls: 0, wantLog: "returned as null"},
		{name: "CyclicNestedInArray", code: "const o = {}; o.o = o; return [1, o]", want: `null`, wantCalls: 0, wantLog: "returned as null"},
		{name: "ToJSONUndefined", code: "return { toJSON() {} }", want: `null`, wantCalls: 0, wantLog: "could not be encoded"},
		{name: "BoxedString", code: "return new String('boxed')", want: `"boxed"`, wantCalls: 0},
		{name: "PlainBigInt", code: "10n", want: `"10"`, wantCalls: 0, wantLog: "could not be encoded"},
		{name: "ReturnedError", code: "return new Error('boom')", want: `{"name":"Error","message":"boom"}`, wantCalls: 0},
		{name: "ReturnedTypeError", code: "return new TypeError('bad')", want: `{"name":"TypeError","message":"bad"}`, wantCalls: 0},
		{name: "NULInString", code: `return 'a\u0000b'`, want: `"a\u0000b"`, wantCalls: 0},
		{name: "SideEffectsThenUnencodable", code: "await tools.svc.write({}); const a = {}; a.a = a; return a", want: `null`, wantCalls: 1},
	})
}

// Item 5: isError is read before the shape check; unreadable results are errors.
func TestExecute_IsErrorAndUnreadableResults(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		result     string
		wantMsg    string
		wantStatus string
	}{
		{"BareIsError", `{"isError":true}`, "tool returned an error", "error"},
		{"IsErrorWithUnknownKey", `{"isError":true,"content":[{"type":"text","text":"denied"}],"extra":1}`, "denied", "error"},
		{"IsErrorStructuredOnly", `{"isError":true,"structuredContent":{"reason":"quota"}}`, `{"reason":"quota"}`, "error"},
		{"IsErrorImageOnly", `{"isError":true,"content":[{"type":"image","data":"AA"}]}`, "tool returned an error", "error"},
		{"Unreadable", `this is not json`, "unreadable", "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			caller := func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(tt.result), nil
			}
			res := runScript(t, "try { await tools.svc.read({}); return 'resolved' } catch (e) { return 'err:' + e.message }", caller)
			if res.Error != "" {
				t.Fatalf("result.Error = %q", res.Error)
			}
			var got string
			if err := json.Unmarshal(res.Result, &got); err != nil || !strings.Contains(got, tt.wantMsg) {
				t.Errorf("Result = %s, want a message containing %q", res.Result, tt.wantMsg)
			}
			if len(res.ToolCalls) != 1 || res.ToolCalls[0].Status != tt.wantStatus {
				t.Errorf("ToolCalls = %+v, want status %q", res.ToolCalls, tt.wantStatus)
			}
		})
	}
}

// Only an expired context deadline classifies a run.
func TestKindFromContext(t *testing.T) {
	t.Parallel()
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	canceled, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if got := mcp.KindFromContext(expired); got != mcp.ErrorKindTimeout {
		t.Errorf("expired deadline: kind = %q, want timeout", got)
	}
	for name, ctx := range map[string]context.Context{"background": context.Background(), "canceled": canceled} {
		if got := mcp.KindFromContext(ctx); got != mcp.ErrorKindNone {
			t.Errorf("%s: kind = %q, want none", name, got)
		}
	}
}

// Script-thrown errors that look like engine errors are plain failures.
func TestExecute_ScriptThrownEngineLookalikesAreNotClassified(t *testing.T) {
	t.Parallel()
	for _, code := range []string{
		"class InternalError extends Error {}; throw new InternalError('interrupted')",
		"class InternalError extends Error {}; throw new InternalError('out of memory')",
		"throw new RangeError('Maximum call stack size exceeded')",
		"throw new Error('timeout')",
		"throw new Error('runtime panic: oom')",
	} {
		res := runScript(t, code, nil)
		if res.Error == "" || res.ErrorKind != mcp.ErrorKindNone {
			t.Errorf("%q: Error = %q, kind = %q, want a plain failure", code, res.Error, res.ErrorKind)
		}
	}
}

// Item 9: only parsed source locations are rewritten.
func TestExecute_ErrorLocations(t *testing.T) {
	t.Parallel()
	frame := regexp.MustCompile(`code_mode\.js:(\d+)`)

	t.Run("MessageTextIsNotRewritten", func(t *testing.T) {
		t.Parallel()
		res := runScript(t, "const a = 1;\nthrow new Error('see\\n    at x (code_mode.js:99:7) for details')", nil)
		if !strings.Contains(res.Error, "at x (code_mode.js:99:7) for details") {
			t.Errorf("result.Error = %q, want the message kept verbatim", res.Error)
		}
		if !strings.Contains(res.Error, "(code_mode.js:2)") {
			t.Errorf("result.Error = %q, want the frame at script line 2 without a column", res.Error)
		}
	})

	t.Run("OnlyFramesOfTheRunsOwnFileAreRebased", func(t *testing.T) {
		t.Parallel()
		msg := "Error: first\n    at fake (code_mode.js:50:1)\n    at fake2 (code_mode_abc.js:50:1)\n    at real (code_mode_tok.js:30:5)\n    at <eval> (code_mode_tok.js:3:1)\n"
		got := mcp.RelocateScriptLines(msg, "code_mode_tok.js", 20, 0)
		want := "Error: first\n    at fake (code_mode.js:50:1)\n    at fake2 (code_mode_abc.js:50:1)\n    at real (code_mode.js:10)\n    at <eval> (code_mode.js:internal)\n"
		if got != want {
			t.Errorf("relocated = %q, want %q", got, want)
		}
	})

	t.Run("PreambleFramesAreInternal", func(t *testing.T) {
		t.Parallel()
		caller := mockToolCallerWithError("svc/write", "disk full", nil)
		res := runScript(t, "await tools.svc.write({})", caller)
		if !strings.Contains(res.Error, "disk full") || !strings.Contains(res.Error, "code_mode.js:internal") {
			t.Errorf("result.Error = %q, want the message and an internal preamble frame", res.Error)
		}
	})

	t.Run("WrappedFramesStayInsideTheScript", func(t *testing.T) {
		t.Parallel()
		wrapped := runScript(t, "const a = 1;\nreturn null.x", nil)
		m := frame.FindStringSubmatch(wrapped.Error)
		if m == nil || m[1] != "1" {
			t.Fatalf("result.Error = %q, want the script frame at a script line (the engine reports the start of the function)", wrapped.Error)
		}
		if !strings.Contains(wrapped.Error, "code_mode.js:internal") {
			t.Errorf("result.Error = %q, want the closing wrapper frame reported as internal", wrapped.Error)
		}
	})
}

// Item 3: a failed run reports logs and tool calls to the model.
func TestExecuteCodeTool_FailedRunReportsLogsAndCalls(t *testing.T) {
	t.Parallel()
	deps := defaultDeps()
	deps.ExecuteCode = func(context.Context, string, []string) (*mcp.ExecuteResult, error) {
		return &mcp.ExecuteResult{
			Error:     "Error: boom",
			Logs:      []mcp.ConsoleLog{{Level: "log", Msg: "before"}},
			ToolCalls: []mcp.ToolCallLog{{Server: "svc", Tool: "write", Status: "success"}},
		}, nil
	}
	s := buildCodeModeServer(deps)
	tr := callTool(t, s, context.Background(), "execute_code", map[string]any{"code": "x"})
	if !tr.IsError {
		t.Fatal("a failed run must be an error result")
	}
	var out struct {
		Error     string            `json:"error"`
		Logs      []mcp.ConsoleLog  `json:"logs"`
		ToolCalls []mcp.ToolCallLog `json:"tool_calls"`
	}
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &out); err != nil {
		t.Fatalf("error text is not the run report: %v\n%s", err, tr.Content[0].Text)
	}
	if out.Error != "Error: boom" || len(out.Logs) != 1 || len(out.ToolCalls) != 1 || out.ToolCalls[0].Tool != "write" {
		t.Errorf("report = %+v, want error, logs and tool calls", out)
	}
}

// N1: results of every size survive the trip out of the engine.
func TestExecute_ResultSizeSweep(t *testing.T) {
	t.Parallel()
	pool, err := mcp.NewRuntimePool(4, 32, 10*time.Second)
	if err != nil {
		t.Fatalf("NewRuntimePool: %v", err)
	}
	t.Cleanup(pool.Close)
	exec := mcp.NewExecutor(pool)

	sizes := []int{1, 2, 3, 6, 7, 8, 9, 15, 16, 17, 31, 32, 33, 64, 100, 127, 128, 129, 255, 256, 257, 511, 512, 513, 1000, 1023, 1024, 1025, 2000}
	type kind struct {
		name string
		expr func(n int) (js string, want string)
	}
	kinds := []kind{
		{"String", func(n int) (string, string) {
			return fmt.Sprintf("'x'.repeat(%d)", n), `"` + strings.Repeat("x", n) + `"`
		}},
		{"ObjectWithLongValue", func(n int) (string, string) {
			return fmt.Sprintf("({a: 'x'.repeat(%d)})", n), `{"a":"` + strings.Repeat("x", n) + `"}`
		}},
		{"ArrayOfNumbers", func(n int) (string, string) {
			parts := make([]string, n)
			for i := range parts {
				parts[i] = fmt.Sprint(i)
			}
			return fmt.Sprintf("Array.from({length: %d}, (_, i) => i)", n), "[" + strings.Join(parts, ",") + "]"
		}},
		{"ArrayOfEmptyObjects", func(n int) (string, string) {
			if n > 64 {
				n = 64
			}
			return fmt.Sprintf("Array.from({length: %d}, () => ({}))", n), "[" + strings.TrimSuffix(strings.Repeat("{},", n), ",") + "]"
		}},
	}
	for _, k := range kinds {
		for _, n := range sizes {
			for _, withCall := range []bool{false, true} {
				for _, wrapped := range []bool{false, true} {
					js, want := k.expr(n)
					pre := ""
					if withCall {
						pre = "await tools.svc.read({});\n"
					}
					code := pre + js
					if wrapped {
						code = pre + "return " + js
					}
					name := fmt.Sprintf("%s/%d/call=%t/wrapped=%t", k.name, n, withCall, wrapped)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						var calls atomic.Int64
						res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
							Code: code, ServerTools: map[string][]mcp.Tool{"svc": {{Name: "read"}}}, CallTool: countingCaller(&calls),
						})
						if err != nil || res.Error != "" {
							t.Fatalf("Execute: %v / %q", err, res.Error)
						}
						if string(res.Result) != want {
							got := string(res.Result)
							if len(got) > 80 {
								got = got[:80] + "..."
							}
							t.Fatalf("Result differs from the value the script produced (got %s, %d bytes, want %d bytes)", got, len(res.Result), len(want))
						}
						if len(res.Logs) != 0 {
							t.Errorf("logs = %+v, want none", res.Logs)
						}
					})
				}
			}
		}
	}
}

// N1: console output survives the trip out of the engine too.
func TestExecute_LargeLogsSurvive(t *testing.T) {
	t.Parallel()
	for _, n := range []int{10, 255, 256, 1000, 5000} {
		res := runScript(t, fmt.Sprintf("console.log('x'.repeat(%d)); console.warn('w')", n), nil)
		if res.Error != "" || len(res.Logs) != 2 || res.Logs[0].Msg != strings.Repeat("x", n) || res.Logs[1].Level != "warn" {
			t.Errorf("n=%d: Error = %q, logs = %d entries", n, res.Error, len(res.Logs))
		}
	}
}

// N1: a script that replaces JSON.stringify or String cannot change how its
// result or its logs are read.
func TestExecute_ReplacedGlobalsDoNotChangeHowResultsAreRead(t *testing.T) {
	t.Parallel()
	res := runScript(t, "JSON.stringify = () => '\"hijacked\"'; String = () => 'hijacked'; console.log('real'); return {a: [1, 2]}", nil)
	if res.Error != "" || string(res.Result) != `{"a":[1,2]}` {
		t.Errorf("Result = %s, Error = %q", res.Result, res.Error)
	}
	if len(res.Logs) != 1 || res.Logs[0].Msg != "real" {
		t.Errorf("logs = %+v, want the real message", res.Logs)
	}
	res = runScript(t, "JSON.stringify = () => { throw new Error('x') }; return await tools.svc.read({ a: 1 })", countingCaller(new(atomic.Int64)))
	if res.Error != "" || string(res.Result) != `"done"` {
		t.Errorf("tool call after replacing JSON.stringify: Result = %s, Error = %q", res.Result, res.Error)
	}
}

// N2: a completion value that never settles does not hang the run.
func TestExecute_NeverSettlingCompletionDoesNotHang(t *testing.T) {
	t.Parallel()
	for _, code := range []string{
		"new Promise(() => {})",
		"({ then() {} })",
		"async function main() { await new Promise(() => {}) }\nPromise.race([new Promise(() => {})])",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		done := make(chan *mcp.ExecuteResult, 1)
		go func() {
			res, err := newTestExecutor(t).Execute(ctx, mcp.ExecuteParams{Code: code})
			if err != nil {
				res = &mcp.ExecuteResult{Error: err.Error()}
			}
			done <- res
		}()
		select {
		case res := <-done:
			if !strings.Contains(res.Error, "never settles") {
				t.Errorf("%q: Error = %q, want the never-settles report", code, res.Error)
			}
		case <-ctx.Done():
			t.Fatalf("%q: the run did not finish before its deadline", code)
		}
		cancel()
	}
}

// N3: the encoding fallback never leaks a Go stack trace and never calls
// String() on an object.
func TestExecute_EncodingFallbackIsClean(t *testing.T) {
	t.Parallel()
	for _, code := range []string{
		"const a = []; a.push(a); return a",
		"const a = {}; a.self = a; return [a, a]",
		"return { get boom() { throw new Error('getter') } }",
		"return new Proxy({}, { ownKeys() { throw new Error('proxy') } })",
		"return Object.create(null)",
		"return [10n]",
	} {
		res := runScript(t, code, nil)
		if strings.Contains(res.Error, "goroutine") || strings.Contains(res.Error, ".go:") || strings.Contains(res.Error, "runtime panic") {
			t.Errorf("%q: Error = %q leaks Go internals", code, res.Error)
		}
		if res.Error != "" {
			t.Errorf("%q: the run failed after its work was done: %q", code, res.Error)
		}
		if !json.Valid(res.Result) {
			t.Errorf("%q: Result = %s is not JSON", code, res.Result)
		}
	}
}

// Tools whose names collide with JS protocol or prototype members are reached
// with tools.call; property access never dispatches them.
func TestExecute_CollidingToolNamesUseToolsCall(t *testing.T) {
	t.Parallel()
	names := []mcp.Tool{{Name: "then"}, {Name: "toString"}, {Name: "valueOf"}, {Name: "toJSON"}, {Name: "constructor"}, {Name: "__proto__"}, {Name: "hasOwnProperty"}, {Name: "plain"}}
	run := func(code string) (*mcp.ExecuteResult, int64) {
		var n atomic.Int64
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		done := make(chan *mcp.ExecuteResult, 1)
		go func() {
			res, err := newTestExecutor(t).Execute(ctx, mcp.ExecuteParams{Code: code, ServerTools: map[string][]mcp.Tool{"svc": names}, CallTool: countingCaller(&n)})
			if err != nil {
				res = &mcp.ExecuteResult{Error: err.Error()}
			}
			done <- res
		}()
		select {
		case res := <-done:
			return res, n.Load()
		case <-ctx.Done():
			t.Fatalf("%q: hung", code)
			return nil, 0
		}
	}

	for _, code := range []string{
		"await tools.svc; return 1",
		"await tools; return 1",
		"String(tools.svc); String(tools); return 1",
		"`${tools.svc}`; return 1",
		"console.log(tools.svc, tools); return 1",
		"JSON.stringify(tools.svc); JSON.stringify(tools); return 1",
		"tools.svc.toString(); tools.svc.valueOf(); tools.svc.hasOwnProperty('x'); tools.svc.constructor; tools.svc.__proto__; return 1",
		"return [typeof tools.svc.then, typeof tools.svc.toJSON]",
	} {
		res, calls := run(code)
		if res.Error != "" || calls != 0 {
			t.Errorf("%q: Error = %q, tool calls = %d, want a clean run with none", code, res.Error, calls)
		}
	}

	for _, name := range []string{"then", "toString", "valueOf", "toJSON", "constructor", "__proto__", "hasOwnProperty", "plain"} {
		res, calls := run(fmt.Sprintf("return await tools.call('svc', %q, {a: 1})", name))
		if res.Error != "" || string(res.Result) != `"done"` || calls != 1 {
			t.Errorf("tools.call(%s): Result = %s, Error = %q, calls = %d", name, res.Result, res.Error, calls)
		}
	}
	for _, code := range []string{
		"return await tools.call('nope', 'plain', {})",
		"return await tools.call('svc', 'missing', {})",
	} {
		res, calls := run("try { " + code + " } catch (e) { return 'err:' + e.message }")
		if res.Error != "" || !strings.HasPrefix(string(res.Result), `"err:unknown tool`) || calls != 0 {
			t.Errorf("%q: Result = %s, Error = %q, calls = %d, want an unknown-tool rejection", code, res.Result, res.Error, calls)
		}
	}
}

// Rejection text: no "undefined" when there is no stack, NUL-safe, and a
// throwing stack getter still reports the rejection.
func TestExecute_RejectionText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, code, want, notWant string
	}{
		{"NoStack", "const e = new Error('plain'); delete e.stack; Object.defineProperty(e, 'stack', {value: undefined}); Promise.reject(e)", "Error: plain", "undefined"},
		{"ThrowingStackGetter", "const e = new Error('getter'); Object.defineProperty(e, 'stack', {get() { throw new Error('boom') }}); Promise.reject(e)", "Error: getter", ""},
		{"NULInMessage", `Promise.reject(new Error('a\u0000b'))`, "a\x00b", ""},
		{"StringRejection", "Promise.reject('just text')", "just text", ""},
		{"OpaqueRejection", "Promise.reject({})", "rejected promise", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := runScript(t, tt.code, nil)
			if res.Error == "" {
				t.Fatalf("the rejection was reported as a success: Result = %s", res.Result)
			}
			if !strings.Contains(res.Error, tt.want) {
				t.Errorf("Error = %q, want it to contain %q", res.Error, tt.want)
			}
			if tt.notWant != "" && strings.Contains(res.Error, tt.notWant) {
				t.Errorf("Error = %q must not contain %q", res.Error, tt.notWant)
			}
		})
	}
}

// N9: Errors resolved from a promise or nested in a result are reduced to {name, message}.
func TestExecute_ErrorsInResultsAreReduced(t *testing.T) {
	t.Parallel()
	runCases(t, []scriptCase{
		{name: "ResolvedPromiseOfError", code: "Promise.resolve(new TypeError('x'))", want: `{"name":"TypeError","message":"x"}`, wantCalls: 0},
		{name: "ErrorInArray", code: "return [new Error('a'), 1]", want: `[{"name":"Error","message":"a"},1]`, wantCalls: 0},
		{name: "ErrorInObject", code: "return { err: new RangeError('b') }", want: `{"err":{"name":"RangeError","message":"b"}}`, wantCalls: 0},
		{name: "AsyncMainReturningError", code: "async function main() { return new Error('c') }\nmain()", want: `{"name":"Error","message":"c"}`, wantCalls: 0},
	})
}

// N10: the container pass-through check sees the whole string, NUL included.
func TestExecute_ContainerStringWithNULIsAString(t *testing.T) {
	t.Parallel()
	runCases(t, []scriptCase{
		{name: "ObjectThenNUL", code: `return '{"a":1}\u0000junk'`, want: `"{\"a\":1}\u0000junk"`, wantCalls: 0},
		{name: "ArrayThenNUL", code: `return '[1]\u0000'`, want: `"[1]\u0000"`, wantCalls: 0},
		{name: "PlainContainerString", code: `return '[1, 2]'`, want: `[1, 2]`, wantCalls: 0},
	})
}

// N7: isError is decoded on its own, whatever else is malformed.
func TestExecute_IsErrorSurvivesMalformedContent(t *testing.T) {
	t.Parallel()
	for _, result := range []string{
		`{"isError":true,"content":"oops"}`,
		`{"isError":true,"content":[{"type":"text","text":5}]}`,
		`{"isError":true,"content":{"a":1},"structuredContent":3}`,
	} {
		caller := func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(result), nil
		}
		res := runScript(t, "try { await tools.svc.read({}); return 'resolved' } catch (e) { return 'err:' + e.message }", caller)
		if res.Error != "" || !strings.HasPrefix(string(res.Result), `"err:`) {
			t.Errorf("%s: Result = %s, Error = %q, want a rejection", result, res.Result, res.Error)
		}
		if len(res.ToolCalls) != 1 || res.ToolCalls[0].Status != "error" {
			t.Errorf("%s: ToolCalls = %+v, want status error", result, res.ToolCalls)
		}
	}
}
