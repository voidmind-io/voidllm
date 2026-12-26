package config_test

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/voidmind-io/voidllm/internal/config"
)

// TestRetiredSettingsCurrency checks that no value of the retired
// settings.currency stops the start, and that everything but an empty value or
// USD is warned about once. It replaces the default logger, so it does not run
// in parallel.
func TestRetiredSettingsCurrency(t *testing.T) {
	tests := []struct {
		name     string
		line     string
		wantWarn bool
	}{
		{name: "absent", line: ""},
		{name: "null", line: "  currency:\n"},
		{name: "empty", line: "  currency: \"\"\n"},
		{name: "USD", line: "  currency: USD\n"},
		{name: "lower case", line: "  currency: usd\n"},
		{name: "mixed case", line: "  currency: \"Usd\"\n"},
		{name: "another code", line: "  currency: EUR\n", wantWarn: true},
		{name: "not a code", line: "  currency: \"$\"\n", wantWarn: true},
		{name: "number", line: "  currency: 978\n", wantWarn: true},
		{name: "boolean", line: "  currency: false\n", wantWarn: true},
		{name: "list", line: "  currency: [USD]\n", wantWarn: true},
		{name: "mapping", line: "  currency: {code: USD}\n", wantWarn: true},
		{name: "alias of EUR", line: "  bootstrap:\n    org_name: &c EUR\n  currency: *c\n", wantWarn: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs strings.Builder
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			if _, _, err := config.Load(writeTemp(t, "voidllm.yaml", minimalValidYAML()+tc.line)); err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			want := 0
			if tc.wantWarn {
				want = 1
			}
			if got := strings.Count(logs.String(), "settings.currency no longer exists"); got != want {
				t.Errorf("warnings = %d, want %d:\n%s", got, want, logs.String())
			}
		})
	}
}
