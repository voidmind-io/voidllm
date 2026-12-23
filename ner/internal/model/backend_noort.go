//go:build !(cgo && ORT)

package model

import "context"

// CheckRuntime reports that this binary has no inference runtime.
func CheckRuntime(_ context.Context, _ string, _ Device, _ int) error {
	return ErrNoBackend
}

// DisableRuntimeTelemetry does nothing: this binary never loads ONNX Runtime.
func DisableRuntimeTelemetry() error { return nil }

// openBackend reports that this binary has no inference runtime.
func openBackend(_ context.Context, _ Config, _ string) (*backend, error) {
	return nil, ErrNoBackend
}
