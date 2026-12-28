// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package db

import (
	"errors"
	"strconv"
	"testing"
)

// TestFallbackCycle_DepthLimit checks a cycle closed by the last lookup the
// walk makes, and that it makes no more than that.
func TestFallbackCycle_DepthLimit(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		length int // lookups until the chain returns to the source
		want   error
	}{
		{fallbackCycleMaxSteps, ErrFallbackCycle},
		{fallbackCycleMaxSteps + 1, nil},
	} {
		lookups := 0
		err := FallbackCycle("source", "0", func(id string) (string, error) {
			lookups++
			n, err := strconv.Atoi(id)
			if n+1 == tt.length {
				return "source", err
			}
			return strconv.Itoa(n + 1), err
		})
		if !errors.Is(err, tt.want) || lookups != fallbackCycleMaxSteps {
			t.Errorf("length %d: error = %v after %d lookups, want %v after %d",
				tt.length, err, lookups, tt.want, fallbackCycleMaxSteps)
		}
	}
}
