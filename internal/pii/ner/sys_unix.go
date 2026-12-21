//go:build unix

package ner

import (
	"os"
	"syscall"
)

// supported reports whether the managed helper can run on this platform.
const supported = true

// signalGroup sends SIGTERM (term) or SIGKILL to the process group whose
// leader is pid.
func signalGroup(pid int, term bool) error {
	sig := syscall.SIGKILL
	if term {
		sig = syscall.SIGTERM
	}
	return syscall.Kill(-pid, sig)
}

// ownedByUs reports whether the file belongs to the user running VoidLLM.
func ownedByUs(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Geteuid()
}
