//go:build !unix

package modelstore

import (
	"context"
	"os"
)

// ownerUID reports that file owners are not available on this platform.
func ownerUID(os.FileInfo) (uint32, bool) { return 0, false }

// lockFile does nothing on platforms without flock; the managed helper is
// not supported there either.
func lockFile(context.Context, string) (func() error, error) {
	return func() error { return nil }, nil
}
