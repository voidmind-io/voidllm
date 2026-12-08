//go:build unix

package db

import (
	"os"
	"syscall"
)

// fileOwner returns the owner user and group ids of a file.
func fileOwner(info os.FileInfo) (uid, gid uint32, ok bool) {
	st, isStat := info.Sys().(*syscall.Stat_t)
	if !isStat {
		return 0, 0, false
	}
	return st.Uid, st.Gid, true
}
