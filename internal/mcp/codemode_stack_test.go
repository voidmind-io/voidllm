package mcp_test

import (
	"testing"
	"time"
)

const wantStackOverflow = "RangeError: Maximum call stack size exceeded"

func TestExecute_StackOverflowIsReportedClearly(t *testing.T) {
	t.Parallel()
	exec, pool := newLimitedExecutor(t, 1, 5*time.Second)

	for name, code := range map[string]string{
		"uncaught":         "function f(n) { return f(n + 1) + 1; } return f(0);",
		"uncaught plain":   "function f(n) { return f(n + 1) + 1; } f(0);",
		"mutual recursion": "function f(n) { return g(n + 1) + 1; } function g(n) { return f(n + 1) + 1; } return f(0);",
		"arrow recursion":  "const f = (n) => f(n + 1) + 1; return f(0);",
	} {
		for i := 0; i < 3; i++ {
			res := runCode(t, exec, code)
			if res.Error != wantStackOverflow {
				t.Errorf("%s: error = %q, want %q", name, res.Error, wantStackOverflow)
			}
			if pool.Available() != 1 {
				t.Errorf("%s: Available = %d, want 1", name, pool.Available())
			}
			assertHealthy(t, exec)
		}
	}
}

func TestExecute_StackOverflowCaughtByScript(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 1, 5*time.Second)

	code := "function f(n) { return f(n + 1) + 1; } try { f(0) } catch (e) { return 'caught' }"
	for i := 0; i < 3; i++ {
		res := runCode(t, exec, code)
		switch {
		case res.Error == "" && string(res.Result) == `"caught"`:
		case res.Error == wantStackOverflow:
		default:
			t.Errorf("result=%s error=%q, want a caught result or %q", res.Result, res.Error, wantStackOverflow)
		}
		assertHealthy(t, exec)
	}
}

func TestExecute_UserTypeErrorIsNotMistakenForOverflow(t *testing.T) {
	t.Parallel()
	exec, _ := newLimitedExecutor(t, 1, 5*time.Second)

	res := runCode(t, exec, "throw new TypeError('not an object')")
	if res.Error == "" || res.Error == wantStackOverflow {
		t.Fatalf("error = %q, want the script's own TypeError", res.Error)
	}
	assertHealthy(t, exec)
}
