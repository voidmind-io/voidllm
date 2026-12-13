package mcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

// newTestPool creates a small RuntimePool suitable for unit tests.
// Pool size 2, 32 MB memory limit, 5 s timeout.
func newTestPool(t *testing.T) *mcp.RuntimePool {
	t.Helper()
	pool, err := mcp.NewRuntimePool(2, 32, 5*time.Second)
	if err != nil {
		t.Fatalf("NewRuntimePool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// newTestExecutor creates an Executor backed by a fresh test pool.
func newTestExecutor(t *testing.T) *mcp.Executor {
	t.Helper()
	return mcp.NewExecutor(newTestPool(t))
}

// mockToolCaller builds a ToolCaller that returns pre-configured responses.
// key format: "serverAlias/toolName".
func mockToolCaller(results map[string]json.RawMessage) mcp.ToolCaller {
	return func(_ context.Context, server, tool string, _ json.RawMessage) (json.RawMessage, error) {
		key := server + "/" + tool
		if r, ok := results[key]; ok {
			return r, nil
		}
		return nil, fmt.Errorf("unknown tool: %s", key)
	}
}

// mockToolCallerWithError builds a ToolCaller that always returns an error for
// the specified key and succeeds for all others.
func mockToolCallerWithError(errorKey string, errMsg string, results map[string]json.RawMessage) mcp.ToolCaller {
	return func(_ context.Context, server, tool string, _ json.RawMessage) (json.RawMessage, error) {
		key := server + "/" + tool
		if key == errorKey {
			return nil, fmt.Errorf("%s", errMsg)
		}
		if r, ok := results[key]; ok {
			return r, nil
		}
		return nil, fmt.Errorf("unknown tool: %s", key)
	}
}

// ---- Execute with no tools ---------------------------------------------------

func TestExecute_NoTools(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	tests := []struct {
		name       string
		code       string
		wantResult string
	}{
		{
			name:       "return number",
			code:       `42`,
			wantResult: `42`,
		},
		{
			name:       "return string",
			code:       `"hello"`,
			wantResult: `"hello"`,
		},
		{
			name:       "arithmetic expression",
			code:       `2 + 2`,
			wantResult: `4`,
		},
		{
			name:       "return object via JSON.stringify",
			code:       `JSON.stringify({a: 1, b: "two"})`,
			wantResult: `{"a":1,"b":"two"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
				Code:        tc.code,
				ServerTools: map[string][]mcp.Tool{},
			})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if res.Error != "" {
				t.Fatalf("Execute() result.Error = %q", res.Error)
			}
			if string(res.Result) != tc.wantResult {
				t.Errorf("Result = %s, want %s", res.Result, tc.wantResult)
			}
			if len(res.ToolCalls) != 0 {
				t.Errorf("ToolCalls = %v, want empty slice", res.ToolCalls)
			}
		})
	}
}

// ---- Execute with sync tool call --------------------------------------------

func TestExecute_WithSyncToolCall(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	caller := mockToolCaller(map[string]json.RawMessage{
		"myserver/get_weather": json.RawMessage(`{"temp":22,"unit":"celsius"}`),
	})

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				const result = await tools.myserver.get_weather({city: "Berlin"});
				return JSON.stringify(result);
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"myserver": {
				{Name: "get_weather", Description: "Get weather for a city"},
			},
		},
		CallTool: caller,
	})

	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Error != "" {
		t.Fatalf("Execute() result.Error = %q", res.Error)
	}

	// Result should contain the weather data.
	if !strings.Contains(string(res.Result), "22") {
		t.Errorf("Result = %s, want it to contain temperature 22", res.Result)
	}

	// Exactly one tool call log.
	if len(res.ToolCalls) != 1 {
		t.Fatalf("ToolCalls len = %d, want 1", len(res.ToolCalls))
	}
	log := res.ToolCalls[0]
	if log.Server != "myserver" {
		t.Errorf("ToolCallLog.Server = %q, want %q", log.Server, "myserver")
	}
	if log.Tool != "get_weather" {
		t.Errorf("ToolCallLog.Tool = %q, want %q", log.Tool, "get_weather")
	}
	if log.Status != "success" {
		t.Errorf("ToolCallLog.Status = %q, want %q", log.Status, "success")
	}
}

// ---- Execute with multiple tool calls ----------------------------------------

func TestExecute_MultipleToolCalls(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	caller := mockToolCaller(map[string]json.RawMessage{
		"srv/tool_a": json.RawMessage(`{"val":"a"}`),
		"srv/tool_b": json.RawMessage(`{"val":"b"}`),
		"srv/tool_c": json.RawMessage(`{"val":"c"}`),
	})

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				const a = await tools.srv.tool_a({});
				const b = await tools.srv.tool_b({});
				const c = await tools.srv.tool_c({});
				return JSON.stringify([a, b, c]);
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"srv": {
				{Name: "tool_a"},
				{Name: "tool_b"},
				{Name: "tool_c"},
			},
		},
		CallTool: caller,
	})

	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Error != "" {
		t.Fatalf("Execute() result.Error = %q", res.Error)
	}
	if len(res.ToolCalls) != 3 {
		t.Fatalf("ToolCalls len = %d, want 3", len(res.ToolCalls))
	}

	// All calls must be logged as success.
	for i, log := range res.ToolCalls {
		if log.Status != "success" {
			t.Errorf("ToolCalls[%d].Status = %q, want %q", i, log.Status, "success")
		}
		if log.Server != "srv" {
			t.Errorf("ToolCalls[%d].Server = %q, want %q", i, log.Server, "srv")
		}
	}

	// All three tool names must appear in the logs.
	loggedTools := make(map[string]bool)
	for _, log := range res.ToolCalls {
		loggedTools[log.Tool] = true
	}
	for _, wantTool := range []string{"tool_a", "tool_b", "tool_c"} {
		if !loggedTools[wantTool] {
			t.Errorf("ToolCallLog missing entry for tool %q", wantTool)
		}
	}
}

// ---- Execute with tool error -------------------------------------------------

func TestExecute_ToolError(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	caller := mockToolCallerWithError("server/failing_tool", "upstream timeout", nil)

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				let caught = false;
				try {
					await tools.server.failing_tool({});
				} catch (e) {
					caught = true;
				}
				return JSON.stringify({caught: caught});
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"server": {
				{Name: "failing_tool"},
			},
		},
		CallTool: caller,
	})

	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	// The JS caught the error, so result.Error should be empty.
	if res.Error != "" {
		t.Fatalf("Execute() result.Error = %q, want empty (error was caught in JS)", res.Error)
	}

	// The result should indicate the error was caught.
	if !strings.Contains(string(res.Result), `"caught":true`) {
		t.Errorf("Result = %s, want it to contain caught:true", res.Result)
	}

	// Tool call log should show status=error.
	if len(res.ToolCalls) != 1 {
		t.Fatalf("ToolCalls len = %d, want 1", len(res.ToolCalls))
	}
	if res.ToolCalls[0].Status != "error" {
		t.Errorf("ToolCallLog.Status = %q, want %q", res.ToolCalls[0].Status, "error")
	}
}

// TestExecute_ToolErrorUncaught verifies that an unhandled tool rejection
// results in an execution error.
func TestExecute_ToolErrorUncaught(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	caller := mockToolCallerWithError("server/boom", "catastrophic failure", nil)

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				const r = await tools.server.boom({});
				return JSON.stringify(r);
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"server": {
				{Name: "boom"},
			},
		},
		CallTool: caller,
	})

	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Error == "" {
		t.Errorf("Execute() result.Error is empty, want an error for uncaught rejection")
	}

	if len(res.ToolCalls) != 1 {
		t.Fatalf("ToolCalls len = %d, want 1", len(res.ToolCalls))
	}
	if res.ToolCalls[0].Status != "error" {
		t.Errorf("ToolCallLog.Status = %q, want %q", res.ToolCalls[0].Status, "error")
	}
}

// ---- Execute with syntax error -----------------------------------------------

func TestExecute_SyntaxError(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	tests := []struct {
		name string
		code string
	}{
		{
			name: "unclosed brace",
			code: `function broken( { return 1; }`,
		},
		{
			name: "invalid token",
			code: `const x = @invalid;`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
				Code:        tc.code,
				ServerTools: map[string][]mcp.Tool{},
			})
			if err != nil {
				t.Fatalf("Execute() returned Go error = %v, want nil", err)
			}
			if res.Error == "" {
				t.Errorf("Execute() result.Error is empty, want syntax error message")
			}
		})
	}
}

// ---- Execute with context cancellation from pool exhaustion -----------------

// TestExecute_ContextCancelled verifies that a cancelled context propagates
// correctly through Acquire and returns a Go error (not a script error).
// Note: the QJS runtime does not interrupt running WASM code via
// MaxExecutionTime in the current build, so infinite loop tests are not
// feasible as unit tests. Instead we test the pool's context propagation.
func TestExecute_ContextCancelled(t *testing.T) {
	t.Parallel()

	// Create a pool of size 1 and drain it so Acquire blocks.
	pool, err := mcp.NewRuntimePool(1, 32, 5*time.Second)
	if err != nil {
		t.Fatalf("NewRuntimePool: %v", err)
	}
	t.Cleanup(pool.Close)

	exec := mcp.NewExecutor(pool)

	// Drain the pool by acquiring without releasing.
	rt, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire (drain): %v", err)
	}
	defer pool.Release(rt, true)

	// Execute with a cancelled context — should fail to acquire and return a
	// Go error (not a result).
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	_, goErr := exec.Execute(ctx, mcp.ExecuteParams{
		Code:        `1 + 1`,
		ServerTools: map[string][]mcp.Tool{},
	})
	if goErr == nil {
		t.Fatal("Execute() expected Go error from cancelled context, got nil")
	}
}

// ---- Execute result types ----------------------------------------------------

// TestExecute_ResultTypes verifies that various JavaScript value types are
// correctly round-tripped as JSON. All cases use JSON.stringify inside the
// script because the QJS WASM runtime's JS_JSONStringify helper is unreliable
// for bare primitive values (it may emit truncated or empty output). Using
// JSON.stringify in the script is the idiomatic way for LLM-generated code to
// return structured results from Code Mode anyway.
func TestExecute_ResultTypes(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	tests := []struct {
		name        string
		code        string
		wantContain string
	}{
		{
			name:        "string result via JSON.stringify",
			code:        `JSON.stringify("hello world")`,
			wantContain: "hello world",
		},
		{
			name:        "number result via JSON.stringify",
			code:        `JSON.stringify(3.14)`,
			wantContain: "3.14",
		},
		{
			name:        "integer result via JSON.stringify",
			code:        `JSON.stringify(99)`,
			wantContain: "99",
		},
		{
			name:        "object result via JSON.stringify",
			code:        `JSON.stringify({ key: "value", count: 7 })`,
			wantContain: "value",
		},
		{
			name:        "array result via JSON.stringify",
			code:        `JSON.stringify([1, 2, 3])`,
			wantContain: "1",
		},
		{
			name:        "boolean true via JSON.stringify",
			code:        `JSON.stringify(true)`,
			wantContain: "true",
		},
		{
			name:        "boolean false via JSON.stringify",
			code:        `JSON.stringify(false)`,
			wantContain: "false",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
				Code:        tc.code,
				ServerTools: map[string][]mcp.Tool{},
			})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if res.Error != "" {
				t.Fatalf("Execute() result.Error = %q", res.Error)
			}
			if !strings.Contains(string(res.Result), tc.wantContain) {
				t.Errorf("Result = %s, want it to contain %q", res.Result, tc.wantContain)
			}
			// Result must be valid JSON.
			if !json.Valid(res.Result) {
				t.Errorf("Result is not valid JSON: %s", res.Result)
			}
		})
	}
}

// ---- Execute with JSON.stringify result — no double encoding -----------------

func TestExecute_JSONStringifyResult_NoDoubleEncoding(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code:        `JSON.stringify({a: 1, b: "two", c: [3, 4]})`,
		ServerTools: map[string][]mcp.Tool{},
	})

	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Error != "" {
		t.Fatalf("Execute() result.Error = %q", res.Error)
	}

	// The result should be parseable as a JSON object directly — not a JSON
	// string wrapping another JSON string.
	var obj map[string]any
	if err := json.Unmarshal(res.Result, &obj); err != nil {
		t.Fatalf("Result is not a JSON object (possible double-encoding): %s — %v", res.Result, err)
	}
	if v, ok := obj["a"].(float64); !ok || v != 1 {
		t.Errorf("Result[\"a\"] = %v, want 1", obj["a"])
	}
	if v, ok := obj["b"].(string); !ok || v != "two" {
		t.Errorf("Result[\"b\"] = %v, want \"two\"", obj["b"])
	}
}

// ---- Preamble generation ------------------------------------------------------

func TestBuildToolsPreamble_Empty(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	// With an empty ServerTools map the preamble should declare an empty tools
	// object and not break script execution. Use JSON.stringify to produce a
	// stable JSON output (bare boolean/string values are unreliable in this WASM build).
	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code:        `typeof tools === "object"`,
		ServerTools: map[string][]mcp.Tool{},
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Error != "" {
		t.Fatalf("Execute() result.Error = %q", res.Error)
	}
	if string(res.Result) != "true" {
		t.Errorf("Result = %s, want 'true' (tools should be an object)", res.Result)
	}
}

func TestBuildToolsPreamble_ToolAccessible(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	caller := mockToolCaller(map[string]json.RawMessage{
		"my-server/my-tool": json.RawMessage(`{"ok":true}`),
	})

	// Alias and tool name with hyphens — these must be sanitized in the preamble.
	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				const r = await tools["my-server"]["my-tool"]({});
				return JSON.stringify(r);
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"my-server": {
				{Name: "my-tool"},
			},
		},
		CallTool: caller,
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Error != "" {
		t.Fatalf("Execute() result.Error = %q", res.Error)
	}
	if !strings.Contains(string(res.Result), "true") {
		t.Errorf("Result = %s, want it to contain 'true'", res.Result)
	}
}

func TestBuildToolsPreamble_ColonDotInNames(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	caller := mockToolCaller(map[string]json.RawMessage{
		"api.v1:server/get.data": json.RawMessage(`{"data":"found"}`),
	})

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				const r = await tools["api.v1:server"]["get.data"]({});
				return JSON.stringify(r);
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"api.v1:server": {
				{Name: "get.data"},
			},
		},
		CallTool: caller,
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Error != "" {
		t.Fatalf("Execute() result.Error = %q", res.Error)
	}
	if !strings.Contains(string(res.Result), "found") {
		t.Errorf("Result = %s, want it to contain 'found'", res.Result)
	}
}

// ---- sanitizeIdentifier ------------------------------------------------------

func TestSanitizeIdentifier(t *testing.T) {
	t.Parallel()

	tests := []struct {
		input string
		want  string
	}{
		{"simple", "simple"},
		{"CamelCase", "CamelCase"},
		{"with-hyphen", "with_hyphen"},
		{"with.dot", "with_dot"},
		{"with:colon", "with_colon"},
		{"with space", "with_space"},
		{"123starts_with_digit", "123starts_with_digit"},
		{"under_score", "under_score"},
		{"MixedChars-123.abc:def", "MixedChars_123_abc_def"},
	}

	// sanitizeIdentifier is unexported, so we test its observable behavior via
	// the preamble generation: the __tool_ function name uses sanitized identifiers
	// and must be callable from the injected JS wrapper.
	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			t.Parallel()

			exec := newTestExecutor(t)
			caller := mockToolCaller(map[string]json.RawMessage{
				tc.input + "/probe": json.RawMessage(`{"sanitized":true}`),
			})

			res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
				Code: fmt.Sprintf(`
					async function main() {
						const r = await tools[%q].probe({});
						return JSON.stringify(r);
					}
					await main();
				`, tc.input),
				ServerTools: map[string][]mcp.Tool{
					tc.input: {{Name: "probe"}},
				},
				CallTool: caller,
			})
			if err != nil {
				t.Fatalf("Execute(%q) error = %v", tc.input, err)
			}
			if res.Error != "" {
				t.Fatalf("Execute(%q) result.Error = %q", tc.input, res.Error)
			}
			if !strings.Contains(string(res.Result), "true") {
				t.Errorf("Execute(%q) result = %s, want to contain 'true'", tc.input, res.Result)
			}
		})
	}
}

// ---- needsQuoting ------------------------------------------------------------

func TestNeedsQuoting(t *testing.T) {
	t.Parallel()

	// needsQuoting is unexported. We test its effect through the preamble: when a
	// server alias or tool name starts with a digit or contains special chars, the
	// generated JS must still be syntactically valid and produce a tools object
	// whose properties are accessible with bracket notation.
	tests := []struct {
		name      string
		alias     string
		toolName  string
		accessKey string // JS expression to access the tool, e.g. `tools["1bad"].t`
	}{
		{
			name:      "alias starts with digit",
			alias:     "1invalid",
			toolName:  "t",
			accessKey: `tools["1invalid"].t`,
		},
		{
			name:      "tool name starts with digit",
			alias:     "srv",
			toolName:  "2tool",
			accessKey: `tools.srv["2tool"]`,
		},
		{
			name:      "empty alias",
			alias:     "",
			toolName:  "tool",
			accessKey: `tools[""].tool`,
		},
		{
			name:      "alias with special chars",
			alias:     "a-b.c",
			toolName:  "valid",
			accessKey: `tools["a-b.c"].valid`,
		},
		{
			name:      "both valid bare identifiers",
			alias:     "myserver",
			toolName:  "mytool",
			accessKey: `tools.myserver.mytool`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			exec := newTestExecutor(t)
			caller := mockToolCaller(map[string]json.RawMessage{
				tc.alias + "/" + tc.toolName: json.RawMessage(`{"ok":true}`),
			})

			code := fmt.Sprintf(`
				async function main() {
					const fn = %s;
					return typeof fn === "function";
				}
				await main();
			`, tc.accessKey)

			res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
				Code: code,
				ServerTools: map[string][]mcp.Tool{
					tc.alias: {{Name: tc.toolName}},
				},
				CallTool: caller,
			})
			if err != nil {
				t.Fatalf("Execute(%q) error = %v", tc.name, err)
			}
			if res.Error != "" {
				// A syntax error here means quoting logic produced invalid JS.
				t.Fatalf("Execute(%q) result.Error = %q (preamble produced invalid JS)", tc.name, res.Error)
			}
			if string(res.Result) != `true` {
				t.Errorf("Execute(%q) result = %s, want true (tool should be a function)", tc.name, res.Result)
			}
		})
	}
}

// ---- Similar tool names are independently callable --------------------------

func TestExecute_SimilarToolNamesDistinct(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	// With the Proxy pattern, "tool-a" and "tool.a" are distinct keys in the
	// dispatch map. Both must be independently callable.
	caller := mockToolCaller(map[string]json.RawMessage{
		"srv/tool-a": json.RawMessage(`{"source":"hyphen"}`),
		"srv/tool.a": json.RawMessage(`{"source":"dot"}`),
	})

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				const a = await tools.srv["tool-a"]({});
				const b = await tools.srv["tool.a"]({});
				return JSON.stringify({a: a.source, b: b.source});
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"srv": {
				{Name: "tool-a"},
				{Name: "tool.a"},
			},
		},
		CallTool: caller,
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Error != "" {
		t.Fatalf("unexpected error: %s", res.Error)
	}
	if len(res.ToolCalls) != 2 {
		t.Errorf("ToolCalls = %d, want 2", len(res.ToolCalls))
	}
	// Verify both tools returned their distinct results
	if !strings.Contains(string(res.Result), "hyphen") || !strings.Contains(string(res.Result), "dot") {
		t.Errorf("result = %s, want both hyphen and dot sources", res.Result)
	}
}

// ---- Empty code --------------------------------------------------------------

func TestExecute_EmptyCode(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code:        "",
		ServerTools: map[string][]mcp.Tool{},
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	// Empty code should not panic; result may be nil/undefined which is OK.
	_ = res
}

// ---- Nil CallTool ------------------------------------------------------------

func TestExecute_NilCallTool(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				try {
					const r = await tools.server.some_tool({});
					return JSON.stringify(r);
				} catch (e) {
					return JSON.stringify({error_caught: true});
				}
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"server": {
				{Name: "some_tool"},
			},
		},
		CallTool: nil, // deliberately nil
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	// The tool call must not crash; it should either return an error result
	// or the JS catch block should handle it.
	_ = res
	// If tool call logs exist, the status should be "error".
	for _, log := range res.ToolCalls {
		if log.Status != "error" {
			t.Errorf("ToolCallLog.Status = %q, want %q when CallTool is nil", log.Status, "error")
		}
	}
}

// ---- MaxToolCalls enforcement ------------------------------------------------

func TestExecute_MaxToolCallsEnforced(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)
	caller := mockToolCaller(map[string]json.RawMessage{
		"srv/tool": json.RawMessage(`{"ok":true}`),
	})

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				let completed = 0;
				for (let i = 0; i < 10; i++) {
					await tools.srv.tool({});
					completed++;
				}
				return JSON.stringify({completed: completed});
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"srv": {{Name: "tool"}},
		},
		CallTool:     caller,
		MaxToolCalls: 3,
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	// The 4th tool call should be rejected, causing an unhandled promise
	// rejection that surfaces as either res.Error or stops execution early.
	// The key assertion: no more than MaxToolCalls successful calls were made.
	successCount := 0
	for _, log := range res.ToolCalls {
		if log.Status == "success" {
			successCount++
		}
	}
	if successCount > 3 {
		t.Errorf("successful tool calls = %d, want <= 3 (MaxToolCalls)", successCount)
	}
}

// ---- Concurrent executions ---------------------------------------------------

func TestExecute_Concurrent(t *testing.T) {
	t.Parallel()

	// Larger pool so concurrent goroutines don't block each other.
	pool, err := mcp.NewRuntimePool(4, 32, 5*time.Second)
	if err != nil {
		t.Fatalf("NewRuntimePool: %v", err)
	}
	t.Cleanup(pool.Close)

	exec := mcp.NewExecutor(pool)

	const goroutines = 8
	var wg sync.WaitGroup
	wg.Add(goroutines)

	errs := make([]error, goroutines)

	for i := range goroutines {
		go func(idx int) {
			defer wg.Done()
			res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
				Code:        fmt.Sprintf(`%d * 2`, idx),
				ServerTools: map[string][]mcp.Tool{},
			})
			if err != nil {
				errs[idx] = fmt.Errorf("goroutine %d Execute error: %w", idx, err)
				return
			}
			if res.Error != "" {
				errs[idx] = fmt.Errorf("goroutine %d result.Error = %q", idx, res.Error)
			}
		}(i)
	}

	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d: %v", i, err)
		}
	}
}

// ---- DurationMS is populated -------------------------------------------------

func TestExecute_DurationPopulated(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code:        `1 + 1`,
		ServerTools: map[string][]mcp.Tool{},
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.DurationMS < 0 {
		t.Errorf("DurationMS = %d, want >= 0", res.DurationMS)
	}
}

// ---- ToolCalls always non-nil ------------------------------------------------

func TestExecute_ToolCallsNonNil(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code:        `"no tools"`,
		ServerTools: map[string][]mcp.Tool{},
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	// ToolCalls must be a non-nil slice so JSON serialises to [] not null.
	if res.ToolCalls == nil {
		t.Error("ToolCalls is nil, want non-nil empty slice for JSON []")
	}
}

// ---- ToolResult unwrapping ---------------------------------------------------

// TestExecute_ToolResultUnwrapped verifies that a ToolResult wrapper returned
// by a mock tool caller is transparently unwrapped before the script sees it.
// The script accesses r.key directly rather than r.content[0].text.
func TestExecute_ToolResultUnwrapped(t *testing.T) {
	t.Parallel()

	exec := newTestExecutor(t)

	caller := mockToolCaller(map[string]json.RawMessage{
		"srv/tool": json.RawMessage(`{"content":[{"type":"text","text":"{\"key\":\"value\"}"}]}`),
	})

	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code: `
			async function main() {
				const r = await tools.srv.tool({});
				return r.key;
			}
			await main();
		`,
		ServerTools: map[string][]mcp.Tool{
			"srv": {{Name: "tool"}},
		},
		CallTool: caller,
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Error != "" {
		t.Fatalf("Execute() result.Error = %q", res.Error)
	}
	if string(res.Result) != `"value"` {
		t.Errorf("Result = %s, want %q (unwrapped inner field)", res.Result, `"value"`)
	}
}

// ---- Benchmark ---------------------------------------------------------------

func BenchmarkExecute_NoTools(b *testing.B) {
	pool, err := mcp.NewRuntimePool(1, 32, 5*time.Second)
	if err != nil {
		b.Fatalf("NewRuntimePool: %v", err)
	}
	defer pool.Close()

	exec := mcp.NewExecutor(pool)

	b.ResetTimer()
	for range b.N {
		res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
			Code:        `[1,2,3].reduce((a,b) => a+b, 0)`,
			ServerTools: map[string][]mcp.Tool{},
		})
		if err != nil {
			b.Fatalf("Execute: %v", err)
		}
		if res.Error != "" {
			b.Fatalf("result.Error: %s", res.Error)
		}
	}
}

func BenchmarkExecute_WithToolCall(b *testing.B) {
	pool, err := mcp.NewRuntimePool(1, 32, 5*time.Second)
	if err != nil {
		b.Fatalf("NewRuntimePool: %v", err)
	}
	defer pool.Close()

	exec := mcp.NewExecutor(pool)
	caller := mockToolCaller(map[string]json.RawMessage{
		"bench/noop": json.RawMessage(`{"ok":true}`),
	})

	b.ResetTimer()
	for range b.N {
		exec.Execute(context.Background(), mcp.ExecuteParams{
			Code: `
				async function main() {
					const r = await tools.bench.noop({});
					return JSON.stringify(r);
				}
				await main();
			`,
			ServerTools: map[string][]mcp.Tool{
				"bench": {{Name: "noop"}},
			},
			CallTool: caller,
		})
	}
}

// ---- Top-level return --------------------------------------------------------

func TestExecute_TopLevelReturn(t *testing.T) {
	t.Parallel()

	caller := mockToolCaller(map[string]json.RawMessage{
		"svc/list_items": json.RawMessage(`{"content":[{"type":"text","text":"[1,2,3]"}]}`),
	})
	tools := map[string][]mcp.Tool{"svc": {{Name: "list_items"}}}

	tests := []struct {
		name     string
		code     string
		want     string
		wantLogs int
	}{
		{
			name: "AwaitThenReturn",
			code: "const r = await tools.svc.list_items({})\nreturn { count: r.length }",
			want: `{"count":3}`,
		},
		{
			name: "ReturnWithTrailingLineComment",
			code: "const r = await tools.svc.list_items({})\nreturn r // done",
			want: `[1,2,3]`,
		},
		{
			name: "LegacyMainStyle",
			code: "async function main() { const r = await tools.svc.list_items({}); return JSON.stringify(r); }\nawait main();",
			want: `[1,2,3]`,
		},
		{
			name:     "ConsoleLogOnly",
			code:     `console.log("hi")`,
			want:     `null`,
			wantLogs: 1,
		},
		{
			name:     "ConsoleLogWithReturn",
			code:     "console.log('a'); return 7",
			want:     `7`,
			wantLogs: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res, err := newTestExecutor(t).Execute(context.Background(), mcp.ExecuteParams{
				Code: tt.code, ServerTools: tools, CallTool: caller,
			})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if res.Error != "" {
				t.Fatalf("result.Error = %q", res.Error)
			}
			if string(res.Result) != tt.want {
				t.Errorf("Result = %s, want %s", res.Result, tt.want)
			}
			if len(res.Logs) != tt.wantLogs {
				t.Errorf("Logs len = %d, want %d", len(res.Logs), tt.wantLogs)
			}
		})
	}
}

// runScript executes code against a "svc" server whose tools are served by
// caller and returns the result.
func runScript(t *testing.T, code string, caller mcp.ToolCaller) *mcp.ExecuteResult {
	t.Helper()
	res, err := newTestExecutor(t).Execute(context.Background(), mcp.ExecuteParams{
		Code:        code,
		ServerTools: map[string][]mcp.Tool{"svc": {{Name: "read"}, {Name: "write"}}},
		CallTool:    caller,
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	return res
}

// countingCaller counts calls and answers every one with a plain text result.
func countingCaller(n *atomic.Int64) mcp.ToolCaller {
	return func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
		n.Add(1)
		return json.RawMessage(`{"content":[{"type":"text","text":"done"}]}`), nil
	}
}

func TestExecute_ResultEncoding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		code string
		want string
	}{
		{"BareReturn", "return", "null"},
		{"ReturnUndefined", "return undefined", "null"},
		{"ReturnNull", "return null", "null"},
		{"FallThroughAfterConditionalReturn", "if (false) return 1;\n42", "null"},
		{"ReturnFunction", "return () => 1", "null"},
		{"PlainNull", "null", "null"},
		{"PlainDeclarationOnly", "var x = 1;", "null"},
		{"PlainConsoleLogOnly", "console.log('hi')", "null"},
		{"ReturnNumericStringStaysString", "return '123'", `"123"`},
		{"ReturnBoolStringStaysString", "return 'true'", `"true"`},
		{"ReturnJSONArrayString", "return '[1,2]'", "[1,2]"},
		{"ReturnJSONObjectString", "return JSON.stringify({a: 1})", `{"a":1}`},
		{"ReturnBool", "return false", "false"},
		{"PlainCompletionValue", "40 + 2", "42"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := runScript(t, tt.code, nil)
			if res.Error != "" {
				t.Fatalf("result.Error = %q", res.Error)
			}
			if string(res.Result) != tt.want {
				t.Errorf("Result = %s, want %s", res.Result, tt.want)
			}
		})
	}
}

func TestExecute_ExecutionModeDecidedBeforeRunning(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		code      string
		wantCalls int64
		wantErr   string
	}{
		{"PlainScriptRunsOnce", "await tools.svc.write({}); 5", 1, ""},
		{"WrappedScriptRunsOnce", "await tools.svc.write({}); return 5", 1, ""},
		{"RuntimeEvalIsUnavailableAndNotRetried", "await tools.svc.write({}); eval('return 1')", 1, "eval is not defined"},
		{"ThrownLookalikeIsNotRetried", "await tools.svc.write({}); throw new Error('return not in a function')", 1, "return not in a function"},
		{"WrappedThrowIsNotRetried", "await tools.svc.write({}); if (true) throw new Error('boom'); return 1", 1, "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var n atomic.Int64
			res := runScript(t, tt.code, countingCaller(&n))
			if got := n.Load(); got != tt.wantCalls {
				t.Errorf("tool calls = %d, want %d", got, tt.wantCalls)
			}
			if tt.wantErr == "" && res.Error != "" {
				t.Errorf("result.Error = %q", res.Error)
			}
			if tt.wantErr != "" && !strings.Contains(res.Error, tt.wantErr) {
				t.Errorf("result.Error = %q, want it to contain %q", res.Error, tt.wantErr)
			}
		})
	}
}

func TestExecute_CompileErrorsReportScriptLines(t *testing.T) {
	t.Parallel()
	for _, code := range []string{
		"const a = 1;\nconst b = ;",
		"const a = 1;\nreturn a +;",
	} {
		var n atomic.Int64
		res := runScript(t, code, countingCaller(&n))
		if !strings.Contains(res.Error, "SyntaxError") || !strings.Contains(res.Error, "code_mode.js:2") {
			t.Errorf("code %q: result.Error = %q, want a SyntaxError at script line 2", code, res.Error)
		}
		if n.Load() != 0 {
			t.Errorf("code %q: a script that does not compile made %d tool calls", code, n.Load())
		}
	}
}

func TestExecute_ToolErrorsAreRealErrors(t *testing.T) {
	t.Parallel()
	caller := mockToolCallerWithError("svc/write", "disk full", map[string]json.RawMessage{
		"svc/read": json.RawMessage(`{"content":[{"type":"text","text":"ok"}]}`),
	})
	tests := []struct {
		name string
		code string
		want string
	}{
		{"Message", "try { await tools.svc.write({}) } catch (e) { return e.message }", `"disk full"`},
		{"String", "try { await tools.svc.write({}) } catch (e) { return String(e) }", `"Error: disk full"`},
		{"InstanceOfError", "try { await tools.svc.write({}) } catch (e) { return e instanceof Error }", `true`},
		{"ConsoleLogOfError", "try { await tools.svc.write({}) } catch (e) { console.log('x', e); return 1 }", `1`},
		{"AllSettledReason", "const r = await Promise.allSettled([tools.svc.write({}), tools.svc.read({})]);\nreturn r.map(x => x.status === 'rejected' ? String(x.reason) : x.value)", `["Error: disk full","ok"]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := runScript(t, tt.code, caller)
			if res.Error != "" {
				t.Fatalf("result.Error = %q", res.Error)
			}
			if string(res.Result) != tt.want {
				t.Errorf("Result = %s, want %s", res.Result, tt.want)
			}
		})
	}

	t.Run("UncaughtRejectionMessage", func(t *testing.T) {
		t.Parallel()
		res := runScript(t, "await tools.svc.write({})", caller)
		if !strings.Contains(res.Error, "disk full") {
			t.Errorf("result.Error = %q, want it to contain the tool error", res.Error)
		}
		if len(res.ToolCalls) != 1 || res.ToolCalls[0].Status != "error" {
			t.Errorf("ToolCalls = %+v, want one call with status error", res.ToolCalls)
		}
	})

	t.Run("ErrorTextIsBounded", func(t *testing.T) {
		t.Parallel()
		long := mockToolCallerWithError("svc/write", strings.Repeat("x", 5000), nil)
		res := runScript(t, "try { await tools.svc.write({}) } catch (e) { return e.message.length }", long)
		if res.Error != "" {
			t.Fatalf("result.Error = %q", res.Error)
		}
		var n int
		if err := json.Unmarshal(res.Result, &n); err != nil || n > 1100 {
			t.Errorf("error message length = %s, want it bounded to about 1 KiB", res.Result)
		}
	})
}

func TestExecute_IsErrorResultRejects(t *testing.T) {
	t.Parallel()
	var captured atomic.Int64
	tests := []struct {
		name   string
		result string
	}{
		{"TextOnly", `{"content":[{"type":"text","text":"no such kid"}],"isError":true}`},
		{"WithStructuredContent", `{"content":[{"type":"text","text":"no such kid"}],"structuredContent":{"ok":true},"isError":true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			caller := func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
				return json.RawMessage(tt.result), nil
			}
			res, err := newTestExecutor(t).Execute(context.Background(), mcp.ExecuteParams{
				Code:        "try { await tools.svc.read({}); return 'resolved' } catch (e) { return e.message }",
				ServerTools: map[string][]mcp.Tool{"svc": {{Name: "read"}}},
				CallTool:    caller,
				OnToolResult: func(string, string, json.RawMessage) {
					captured.Add(1)
				},
			})
			if err != nil || res.Error != "" {
				t.Fatalf("Execute() = %v / %q", err, res.Error)
			}
			if string(res.Result) != `"no such kid"` {
				t.Errorf("Result = %s, want the tool's error text", res.Result)
			}
			if len(res.ToolCalls) != 1 || res.ToolCalls[0].Status != "error" {
				t.Errorf("ToolCalls = %+v, want status error", res.ToolCalls)
			}
		})
	}
	time.Sleep(100 * time.Millisecond)
	if captured.Load() != 0 {
		t.Errorf("OnToolResult ran %d times for error results, want 0", captured.Load())
	}
}

func TestExecute_StructuredContentResolvesAsValue(t *testing.T) {
	t.Parallel()
	caller := func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"resultType":"complete","content":[],"structuredContent":{"n":3}}`), nil
	}
	res := runScript(t, "const r = await tools.svc.read({}); return r.n", caller)
	if res.Error != "" || string(res.Result) != "3" {
		t.Errorf("Result = %s, Error = %q, want 3", res.Result, res.Error)
	}
}
