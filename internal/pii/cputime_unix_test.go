//go:build unix

package pii_test

import (
	"syscall"
	"testing"
	"time"
)

// cpuTime returns the CPU time, user plus system, that the process has used so
// far. Unlike wall time it does not count the time spent waiting for a core
// that other processes use.
func cpuTime(t *testing.T) time.Duration {
	t.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		t.Fatal(err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}
