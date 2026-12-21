package server

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
)

// LoadToken reads the bearer token from the environment variable env or from
// file, and requires exactly one of them. A file must be a regular file (no
// symlink) owned by the current user and not readable by group or others. The token is trimmed of surrounding
// whitespace and must be at least MinTokenLength bytes. The environment variable is removed from the
// process environment after reading.
func LoadToken(env, file string) ([]byte, error) {
	fromEnv := os.Getenv(env)
	switch {
	case fromEnv != "" && file != "":
		return nil, fmt.Errorf("set either %s or the token file, not both", env)
	case fromEnv == "" && file == "":
		return nil, fmt.Errorf("a bearer token is required: set %s or the token file", env)
	}
	raw := fromEnv
	if file != "" {
		b, err := readTokenFile(file)
		if err != nil {
			return nil, err
		}
		raw = b
	} else if err := os.Unsetenv(env); err != nil {
		return nil, fmt.Errorf("unset %s: %w", env, err)
	}
	tok := strings.TrimSpace(raw)
	if len(tok) < MinTokenLength {
		return nil, fmt.Errorf("token must be at least %d bytes", MinTokenLength)
	}
	return []byte(tok), nil
}

// MaxTokenFileSize is the largest accepted token file.
const MaxTokenFileSize = 4 << 10

// readTokenFile opens the file without following symlinks and without
// blocking (a FIFO would otherwise hang the open), checks the open descriptor
// (not the path, which could change in between) and reads at most
// MaxTokenFileSize bytes from that same descriptor.
func readTokenFile(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("open token file: %w", err)
	}
	st, err := f.Stat()
	if err != nil {
		return "", errors.Join(fmt.Errorf("stat token file: %w", err), f.Close())
	}
	if !st.Mode().IsRegular() {
		return "", errors.Join(errors.New("token file must be a regular file"), f.Close())
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Geteuid() {
		return "", errors.Join(errors.New("token file must be owned by the current user"), f.Close())
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", errors.Join(errors.New("token file must not be accessible by group or others"), f.Close())
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxTokenFileSize+1))
	if err != nil {
		return "", errors.Join(fmt.Errorf("read token file: %w", err), f.Close())
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close token file: %w", err)
	}
	if len(data) > MaxTokenFileSize {
		return "", fmt.Errorf("token file is larger than %d bytes", MaxTokenFileSize)
	}
	return string(data), nil
}
