//go:build !unix

package db

import "os"

// fileOwner reports that owner ids are not available on this platform.
func fileOwner(_ os.FileInfo) (uid, gid uint32, ok bool) {
	return 0, 0, false
}
