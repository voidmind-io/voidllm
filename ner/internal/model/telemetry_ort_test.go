//go:build cgo && ORT

package model

import (
	"os"
	"testing"
)

// TestDisableRuntimeTelemetry overrides every value the process started with,
// as seen by the C library.
func TestDisableRuntimeTelemetry(t *testing.T) {
	for _, before := range []string{"0", "false", "", "yes please"} {
		t.Setenv(telemetryEnv, before)
		if got := cGetenv(telemetryEnv); got != before {
			t.Fatalf("C getenv = %q, want %q: the Go environment does not reach C", got, before)
		}
		if err := DisableRuntimeTelemetry(); err != nil {
			t.Fatal(err)
		}
		if got := cGetenv(telemetryEnv); got != "1" || os.Getenv(telemetryEnv) != "1" {
			t.Errorf("after %q: C getenv = %q, want 1", before, got)
		}
	}
}
