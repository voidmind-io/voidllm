//go:build race

package pii_test

// Sizes of the cost tests under the race detector.
const (
	costLarge     = 1 << 17
	costFragments = 800
)
