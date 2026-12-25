package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/fastschema/qjs"

	"github.com/voidmind-io/voidllm/internal/jsonx"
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

// cancelOnToolCall returns parameters that run code with one tool, tools.s.t,
// whose call cancels the caller's context. The cancellation so happens at a
// known point of the script, however long the setup of the run took.
func cancelOnToolCall(code string, cancel context.CancelFunc) mcp.ExecuteParams {
	return mcp.ExecuteParams{
		Code:        code,
		ServerTools: map[string][]mcp.Tool{"s": {{Name: "t"}}},
		CallTool: func(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
			cancel()
			return json.RawMessage(`{"content":[{"type":"text","text":"1"}]}`), nil
		},
	}
}

func TestExecute_CallerCancelStopsRun(t *testing.T) {
	t.Parallel()
	exec, pool := newLimitedExecutor(t, 2, 30*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := exec.Execute(ctx, cancelOnToolCall("await tools.s.t({}); while (true) {}", cancel))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// A run that only the time limit stopped would be classified as a
	// timeout.
	if res.Error == "" || res.ErrorKind != mcp.ErrorKindNone {
		t.Errorf("error=%q kind=%q, want a cancellation", res.Error, res.ErrorKind)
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

func TestExecute_DynamicImportFilterBypasses(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 10*time.Second)
	refused := map[string]string{
		"no-break space":       "const m = await import\u00a0('qjs:std'); return 1",
		"vertical tab":         "const m = await import\u000b('qjs:std'); return 1",
		"form feed":            "const m = await import\u000c('qjs:std'); return 1",
		"byte order mark":      "const m = await import\ufeff('qjs:std'); return 1",
		"line separator":       "const m = await import\u2028('qjs:std'); return 1",
		"em space":             "const m = await import\u2003('qjs:std'); return 1",
		"comment ends on CR":   "const m = await import // c\r('qjs:std'); return 1",
		"comment ends on LS":   "const m = await import // c\u2028('qjs:std'); return 1",
		"comment ends on PS":   "const m = await import // c\u2029('qjs:std'); return 1",
		"html-like comment":    "const m = await import <!-- c\n('qjs:std'); return 1",
		"html-like close":      "const m = await import\n--> c\n('qjs:std'); return 1",
		"number dot then line": "const a = 1.\nimport('qjs:std').then(() => {}); return 1",
		"after comma":          "const m = await (1.\n,import('qjs:std')); return 1",
		"spread":               "const f = (...a) => a[0]; await f(...import('qjs:std')); return 1",
		"nested comments":      "const m = await import/*\n*/ // x\n/* y */('qjs:std'); return 1",
		"template":             "const s = `${await import('qjs:std')}`; return 1",
	}
	for name, code := range refused {
		res := runCode(t, exec, code)
		if !strings.Contains(res.Error, "dynamic import is not available") {
			t.Errorf("%s: error = %q (result %s), want the import refusal", name, res.Error, res.Result)
		}
	}
	allowed := map[string]string{
		"method call":        "const o = {import: (x) => x}; return o.import(1)",
		"optional call":      "const o = {import: (x) => x}; return o?.import(1)",
		"word in identifier": "const reimport = (x) => x; const importer = 2; return reimport(importer)",
		"word without call":  "const important = 3; return important",
	}
	for name, code := range allowed {
		res := runCode(t, exec, code)
		if res.Error != "" {
			t.Errorf("%s: error = %q", name, res.Error)
		}
	}
}

func TestExecute_ConstructorsKeepInstanceChecks(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 10*time.Second)
	res := runCode(t, exec, "return [(() => 1) instanceof Function, typeof Function.prototype.call, Function.prototype.call.call((a) => a + 1, null, 1), typeof Function]")
	if res.Error != "" || string(res.Result) != `[true,"function",2,"function"]` {
		t.Errorf("result=%s error=%q", res.Result, res.Error)
	}
	res = runCode(t, exec, "try { new Function('return 1') } catch (e) { return e instanceof TypeError }")
	if string(res.Result) != "true" {
		t.Errorf("Function constructor not refused: result=%s error=%q", res.Result, res.Error)
	}
	res = runCode(t, exec, "try { const f = () => 1; f.constructor = 1; return 'assigned' } catch (e) { return 'refused' }")
	if string(res.Result) != `"refused"` {
		t.Errorf("assigning constructor: result=%s", res.Result)
	}
	res = runCode(t, exec, "try { (() => 1).constructor('return 1')(); return 'ran' } catch (e) { return 'refused' }")
	if string(res.Result) != `"refused"` {
		t.Errorf("result=%s", res.Result)
	}
}

func TestExecute_StackTraceHooksAreFrozen(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 10*time.Second)
	res := runCode(t, exec, `
		let hooked = false;
		try { Error.prepareStackTrace = () => { hooked = true; return ''; }; } catch (e) {}
		try { new Error('x').stack; } catch (e) {}
		return [hooked, typeof Error.prepareStackTrace, typeof Error.captureStackTrace]`)
	if res.Error != "" || string(res.Result) != `[false,"undefined","function"]` {
		t.Errorf("result=%s error=%q", res.Result, res.Error)
	}
}

func TestExecute_ToolArgumentsMustBeValidJSON(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 10*time.Second)
	var calls atomic.Int64
	res, err := exec.Execute(context.Background(), mcp.ExecuteParams{
		Code:        "try { await tools.s.t({toString() { return '' }, a: 1}); return 'ok' } catch (e) { return e.message }",
		ServerTools: map[string][]mcp.Tool{"s": {{Name: "t"}}},
		CallTool: func(_ context.Context, _, _ string, args json.RawMessage) (json.RawMessage, error) {
			calls.Add(1)
			if !json.Valid(args) {
				t.Errorf("tool received invalid arguments %q", args)
			}
			return json.RawMessage(`{"content":[{"type":"text","text":"1"}]}`), nil
		},
	})
	if err != nil || res.Error != "" {
		t.Fatalf("err=%v error=%q", err, res.Error)
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d, want 1", calls.Load())
	}
}

func TestExecute_LogLimitsCountBytes(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 20*time.Second)
	// 10 entries of 21845 three-byte characters are 655 KB: far over the
	// total bound once counted in bytes, though only 218k UTF-16 units.
	res := runCode(t, exec, "for (let i = 0; i < 10; i++) console.log('€'.repeat(21845)); return 1")
	if res.Error != "" {
		t.Fatalf("error = %q", res.Error)
	}
	total := 0
	for _, l := range res.Logs {
		total += len(l.Msg)
	}
	if total > 300<<10 {
		t.Errorf("kept %d bytes, want at most about 256 KB", total)
	}
	if last := res.Logs[len(res.Logs)-1]; last.Msg != "[logs truncated]" {
		t.Errorf("last entry = %+v, want the truncation notice", last)
	}
	for _, l := range res.Logs {
		if !utf8.ValidString(l.Msg) {
			t.Errorf("log entry is not valid UTF-8")
		}
	}
}

func TestExecute_TimedOutRunKeepsItsLogs(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 1*time.Second)
	res := runCode(t, exec, "console.log('before'); while (true) {}")
	if res.ErrorKind != mcp.ErrorKindTimeout {
		t.Fatalf("ErrorKind = %q", res.ErrorKind)
	}
	if len(res.Logs) != 1 || res.Logs[0].Msg != "before" {
		t.Errorf("logs = %+v, want the entry written before the limit", res.Logs)
	}
}

func TestExecute_CallerCancelIsReportedAsCanceled(t *testing.T) {
	t.Parallel()
	exec, pool := newLimitedExecutor(t, 2, 30*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	res, err := exec.Execute(ctx, cancelOnToolCall(
		"console.log('a'); await tools.s.t({}); await new Promise(() => {})", cancel))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Error != "execution canceled" || res.ErrorKind != mcp.ErrorKindNone || res.Result != nil {
		t.Errorf("error=%q kind=%q result=%s", res.Error, res.ErrorKind, res.Result)
	}
	if len(res.Logs) != 1 {
		t.Errorf("logs = %+v", res.Logs)
	}
	assertHealthy(t, exec)
	if pool.Available() != 2 {
		t.Errorf("Available = %d, want 2", pool.Available())
	}
}

func TestExecute_LimitEndingDuringSetupIsContained(t *testing.T) {
	t.Parallel()
	exec, pool := newLimitedExecutor(t, 2, 1*time.Second)
	for _, d := range []time.Duration{0, time.Millisecond, 2 * time.Millisecond, 3 * time.Millisecond, 5 * time.Millisecond, 8 * time.Millisecond} {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		_, err := exec.Execute(ctx, mcp.ExecuteParams{Code: "return 1"})
		cancel()
		_ = err
	}
	for _, d := range []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 6 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond} {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(d, cancel)
		_, err := exec.Execute(ctx, mcp.ExecuteParams{Code: "let n = 0; for (let i = 0; i < 1e9; i++) n++; return n"})
		cancel()
		_ = err
	}
	assertHealthy(t, exec)
	deadline := time.Now().Add(5 * time.Second)
	for pool.Available() != 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if pool.Available() != 2 {
		t.Errorf("Available = %d, want 2", pool.Available())
	}
}

func TestExecute_DamagedRuntimeEndsPromptly(t *testing.T) {
	t.Parallel()
	const limit = 4 * time.Second
	cases := map[string]string{
		"recursion":     "function f() { return f() + 1 } f()",
		"deep proxy":    "let p = {}; for (let i = 0; i < 100000; i++) p = new Proxy(p, {}); return p",
		"console churn": "function f() { console.log('x'); return f() + 1 } f()",
	}
	for name, code := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			exec, pool := newLimitedExecutor(t, 2, limit)
			start := time.Now()
			res := runCode(t, exec, code)
			if elapsed := time.Since(start); elapsed > limit+2*time.Second {
				t.Errorf("took %v with a limit of %v (error %q)", elapsed, limit, res.Error)
			}
			if res.ErrorKind != mcp.ErrorKindNone && res.ErrorKind != mcp.ErrorKindTimeout {
				t.Errorf("ErrorKind = %q", res.ErrorKind)
			}
			if pool.Available() != 2 {
				t.Errorf("Available = %d, want 2", pool.Available())
			}
			assertHealthy(t, exec)
		})
	}
}

func rssBytes(t *testing.T) uint64 {
	t.Helper()
	b, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		t.Skip("resident memory is not readable on this platform")
	}
	f := strings.Fields(string(b))
	n, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n * uint64(os.Getpagesize())
}

func settledRSS(t *testing.T) uint64 {
	runtime.GC()
	debug.FreeOSMemory()
	runtime.GC()
	return rssBytes(t)
}

// expiringContext is a context whose deadline passes when the test says so, so
// that a run can be ended by a deadline at a chosen point of the script
// instead of after a duration that depends on the machine.
type expiringContext struct {
	context.Context
	done chan struct{}
}

func (c expiringContext) Done() <-chan struct{} { return c.done }

func (c expiringContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// TestRuntimePool_MemoryIsReturnedAfterRuns runs scripts that touch real
// memory and checks that the resident size does not keep growing, whether the
// runs end cleanly, by the time limit or by a runtime failure. Retaining every
// runtime would add more than 20 MB per run.
func TestRuntimePool_MemoryIsReturnedAfterRuns(t *testing.T) {
	const touch = "const a = new Uint8Array(20 << 20).fill(1); "
	// The pool's limit is far out of reach: creating a runtime counts against
	// it, and no run here may end because the machine is slow.
	exec, _ := newLimitedExecutor(t, 2, time.Minute)

	run := func(code string) *mcp.ExecuteResult {
		t.Helper()
		ctx := expiringContext{Context: context.Background(), done: make(chan struct{})}
		// The tool call, where a script makes one, lets the deadline pass.
		res, err := exec.Execute(ctx, mcp.ExecuteParams{
			Code:        code,
			ServerTools: map[string][]mcp.Tool{"s": {{Name: "t"}}},
			CallTool: func(context.Context, string, string, jsonx.RawMessage) (jsonx.RawMessage, error) {
				close(ctx.done)
				return jsonx.RawMessage(`{}`), nil
			},
		})
		if err != nil {
			t.Fatalf("Execute(%q): %v", code, err)
		}
		return res
	}

	for i := 0; i < 5; i++ {
		run(touch + "return 1")
	}
	cases := []struct {
		name      string
		code      string
		wantError string
		wantKind  mcp.ErrorKind
	}{
		{"clean", touch + "return 1", "", mcp.ErrorKindNone},
		{"time limit", touch + "await tools.s.t({}); while (true) {}", "execution time limit exceeded", mcp.ErrorKindTimeout},
		{"runtime failure", touch + "function f() { return f() + 1 } f()", wantStackOverflow, mcp.ErrorKindNone},
	}
	const runs = 5
	for _, c := range cases {
		before := settledRSS(t)
		for i := 0; i < runs; i++ {
			if res := run(c.code); res.Error != c.wantError || res.ErrorKind != c.wantKind {
				t.Fatalf("%s: error=%q kind=%q, want %q %q", c.name, res.Error, res.ErrorKind, c.wantError, c.wantKind)
			}
		}
		grown := int64(settledRSS(t)) - int64(before)
		t.Logf("%s: %d runs grew resident memory by %d MB", c.name, runs, grown>>20)
		if grown > 100<<20 {
			t.Errorf("%s: resident memory grew by %d MB over %d runs", c.name, grown>>20, runs)
		}
	}
}

func TestRuntimePool_CleanRunsShutDownWithoutWarnings(t *testing.T) {
	var buf lockedBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)

	exec, _ := newLimitedExecutor(t, 2, 5*time.Second)
	for i := 0; i < 6; i++ {
		runCode(t, exec, "return 1")
	}
	if got := buf.String(); strings.Contains(got, "shutdown failed") {
		t.Errorf("clean runs logged a shutdown failure: %s", got)
	}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestNewRuntimePool_RemovesOnlyDirectoriesOfOtherDeadOrIdleProcesses(t *testing.T) {
	mk := func(name string, age time.Duration) string {
		dir, err := os.MkdirTemp("", name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		if age > 0 {
			old := time.Now().Add(-age)
			if err := os.Chtimes(dir, old, old); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	pid := os.Getpid()
	deadProcess := mk("voidllm-runtime-2147483646-aaaaaaaa-*", 0)
	otherNamespaceFresh := mk(fmt.Sprintf("voidllm-runtime-%d-bbbbbbbb-*", pid), 0)
	otherNamespaceIdle := mk(fmt.Sprintf("voidllm-runtime-%d-cccccccc-*", pid), 48*time.Hour)
	notARuntimeDir := mk("voidllm-runtime-notapid-*", 48*time.Hour)

	pool, err := mcp.NewRuntimePool(1, 32, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if exists(deadProcess) {
		t.Error("directory of a process that is gone was kept")
	}
	if !exists(otherNamespaceFresh) {
		t.Error("recent directory carrying another token and a live pid was removed")
	}
	if exists(otherNamespaceIdle) {
		t.Error("long unused directory of another token was kept")
	}
	if !exists(notARuntimeDir) {
		t.Error("a directory that is not a runtime directory was removed")
	}
	// A second pool in the same process must not remove the first one's directory.
	second, err := mcp.NewRuntimePool(1, 32, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	assertHealthy(t, mcp.NewExecutor(pool))
}

func TestExecute_TimeoutTextIsTheSameOnEveryPath(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 2, 1*time.Second)
	for name, code := range map[string]string{
		"busy loop":     "while (true) {}",
		"never settles": "await new Promise(() => {})",
		"in toJSON":     "return {toJSON() { while (true) {} }}",
	} {
		res := runCode(t, exec, code)
		if res.Error != "execution time limit exceeded" || res.ErrorKind != mcp.ErrorKindTimeout {
			t.Errorf("%s: error=%q kind=%q", name, res.Error, res.ErrorKind)
		}
	}
}
