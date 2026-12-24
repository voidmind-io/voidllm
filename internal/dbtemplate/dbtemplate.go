// Package dbtemplate hands every test its own copy of a database file that is
// built once per process.
//
// It must only be imported from _test.go files. It imports no other package of
// this module, so the tests of internal/db can use it too.
package dbtemplate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// Template is a database file that is built on first use and then copied.
type Template struct {
	build func(path string) error
	once  sync.Once
	data  []byte
	err   error
}

// New returns a Template built by build, which creates a database at the given
// path and closes it again before it returns.
func New(build func(path string) error) *Template {
	return &Template{build: build}
}

// Copy writes a copy of the template to path, which must not exist yet. The
// first call builds the template. A failed build is reported to every caller.
// If writing the copy fails, the partial file is removed.
func (t *Template) Copy(path string) (err error) {
	t.once.Do(func() {
		// Stays if build panics or ends its goroutine.
		t.err = errors.New("build did not return")
		t.data, t.err = t.snapshot()
	})
	if t.err != nil {
		return fmt.Errorf("build database template: %w", t.err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create database copy: %w", err)
	}
	_, err = f.Write(t.data)
	if err = errors.Join(err, f.Close()); err != nil {
		return errors.Join(fmt.Errorf("write database copy: %w", err), os.Remove(path))
	}
	return nil
}

// snapshot builds the database in a scratch directory and returns the bytes of
// its file. It fails if content is left outside that file.
func (t *Template) snapshot() (data []byte, err error) {
	dir, err := os.MkdirTemp("", "voidllm-dbtemplate-")
	if err != nil {
		return nil, fmt.Errorf("create template directory: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()

	path := filepath.Join(dir, "template.db")
	if err := t.build(path); err != nil {
		return nil, err
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		info, err := os.Stat(path + suffix)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("check template %s file: %w", suffix, err)
		}
		if info.Size() > 0 {
			return nil, fmt.Errorf("template is incomplete: %s file holds %d bytes, the database was not closed", suffix, info.Size())
		}
	}
	data, err = os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read template: %w", err)
	}
	return data, nil
}
