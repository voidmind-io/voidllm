package main

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// The line a stuck helper ends with carries the code VoidLLM looks for and
// numbers, and the process ends without any further step.
func TestEndStuck(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	var codes []int
	endStuck(slog.New(slog.NewJSONHandler(&logs, nil)), func(code int) { codes = append(codes, code) })(61*time.Second, time.Minute)
	if !slices.Equal(codes, []int{1}) {
		t.Errorf("exit codes = %v", codes)
	}
	for _, want := range []string{`"msg":"voidllm-ner failed"`, `"error":"inference_stuck"`, `"run_ms":61000`, `"limit_ms":60000`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log lacks %s: %s", want, logs.String())
		}
	}
}

// Not parallel: it sets the environment.
func TestStuckTimeoutSetting(t *testing.T) {
	base := []string{"-socket", "/s", "-model-dir", "/m"}
	serveBase := []string{"-socket", "/s"}
	for name, c := range map[string]struct {
		env  string
		args []string
		want time.Duration
	}{
		"default":          {"", nil, defaultStuckTimeout},
		"flag":             {"", []string{"-stuck-timeout", "90s"}, 90 * time.Second},
		"environment":      {"4m", nil, 4 * time.Minute},
		"flag over env":    {"4m", []string{"-stuck-timeout", "90s"}, 90 * time.Second},
		"zero":             {"", []string{"-stuck-timeout", "0"}, 0},
		"negative env":     {"-1s", nil, 0},
		"not a time (env)": {"soon", nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(stuckTimeoutEnv, c.env)
			managed, merr := parseFlags(append(slices.Clone(base), c.args...))
			lookup := func(key string) string {
				if key == stuckTimeoutEnv {
					return c.env
				}
				return ""
			}
			served, serr := parseServeFlags(append(slices.Clone(serveBase), c.args...), lookup)
			if c.want == 0 {
				if merr == nil || serr == nil {
					t.Fatalf("errors = %v, %v", merr, serr)
				}
				return
			}
			if merr != nil || serr != nil {
				t.Fatalf("errors = %v, %v", merr, serr)
			}
			if managed.cfg.StuckTimeout != c.want || served.cfg.StuckTimeout != c.want {
				t.Errorf("managed %v, served %v, want %v", managed.cfg.StuckTimeout, served.cfg.StuckTimeout, c.want)
			}
		})
	}
}
