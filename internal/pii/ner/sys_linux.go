//go:build linux

package ner

import "syscall"

// procAttr puts the helper in its own process group and asks the kernel to
// kill it when VoidLLM dies.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
