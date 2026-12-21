package server

import (
	"errors"
	"fmt"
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
		st, err := os.Lstat(file)
		if err != nil {
			return nil, fmt.Errorf("stat token file: %w", err)
		}
		if !st.Mode().IsRegular() {
			return nil, errors.New("token file must be a regular file, not a symlink")
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Geteuid() {
			return nil, errors.New("token file must be owned by the current user")
		}
		if st.Mode().Perm()&0o077 != 0 {
			return nil, errors.New("token file must not be accessible by group or others")
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("read token file: %w", err)
		}
		raw = string(b)
	} else if err := os.Unsetenv(env); err != nil {
		return nil, fmt.Errorf("unset %s: %w", env, err)
	}
	tok := strings.TrimSpace(raw)
	if len(tok) < MinTokenLength {
		return nil, fmt.Errorf("token must be at least %d bytes", MinTokenLength)
	}
	return []byte(tok), nil
}
