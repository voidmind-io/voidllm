package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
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
		{name: "Cyclic", code: "const a = {}; a.a = a; return a", want: `"[object Object]"`, wantCalls: 0, wantLog: "could not be encoded"},
		{name: "ToJSONUndefined", code: "return { toJSON() {} }", want: `"[object Object]"`, wantCalls: 0, wantLog: "could not be encoded"},
		{name: "BoxedString", code: "return new String('boxed')", want: `"boxed"`, wantCalls: 0},
		{name: "PlainBigInt", code: "10n", want: `"10"`, wantCalls: 0, wantLog: "could not be encoded"},
		{name: "ReturnedError", code: "return new Error('boom')", want: `{"name":"Error","message":"boom"}`, wantCalls: 0},
		{name: "ReturnedTypeError", code: "return new TypeError('bad')", want: `{"name":"TypeError","message":"bad"}`, wantCalls: 0},
		{name: "NULInString", code: `return 'a\u0000b'`, want: `"a\u0000b"`, wantCalls: 0},
		{name: "SideEffectsThenUnencodable", code: "await tools.svc.write({}); const a = {}; a.a = a; return a", want: `"[object Object]"`, wantCalls: 1},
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

// Item 7: runtime limits are classified from the engine's own error name.
func TestClassifyRuntimeError(t *testing.T) {
	t.Parallel()
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want mcp.ErrorKind
	}{
		{"Interrupted", context.Background(), errors.New("InternalError: interrupted\n    at code_mode.js:3:1"), mcp.ErrorKindTimeout},
		{"OutOfMemory", context.Background(), errors.New("InternalError: out of memory"), mcp.ErrorKindOOM},
		{"DeadlineExceeded", expired, errors.New("anything"), mcp.ErrorKindTimeout},
		{"ScriptWordsTimeout", context.Background(), errors.New("Error: timeout\n    at code_mode.js:3:1"), mcp.ErrorKindNone},
		{"ScriptWordsInterrupted", context.Background(), errors.New("Error: interrupted"), mcp.ErrorKindNone},
		{"ScriptWordsOOM", context.Background(), errors.New("Error: out of memory"), mcp.ErrorKindNone},
		{"MentionedInStack", context.Background(), errors.New("Error: x\n    at fn (out of memory interrupted)"), mcp.ErrorKindNone},
	}
	for _, tt := range tests {
		if got := mcp.ClassifyRuntimeError(tt.ctx, tt.err); got != tt.want {
			t.Errorf("%s: kind = %q, want %q", tt.name, got, tt.want)
		}
	}

	for _, msg := range []string{"timeout", "interrupted", "out of memory", "stack overflow"} {
		res := runScript(t, fmt.Sprintf("throw new Error(%q)", msg), nil)
		if res.Error == "" || res.ErrorKind != mcp.ErrorKindNone {
			t.Errorf("script throwing %q: Error = %q, kind = %q, want a plain failure", msg, res.Error, res.ErrorKind)
		}
	}
}

// Item 9: only parsed source locations are rewritten.
func TestExecute_ErrorLocations(t *testing.T) {
	t.Parallel()
	frame := regexp.MustCompile(`code_mode\.js:(\d+)(?::(\d+))?`)

	t.Run("MessageTextIsNotRewritten", func(t *testing.T) {
		t.Parallel()
		res := runScript(t, "const a = 1;\nthrow new Error('see code_mode.js:99:7 for details')", nil)
		if !strings.Contains(res.Error, "Error: see code_mode.js:99:7 for details") {
			t.Errorf("result.Error = %q, want the message kept verbatim", res.Error)
		}
		if !strings.Contains(res.Error, "code_mode.js:2:") {
			t.Errorf("result.Error = %q, want the frame at script line 2", res.Error)
		}
	})

	t.Run("PreambleFramesAreInternal", func(t *testing.T) {
		t.Parallel()
		caller := mockToolCallerWithError("svc/write", "disk full", nil)
		res := runScript(t, "await tools.svc.write({})", caller)
		if !strings.Contains(res.Error, "disk full") || !strings.Contains(res.Error, "code_mode.js:internal") {
			t.Errorf("result.Error = %q, want the message and an internal preamble frame", res.Error)
		}
		if strings.Contains(res.Error, "code_mode.js:1:") {
			t.Errorf("result.Error = %q: a preamble frame was rebased onto the script", res.Error)
		}
	})

	t.Run("WrappedFramesStayInsideTheScript", func(t *testing.T) {
		t.Parallel()
		wrapped := runScript(t, "const a = 1;\nreturn null.x", nil)
		m := frame.FindStringSubmatch(wrapped.Error)
		if m == nil || m[1] != "1" {
			t.Fatalf("result.Error = %q, want the script frame at a script line (the engine reports the start of the function)", wrapped.Error)
		}
		if strings.Contains(wrapped.Error, "code_mode.js:2:1)\n    at <eval>") || !strings.Contains(wrapped.Error, "code_mode.js:internal") {
			t.Errorf("result.Error = %q, want the executor's closing wrapper frame reported as internal", wrapped.Error)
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
