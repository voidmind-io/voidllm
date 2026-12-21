//go:build !unix

package ner

import (
	"os"
	"syscall"
)

// supported reports whether the managed helper can run on this platform.
const supported = false

// procAttr returns no special attributes.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

// signalGroup is not supported on this platform.
func signalGroup(_ int, _ bool) error {
	return errUnsupported
}

// ownedByUs is not supported on this platform.
func ownedByUs(_ os.FileInfo) bool {
	return false
}
