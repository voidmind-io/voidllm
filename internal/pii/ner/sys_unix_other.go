//go:build unix && !linux

package ner

import "syscall"

// procAttr puts the helper in its own process group.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
