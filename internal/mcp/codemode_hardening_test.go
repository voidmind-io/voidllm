package mcp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fastschema/qjs"

	"github.com/voidmind-io/voidllm/internal/mcp"
)

func newLimitedExecutor(t *testing.T, size int, limit time.Duration) (*mcp.Executor, *mcp.RuntimePool) {
	t.Helper()
	pool, err := mcp.NewRuntimePool(size, 32, limit)
	if err != nil {
		t.Fatalf("NewRuntimePool: %v", err)
	}
	t.Cleanup(pool.Close)
	return mcp.NewExecutor(pool), pool
}

func runCode(t *testing.T, exec *mcp.Executor, code string) *mcp.ExecuteResult {
	t.Helper()
	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{Code: code})
	if err != nil {
		t.Fatalf("Execute(%q): %v", code, err)
	}
	return res
}

func assertHealthy(t *testing.T, exec *mcp.Executor) {
	t.Helper()
	res := runCode(t, exec, "return 6 * 7")
	if res.Error != "" || string(res.Result) != "42" {
		t.Fatalf("follow-up execution: result=%s error=%q", res.Result, res.Error)
	}
}

func TestExecute_DeepRecursionIsContained(t *testing.T) {
	t.Parallel()
	exec, pool := newLimitedExecutor(t, 2, 3*time.Second)

	for _, code := range []string{
		"function f(){ return f() + 1 } f()",
		"function f(){ return f() } f()",
	} {
		res := runCode(t, exec, code)
		if res.Error == "" {
			t.Fatalf("%q: expected an error for unbounded recursion", code)
		}
		if pool.Available() != 2 {
			t.Errorf("Available = %d, want 2", pool.Available())
		}
		assertHealthy(t, exec)
	}
}

func TestExecute_TimeLimit(t *testing.T) {
	t.Parallel()
	const limit = 1500 * time.Millisecond
	cases := map[string]string{
		"busy loop":            "while (true) {}",
		"never settling await": "await new Promise(() => {})",
		"loop after tool call": "await tools.s.t({}); let i = 0; while (true) { i++ }",
	}
	for name, code := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			exec, pool := newLimitedExecutor(t, 2, limit)
			start := time.Now()
			res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
				Code:        code,
				ServerTools: map[string][]mcp.Tool{"s": {{Name: "t"}}},
				CallTool: func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
					return json.RawMessage(`{"content":[{"type":"text","text":"1"}]}`), nil
				},
			})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if elapsed > limit+3*time.Second {
				t.Errorf("took %v, limit %v", elapsed, limit)
			}
			if res.ErrorKind != mcp.ErrorKindTimeout {
				t.Errorf("ErrorKind = %q (error %q), want timeout", res.ErrorKind, res.Error)
			}
			assertHealthy(t, exec)
			if pool.Available() != 2 {
				t.Errorf("Available = %d, want 2", pool.Available())
			}
		})
	}
}

func TestExecute_CallerCancelStopsRun(t *testing.T) {
	t.Parallel()
	exec, pool := newLimitedExecutor(t, 2, 30*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	res, err := exec.Execute(ctx, mcp.ExecuteParams{Code: "while (true) {}"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("cancel took %v", time.Since(start))
	}
	if res.Error == "" {
		t.Error("expected an error after cancellation")
	}
	assertHealthy(t, exec)
	if pool.Available() != 2 {
		t.Errorf("Available = %d, want 2", pool.Available())
	}
}

func TestExecute_HostModulesUnavailable(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 10*time.Second)
	cases := []string{
		"await import('qjs:std')",
		"await import('qjs:os')",
		"await import('qjs:bjson')",
		"const m = 'qjs:std'; await import( m )",
		"await import /* x */ ('qjs:std')",
		"await import // x\n('qjs:std')",
		"await eval(\"import('qjs:std')\")",
		"await (0, eval)(\"import('qjs:std')\")",
		"await new Function(\"return import('qjs:std')\")()",
		"await (function(){}).constructor(\"return import('qjs:std')\")()",
		"await (async function(){}).constructor(\"return import('qjs:std')\")()",
		"await (function*(){}).constructor(\"return 1\")",
		"await (async function*(){}).constructor(\"return 1\")",
	}
	for _, code := range cases {
		res := runCode(t, exec, code)
		if res.Error == "" {
			t.Errorf("%q: expected an error, got result %s", code, res.Result)
		}
	}
	res := runCode(t, exec, "return typeof std + typeof os + typeof bjson")
	if string(res.Result) != `"undefinedundefinedundefined"` {
		t.Errorf("globals present: %s", res.Result)
	}
	// A method named import is an ordinary call.
	res = runCode(t, exec, "const o = {import: (x) => x + 1}; return o.import(1) + o?.import(1)")
	if res.Error != "" || string(res.Result) != "4" {
		t.Errorf("method call: result=%s error=%q", res.Result, res.Error)
	}
	assertHealthy(t, exec)
}

func TestExecute_NoFilesystemAccess(t *testing.T) {
	t.Parallel()
	exec, pool := newLimitedExecutor(t, 2, 10*time.Second)
	_ = pool
	marker := filepath.Join(t.TempDir(), "marker")
	if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{
		"const std = await import('qjs:std'); const f = std.open('leak.txt', 'w'); f.puts('x'); f.close(); return 1",
		"const std = await import('qjs:std'); std.exit(3)",
		"const os = await import('qjs:os'); return os.readdir('/')",
	} {
		res := runCode(t, exec, code)
		if res.Error == "" {
			t.Errorf("%q: expected an error, got %s", code, res.Result)
		}
	}
	assertHealthy(t, exec)
	entries, err := filepath.Glob(filepath.Join(os.TempDir(), "voidllm-runtime-*", "rt-*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("files present in runtime directories: %v", entries)
	}
}

func TestExecute_PoolResilience(t *testing.T) {
	const size = 2
	exec, pool := newLimitedExecutor(t, size, 1*time.Second)
	assertHealthy(t, exec)
	before := runtime.NumGoroutine()

	failing := []string{
		"function f(){ return f() } f()",
		"while (true) {}",
		"await new Promise(() => {})",
		"const std = await import('qjs:std'); std.exit(1)",
	}
	for i := 0; i < 3*size; i++ {
		res := runCode(t, exec, failing[i%len(failing)])
		if res.Error == "" {
			t.Fatalf("execution %d: expected an error", i)
		}
		if pool.Available() != size {
			t.Fatalf("execution %d: Available = %d, want %d", i, pool.Available(), size)
		}
	}
	assertHealthy(t, exec)
	if pool.Available() != size {
		t.Errorf("Available = %d, want %d", pool.Available(), size)
	}

	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > before+2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before+2 {
		t.Errorf("goroutines grew from %d to %d", before, after)
	}
	if !strings.HasPrefix(string(runCode(t, exec, "return 'ok'").Result), `"ok`) {
		t.Error("pool does not serve a normal execution")
	}
}

// TestRuntimePool_FilesystemRootIsEmptyAndTransient exercises the runtime
// directly, past the source check, to show the filesystem root itself holds
// no host data, refuses writes and is gone after Release.
func TestRuntimePool_FilesystemRootIsEmptyAndTransient(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not bind a privileged user")
	}
	pool, err := mcp.NewRuntimePool(1, 32, 5*time.Second)
	if err != nil {
		t.Fatalf("NewRuntimePool: %v", err)
	}
	t.Cleanup(pool.Close)

	rt, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	v, err := rt.Eval("probe.js", qjs.Code(`
		globalThis.out = 'pending';
		import('qjs:os').then(os => import('qjs:std').then(std => {
			const f = std.open('leak.txt', 'w');
			const listing = os.readdir('/')[0].filter(n => n !== '.' && n !== '..');
			globalThis.out = (f ? 'written' : 'refused') + ':' + listing.length;
			if (f) f.close();
		})).catch(e => { globalThis.out = 'error'; });
		0`))
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	v.Free()
	out, err := rt.Eval("read.js", qjs.Code("out"))
	if err != nil {
		t.Fatalf("Eval read: %v", err)
	}
	if got := out.String(); got != "refused:0" {
		t.Errorf("runtime filesystem probe = %q, want refused:0", got)
	}
	out.Free()
	pool.Release(rt, false)

	matches, err := filepath.Glob(filepath.Join(os.TempDir(), "voidllm-runtime-*", "rt-*", "leak.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Errorf("file persisted: %v", matches)
	}
}

func TestExecute_TimeLimitCoversEveryMode(t *testing.T) {
	t.Parallel()
	const limit = 1 * time.Second
	cases := map[string]string{
		"wrapped never-settling return": "return new Promise(() => {})",
		"wrapped thenable":              "return {then() {}}",
		"wrapped await main":            "async function main() { await new Promise(() => {}) }\nreturn await main()",
		"loop in toJSON":                "return {toJSON() { while (true) {} }}",
		"loop in then getter":           "return {get then() { while (true) {} }}",
		"loop in promise job":           "Promise.resolve().then(() => { while (true) {} }); 1",
		"loop in promise job (wrapped)": "Promise.resolve().then(() => { while (true) {} }); return 1",
		"loop in thenable completion":   "({then(r) { while (true) {} }})",
	}
	for name, code := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			exec, pool := newLimitedExecutor(t, 2, limit)
			start := time.Now()
			res := runCode(t, exec, code)
			if elapsed := time.Since(start); elapsed > limit+3*time.Second {
				t.Errorf("took %v, limit %v", elapsed, limit)
			}
			if res.ErrorKind != mcp.ErrorKindTimeout {
				t.Errorf("ErrorKind = %q (error %q, result %s), want timeout", res.ErrorKind, res.Error, res.Result)
			}
			assertHealthy(t, exec)
			if pool.Available() != 2 {
				t.Errorf("Available = %d, want 2", pool.Available())
			}
		})
	}
}

func TestExecute_RuntimeFailuresAreContained(t *testing.T) {
	t.Parallel()
	exec, pool := newLimitedExecutor(t, 2, 5*time.Second)
	for name, code := range map[string]string{
		"deep array":       "let a = []; for (let i = 0; i < 20000; i++) a = [a]; return a",
		"deep recursion":   "function f(n) { return [f(n + 1)] } return f(0)",
		"large allocation": "const a = new Uint8Array(300 * 1024 * 1024); return a.length",
	} {
		res := runCode(t, exec, code)
		t.Logf("%s: error=%q kind=%q result=%.60s", name, res.Error, res.ErrorKind, res.Result)
		if pool.Available() != 2 {
			t.Errorf("%s: Available = %d, want 2", name, pool.Available())
		}
		assertHealthy(t, exec)
	}
}

func TestExecute_LogsAreBounded(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 20*time.Second)
	res := runCode(t, exec, "for (let i = 0; i < 200000; i++) console.log('line ' + i); return 1")
	if res.Error != "" || string(res.Result) != "1" {
		t.Fatalf("result=%s error=%q", res.Result, res.Error)
	}
	n := len(res.Logs)
	if n == 0 || n > 1001 {
		t.Fatalf("log entries = %d, want 1..1001", n)
	}
	if last := res.Logs[n-1]; last.Msg != "[logs truncated]" {
		t.Errorf("last entry = %+v, want the truncation notice", last)
	}
	res = runCode(t, exec, "console.log('x'.repeat(200000)); console.log('y'); return 1")
	if len(res.Logs) != 2 || len(res.Logs[0].Msg) > 70000 {
		t.Errorf("long entry not bounded: %d entries", len(res.Logs))
	}
}

func TestExecute_ToolBridgeIsNotAGlobal(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 10*time.Second)
	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code:        "const seen = typeof __callTool; const r = await tools.s.t({}); return [seen, r]",
		ServerTools: map[string][]mcp.Tool{"s": {{Name: "t"}}},
		CallTool: func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"content":[{"type":"text","text":"hi"}]}`), nil
		},
	})
	if err != nil || res.Error != "" {
		t.Fatalf("err=%v error=%q", err, res.Error)
	}
	if string(res.Result) != `["undefined","hi"]` {
		t.Errorf("result = %s", res.Result)
	}
	res = runCode(t, exec, "return typeof __callTool")
	if string(res.Result) != `"undefined"` {
		t.Errorf("no-server result = %s", res.Result)
	}
}

func TestExecute_InvalidUTF8ResultIsEscaped(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 10*time.Second)
	res := runCode(t, exec, `return '{"a":"\ud800"}'`)
	if res.Error != "" {
		t.Fatalf("error = %q", res.Error)
	}
	if !json.Valid(res.Result) || !utf8.Valid(res.Result) {
		t.Errorf("result is not valid JSON/UTF-8: %q", res.Result)
	}
}

func TestExecute_MemoryLimitCoversSingleBinaryBuffers(t *testing.T) {
	t.Parallel()
	exec, pool := newLimitedExecutor(t, 2, 10*time.Second)
	for name, code := range map[string]string{
		"typed array":  "const a = new Uint8Array(300e6); return a.length",
		"array buffer": "const a = new ArrayBuffer(300e6); return a.byteLength",
		"big string":   "return 'x'.repeat(300e6).length",
	} {
		res := runCode(t, exec, code)
		if res.Error == "" {
			t.Errorf("%s: expected an error, got result %s", name, res.Result)
		}
		if pool.Available() != 2 {
			t.Errorf("%s: Available = %d, want 2", name, pool.Available())
		}
	}
	assertHealthy(t, exec)
}
