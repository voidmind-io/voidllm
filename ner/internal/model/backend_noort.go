//go:build !(cgo && ORT)

package model

import "context"

// openBackend reports that this binary has no inference runtime.
func openBackend(_ context.Context, _ Config, _ string) (*backend, error) {
	return nil, ErrNoBackend
}
