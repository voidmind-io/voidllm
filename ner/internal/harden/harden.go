// Package harden applies process-level protections of the helper.
package harden

import (
	"fmt"
	"syscall"
)

// DisableCoreDumps sets RLIMIT_CORE to zero for the process, so a crash never
// writes memory (which holds request text) to disk.
func DisableCoreDumps() error {
	if err := syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0}); err != nil {
		return fmt.Errorf("set core limit: %w", err)
	}
	return nil
}
