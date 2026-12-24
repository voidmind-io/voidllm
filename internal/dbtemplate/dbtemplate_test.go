package dbtemplate_test

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/voidmind-io/voidllm/internal/dbtemplate"
)

func TestTemplate_Copy(t *testing.T) {
	t.Parallel()

	errBuild := errors.New("boom")
	write := func(path string) error { return os.WriteFile(path, []byte("template"), 0o600) }

	tests := []struct {
		name    string
		build   func(path string) error
		wantErr bool
		wantIs  error
	}{
		{name: "complete template is copied", build: write},
		{
			name: "empty wal file is accepted",
			build: func(path string) error {
				return errors.Join(write(path), os.WriteFile(path+"-wal", nil, 0o600))
			},
		},
		{
			name:    "failing build is reported",
			build:   func(string) error { return errBuild },
			wantErr: true,
			wantIs:  errBuild,
		},
		{
			name: "content left in the wal file is reported",
			build: func(path string) error {
				return errors.Join(write(path), os.WriteFile(path+"-wal", []byte("frame"), 0o600))
			},
			wantErr: true,
		},
		{
			name:    "build without a database file is reported",
			build:   func(string) error { return nil },
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var builds atomic.Int32
			tmpl := dbtemplate.New(func(path string) error {
				builds.Add(1)
				return tc.build(path)
			})
			dir := t.TempDir()

			var wg sync.WaitGroup
			for _, name := range []string{"a.db", "b.db", "c.db"} {
				wg.Go(func() {
					path := filepath.Join(dir, name)
					err := tmpl.Copy(path)
					if (err != nil) != tc.wantErr {
						t.Errorf("Copy(%s) error = %v, wantErr %v", name, err, tc.wantErr)
						return
					}
					if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
						t.Errorf("Copy(%s) error = %v, want it to wrap %v", name, err, tc.wantIs)
					}
					if tc.wantErr {
						return
					}
					got, err := os.ReadFile(path)
					if err != nil || string(got) != "template" {
						t.Errorf("copy %s = %q, %v, want %q", name, got, err, "template")
					}
				})
			}
			wg.Wait()

			if n := builds.Load(); n != 1 {
				t.Errorf("build ran %d times, want 1", n)
			}
		})
	}
}

func TestTemplate_Copy_KeepsExistingFile(t *testing.T) {
	t.Parallel()

	tmpl := dbtemplate.New(func(path string) error {
		return os.WriteFile(path, []byte("template"), 0o600)
	})
	path := filepath.Join(t.TempDir(), "existing.db")
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatalf("write existing file: %v", err)
	}
	if err := tmpl.Copy(path); !errors.Is(err, os.ErrExist) {
		t.Errorf("Copy() onto an existing file error = %v, want %v", err, os.ErrExist)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "data" {
		t.Errorf("existing file = %q, %v, want it unchanged", got, err)
	}
}
