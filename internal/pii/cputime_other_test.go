//go:build !unix

package pii_test

import (
	"testing"
	"time"
)

var cpuTimeStart = time.Now()

// cpuTime falls back to wall time on systems without getrusage.
func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	return time.Since(cpuTimeStart)
}
