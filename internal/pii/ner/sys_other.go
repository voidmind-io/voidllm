//go:build !unix

package ner

import (
	"context"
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

// ownerUID reports that file owners are not available on this platform.
func ownerUID(os.FileInfo) (uint32, bool) { return 0, false }

// lockFile does nothing on platforms without flock; the managed helper is
// not supported there either.
func lockFile(context.Context, string) (func() error, error) {
	return func() error { return nil }, nil
}
