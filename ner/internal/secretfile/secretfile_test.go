// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package secretfile

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestRead(t *testing.T) {
	dir := t.TempDir()
	file := func(name string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("content"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// The layout of a mounted Kubernetes secret: a symlink through a
	// symlinked directory, readable by group and others.
	if err := os.Mkdir(filepath.Join(dir, "..data_1"), 0o755); err != nil {
		t.Fatal(err)
	}
	file("..data_1/token", 0o644)
	for link, target := range map[string]string{"..data": "..data_1", "mounted": "..data/token"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		path string
		ok   bool
	}{
		"private":        {file("private", 0o600), true},
		"group readable": {file("group", 0o440), true},
		"secret mount":   {filepath.Join(dir, "mounted"), true},
		"world writable": {file("open", 0o602), false},
		"directory":      {dir, false},
		"fifo":           {fifo, false},
		"missing":        {filepath.Join(dir, "no"), false},
	} {
		data, err := Read(tc.path, 100, OwnerRootOrSelf)
		if (err == nil) != tc.ok || (tc.ok && string(data) != "content") {
			t.Errorf("%s: %q, %v", name, data, err)
		}
	}
	if _, err := Read(filepath.Join(dir, "private"), 3, OwnerAny); err == nil {
		t.Error("an oversized file must fail")
	}
}

func TestCheck(t *testing.T) {
	const self, other = 101, 4242
	for name, tc := range map[string]struct {
		mode  os.FileMode
		uid   int
		owner Owner
		ok    bool
	}{
		"own, group writable":      {0o660, self, OwnerRootOrSelf, true},
		"secret mount":             {0o644, 0, OwnerRootOrSelf, true},
		"root, group writable":     {0o664, 0, OwnerRootOrSelf, false},
		"root, world writable":     {0o646, 0, OwnerRootOrSelf, false},
		"own, world writable":      {0o602, self, OwnerRootOrSelf, false},
		"foreign":                  {0o600, other, OwnerRootOrSelf, false},
		"foreign key":              {0o644, other, OwnerAny, true},
		"foreign, group writable":  {0o660, other, OwnerAny, false},
		"foreign, world writeable": {0o666, other, OwnerAny, false},
	} {
		if err := check(tc.mode, tc.uid, self, tc.owner); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
