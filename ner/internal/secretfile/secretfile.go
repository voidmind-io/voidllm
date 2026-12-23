// Package secretfile reads small secret files the way serve mode accepts
// them: as mounted Kubernetes secrets, which belong to root, are reached
// through symlinks and may be readable by the group or by everyone inside the
// container. Managed mode keeps the stricter rules of server.LoadToken.
package secretfile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// Owner says which owners a secret file may have.
type Owner int

const (
	// OwnerRootOrSelf accepts a file of root or of the current user.
	OwnerRootOrSelf Owner = iota
	// OwnerAny accepts every owner, for certificates and keys mounted from a
	// host.
	OwnerAny
)

// Read returns the content of the regular file at path, at most limit bytes.
// Symlinks are followed. A file that everyone can write to is refused. The
// checks run on the open file, not on the path. Errors name the path and
// never carry any content.
func Read(path string, limit int64, owner Owner) (data []byte, err error) {
	// Non-blocking so that a FIFO cannot hang the open.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open secret file: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			data, err = nil, fmt.Errorf("close secret file: %w", cerr)
		}
	}()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat secret file: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("secret file %s must be a regular file", path)
	}
	if st.Mode().Perm()&0o002 != 0 {
		return nil, fmt.Errorf("secret file %s must not be writable by everyone", path)
	}
	if owner == OwnerRootOrSelf {
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok {
			return nil, errors.New("cannot tell the owner of the secret file")
		}
		if sys.Uid != 0 && int(sys.Uid) != os.Geteuid() {
			return nil, fmt.Errorf("secret file %s must belong to root or the current user", path)
		}
	}
	data, err = io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read secret file: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("secret file %s is larger than %d bytes", path, limit)
	}
	return data, nil
}
